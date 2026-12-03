package checker

import (
	"context"
	"net/netip"
	"testing"
	"time"

	"golang.org/x/net/icmp"
)

func echoBytes(t *testing.T, typ icmp.Type, seq int, data []byte) []byte {
	t.Helper()
	b, err := (&icmp.Message{Type: typ, Body: &icmp.Echo{ID: 7, Seq: seq, Data: data}}).Marshal(nil)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestIsEchoReply(t *testing.T) {
	token := []byte("pantau-token-123")
	reply := echoBytes(t, icmpV4.echoReply, 2, token)
	// Windows raw sockets deliver the IPv4 header too: 20 bytes, IHL 5.
	withHeader := append(append([]byte{0x45}, make([]byte, 19)...), reply...)

	tests := []struct {
		name string
		f    icmpFamily
		b    []byte
		want bool
	}{
		{"reply", icmpV4, reply, true},
		{"reply after IPv4 header", icmpV4, withHeader, true},
		{"other sequence", icmpV4, echoBytes(t, icmpV4.echoReply, 3, token), false},
		{"someone else's ping", icmpV4, echoBytes(t, icmpV4.echoReply, 2, []byte("other")), false},
		{"our own request on loopback", icmpV4, echoBytes(t, icmpV4.echoRequest, 2, token), false},
		{"IPv6 reply", icmpV6, echoBytes(t, icmpV6.echoReply, 2, token), true},
		{"garbage", icmpV4, []byte{1, 2}, false},
	}
	for _, tt := range tests {
		if got := isEchoReply(tt.f, tt.b, 2, token); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestPingResult(t *testing.T) {
	addr := netip.MustParseAddr("192.0.2.1")
	start := time.Now()
	ms := time.Millisecond

	tests := []struct {
		name    string
		rtts    []time.Duration
		status  Status
		msg     string
		latency time.Duration
	}{
		{"all replies", []time.Duration{10 * ms, 20 * ms, 30 * ms}, StatusUp, "3/3 replies", 20 * ms},
		{"some lost", []time.Duration{10 * ms}, StatusDegraded, "packet loss 2/3", 10 * ms},
		{"none", nil, StatusDown, "no reply", 0},
	}
	for _, tt := range tests {
		res := pingResult(Result{}, start, addr, 3, tt.rtts)
		if res.Status != tt.status || res.Message != tt.msg {
			t.Errorf("%s: %s %q, want %s %q", tt.name, res.Status, res.Message, tt.status, tt.msg)
		}
		if tt.latency > 0 && res.Latency != tt.latency {
			t.Errorf("%s: latency %s, want average %s", tt.name, res.Latency, tt.latency)
		}
	}
}

// The public message never names the address; the detail may.
func TestPingDownKeepsAddressOutOfMessage(t *testing.T) {
	res := pingResult(Result{}, time.Now(), netip.MustParseAddr("10.1.2.3"), 3, nil)
	if res.Message != "no reply" || res.Detail == "" {
		t.Errorf("message %q, detail %q", res.Message, res.Detail)
	}
}

func TestPacketDeadlineSharesTimeLeft(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if wait := time.Until(packetDeadline(ctx, 3)); wait < 900*time.Millisecond || wait > time.Second {
		t.Errorf("wait for 1 of 3 packets = %s, want about 1s", wait)
	}
	if wait := time.Until(packetDeadline(context.Background(), 3)); wait > defaultPacketWait || wait < defaultPacketWait-100*time.Millisecond {
		t.Errorf("wait without deadline = %s, want about %s", wait, defaultPacketWait)
	}
}

// Pings loopback for real. Hosts that forbid ICMP sockets skip it.
func TestPingLoopback(t *testing.T) {
	if err := CheckICMP(); err != nil {
		t.Skipf("ICMP not permitted here: %v", err)
	}
	for _, host := range []string{"127.0.0.1", "::1"} {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		res := (&Ping{Host: host, Packets: 2}).Check(ctx)
		cancel()
		if host == "::1" && res.Message == "cannot open ICMP socket" {
			t.Logf("::1: no ICMPv6 here: %s", res.Detail)
			continue
		}
		if res.Status != StatusUp || res.Message != "2/2 replies" {
			t.Errorf("%s: %s %q (%s)", host, res.Status, res.Message, res.Detail)
		}
	}
}
