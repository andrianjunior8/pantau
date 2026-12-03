package checker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net"
	"net/url"
	"strings"
	"time"

	"github.com/andrianjunior8/pantau/internal/config"
)

// SSL connects with TLS, verifies the certificate chain like a browser
// would, and reports degraded when the chain expires within WarnBefore.
// An expired or otherwise invalid certificate is down: browsers refuse it.
type SSL struct {
	Address    string // host:port
	ServerName string // SNI and the name the certificate must match
	WarnBefore time.Duration
	RootCAs    *x509.CertPool // nil means the system roots
	now        func() time.Time
}

func newSSL(m config.MonitorConfig) (*SSL, error) {
	addr, host, err := sslAddress(m.Target)
	if err != nil {
		return nil, err
	}
	return &SSL{Address: addr, ServerName: host, WarnBefore: m.WarnBefore, now: time.Now}, nil
}

// sslAddress accepts "host", "host:port" or "https://host[:port]/path".
func sslAddress(target string) (addr, host string, err error) {
	t := target
	if strings.Contains(t, "://") {
		u, err := url.Parse(t)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return "", "", fmt.Errorf("invalid ssl target %q", target)
		}
		t = u.Host
	}
	host, port, err := net.SplitHostPort(t)
	if err != nil {
		// No port given.
		host, port = strings.Trim(t, "[]"), "443"
	}
	if host == "" {
		return "", "", fmt.Errorf("invalid ssl target %q", target)
	}
	return net.JoinHostPort(host, port), host, nil
}

// Check implements Checker.
func (s *SSL) Check(ctx context.Context) Result {
	start := time.Now()
	res := Result{CheckedAt: start}

	d := tls.Dialer{Config: &tls.Config{
		ServerName: s.ServerName,
		RootCAs:    s.RootCAs,
		MinVersion: tls.VersionTLS12,
	}}
	conn, err := d.DialContext(ctx, "tcp", s.Address)
	if err != nil {
		return down(res, start, err)
	}
	defer conn.Close()
	res.Latency = time.Since(start)

	state := conn.(*tls.Conn).ConnectionState()
	expiry := chainExpiry(state)
	res.CertExpiresAt = &expiry

	now := time.Now
	if s.now != nil {
		now = s.now
	}
	left := expiry.Sub(now())
	days := int(left.Hours() / 24)
	if left <= s.WarnBefore {
		res.Status = StatusDegraded
		res.Message = fmt.Sprintf("certificate expires in %d %s", days, plural(days, "day"))
		res.Detail = fmt.Sprintf("%s (expires %s)", res.Message, expiry.UTC().Format(time.RFC3339))
		return res
	}
	res.Status = StatusUp
	res.Message = fmt.Sprintf("certificate valid for %d %s", days, plural(days, "day"))
	return res
}

// chainExpiry returns the earliest NotAfter among the served certificates of
// the verified chain. An expiring intermediate breaks HTTPS just like an
// expiring leaf; the root comes from the client's trust store, so it is skipped.
func chainExpiry(state tls.ConnectionState) time.Time {
	chain := state.PeerCertificates
	if len(state.VerifiedChains) > 0 {
		chain = state.VerifiedChains[0]
		if len(chain) > 1 {
			chain = chain[:len(chain)-1]
		}
	}
	earliest := chain[0].NotAfter
	for _, c := range chain[1:] {
		if c.NotAfter.Before(earliest) {
			earliest = c.NotAfter
		}
	}
	return earliest
}

func plural(n int, word string) string {
	if n == 1 || n == -1 {
		return word
	}
	return word + "s"
}
