package checker

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"time"

	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

// Ping sends ICMP echo requests one after another and reports how many were
// answered. All answered is up, some lost is degraded, none answered is down.
// Latency is the average round trip of the answered ones.
type Ping struct {
	Host    string
	Packets int
}

// defaultPacketWait bounds the wait for one reply when ctx has no deadline.
const defaultPacketWait = 2 * time.Second

// errICMPUnavailable means no ICMP socket could be opened.
var errICMPUnavailable = errors.New("cannot open an ICMP socket: on Linux allow unprivileged ping with " +
	`sysctl net.ipv4.ping_group_range="0 2147483647", or give pantau CAP_NET_RAW`)

// icmpFamily holds what differs between ICMPv4 and ICMPv6.
type icmpFamily struct {
	unprivileged string // datagram socket: Linux (ping_group_range) and macOS
	privileged   string // raw socket: Windows, root or CAP_NET_RAW
	any          string // wildcard local address
	proto        int    // IANA protocol number, for parsing
	echoRequest  icmp.Type
	echoReply    icmp.Type
}

var (
	icmpV4 = icmpFamily{"udp4", "ip4:icmp", "0.0.0.0", 1, ipv4.ICMPTypeEcho, ipv4.ICMPTypeEchoReply}
	icmpV6 = icmpFamily{"udp6", "ip6:ipv6-icmp", "::", 58, ipv6.ICMPTypeEchoRequest, ipv6.ICMPTypeEchoReply}
)

// listen opens an unprivileged ICMP socket, or else a raw one.
func (f icmpFamily) listen() (conn *icmp.PacketConn, privileged bool, err error) {
	if conn, err := icmp.ListenPacket(f.unprivileged, f.any); err == nil {
		return conn, false, nil
	}
	conn, err = icmp.ListenPacket(f.privileged, f.any)
	if err != nil {
		return nil, true, fmt.Errorf("%w (%w)", errICMPUnavailable, err)
	}
	return conn, true, nil
}

// CheckICMP reports whether this process may send ICMPv4 echo requests, so a
// ping monitor fails at startup instead of on every check.
func CheckICMP() error {
	conn, _, err := icmpV4.listen()
	if err != nil {
		return err
	}
	return conn.Close()
}

// Check implements Checker.
func (p *Ping) Check(ctx context.Context) Result {
	start := time.Now()
	res := Result{CheckedAt: start}

	addr, err := resolveHost(ctx, p.Host)
	if err != nil {
		return down(res, start, err)
	}
	family := icmpV4
	if !addr.Is4() {
		family = icmpV6
	}
	conn, privileged, err := family.listen()
	if err != nil {
		res = down(res, start, err)
		res.Message = "cannot open ICMP socket"
		return res
	}
	defer conn.Close()

	// Datagram sockets take a UDP address; the kernel sets the echo ID.
	var dst net.Addr = &net.IPAddr{IP: addr.AsSlice(), Zone: addr.Zone()}
	if !privileged {
		dst = &net.UDPAddr{IP: addr.AsSlice(), Zone: addr.Zone()}
	}
	// A random payload tells our replies apart from other pings' replies,
	// which raw sockets also receive.
	token := make([]byte, 16)
	if _, err := rand.Read(token); err != nil {
		return down(res, start, err)
	}
	e := echoer{conn: conn, family: family, dst: dst, id: int(binary.BigEndian.Uint16(token)), token: token}

	var rtts []time.Duration
	for seq := range p.Packets {
		rtt, err := e.echo(seq, packetDeadline(ctx, p.Packets-seq))
		if err == nil {
			rtts = append(rtts, rtt)
			continue
		}
		var netErr net.Error
		if !errors.As(err, &netErr) || !netErr.Timeout() {
			return down(res, start, err) // a socket error, not a lost packet
		}
		if ctx.Err() != nil {
			break
		}
	}
	return pingResult(res, start, addr, p.Packets, rtts)
}

// packetDeadline shares the time left in ctx evenly among the packets left.
func packetDeadline(ctx context.Context, packetsLeft int) time.Time {
	deadline, ok := ctx.Deadline()
	if !ok {
		return time.Now().Add(defaultPacketWait)
	}
	return time.Now().Add(time.Until(deadline) / time.Duration(packetsLeft))
}

// resolveHost returns host as an address, preferring IPv4.
func resolveHost(ctx context.Context, host string) (netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap(), nil
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return netip.Addr{}, err
	}
	if len(addrs) == 0 {
		return netip.Addr{}, &net.DNSError{Err: "no addresses", Name: host, IsNotFound: true}
	}
	for _, a := range addrs {
		if a.Unmap().Is4() {
			return a.Unmap(), nil
		}
	}
	return addrs[0], nil
}

// echoer sends one echo request at a time and waits for its reply.
type echoer struct {
	conn   *icmp.PacketConn
	family icmpFamily
	dst    net.Addr
	id     int
	token  []byte
	buf    [1500]byte
}

func (e *echoer) echo(seq int, deadline time.Time) (time.Duration, error) {
	msg := icmp.Message{Type: e.family.echoRequest, Body: &icmp.Echo{ID: e.id, Seq: seq, Data: e.token}}
	// The kernel fills in the ICMPv6 checksum, so no pseudo-header is needed.
	b, err := msg.Marshal(nil)
	if err != nil {
		return 0, err
	}
	if err := e.conn.SetReadDeadline(deadline); err != nil {
		return 0, err
	}
	sent := time.Now()
	if _, err := e.conn.WriteTo(b, e.dst); err != nil {
		return 0, err
	}
	for {
		n, _, err := e.conn.ReadFrom(e.buf[:])
		if err != nil {
			return 0, err
		}
		if isEchoReply(e.family, e.buf[:n], seq, e.token) {
			return time.Since(sent), nil
		}
	}
}

// isEchoReply reports whether b is the reply to our request number seq.
func isEchoReply(f icmpFamily, b []byte, seq int, token []byte) bool {
	if f.proto == icmpV4.proto {
		b = stripIPv4Header(b)
	}
	m, err := icmp.ParseMessage(f.proto, b)
	if err != nil || m.Type != f.echoReply {
		return false
	}
	echo, ok := m.Body.(*icmp.Echo)
	return ok && echo.Seq == seq && bytes.Equal(echo.Data, token)
}

// stripIPv4Header drops the IPv4 header that raw sockets on Windows deliver.
// An ICMP message never starts with 0x4_: types 64-79 are unassigned.
func stripIPv4Header(b []byte) []byte {
	if len(b) < 20 || b[0]>>4 != 4 {
		return b
	}
	if headerLen := int(b[0]&0x0f) * 4; headerLen >= 20 && len(b) >= headerLen {
		return b[headerLen:]
	}
	return b
}

func pingResult(res Result, start time.Time, addr netip.Addr, sent int, rtts []time.Duration) Result {
	received := len(rtts)
	if received == 0 {
		res.Status = StatusDown
		res.Latency = time.Since(start)
		res.Message = "no reply"
		res.Detail = fmt.Sprintf("no reply from %s to %d %s", addr, sent, plural(sent, "packet"))
		return res
	}
	var total time.Duration
	for _, rtt := range rtts {
		total += rtt
	}
	res.Latency = total / time.Duration(received)
	if received < sent {
		res.Status = StatusDegraded
		res.Message = fmt.Sprintf("packet loss %d/%d", sent-received, sent)
		return res
	}
	res.Status = StatusUp
	res.Message = fmt.Sprintf("%d/%d replies", received, sent)
	return res
}
