package checker

import (
	"context"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/andrianjunior8/pantau/internal/config"
)

func tlsServer(t *testing.T) (*httptest.Server, *x509.CertPool) {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	t.Cleanup(srv.Close)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	return srv, pool
}

func TestSSLExpiry(t *testing.T) {
	srv, pool := tlsServer(t)
	notAfter := srv.Certificate().NotAfter
	addr := strings.TrimPrefix(srv.URL, "https://")

	tests := []struct {
		name string
		now  time.Time
		want Status
		msg  string
	}{
		{"plenty of time", notAfter.Add(-60 * 24 * time.Hour), StatusUp, "certificate valid for 60 days"},
		{"inside warning window", notAfter.Add(-3*24*time.Hour - time.Hour), StatusDegraded, "certificate expires in 3 days"},
		{"one day left", notAfter.Add(-25 * time.Hour), StatusDegraded, "certificate expires in 1 day"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// httptest's certificate is for 127.0.0.1 / example.com.
			s := &SSL{Address: addr, ServerName: "127.0.0.1", WarnBefore: 14 * 24 * time.Hour,
				RootCAs: pool, now: func() time.Time { return tt.now }}
			res := s.Check(context.Background())
			if res.Status != tt.want || res.Message != tt.msg {
				t.Fatalf("got %s %q (detail %q), want %s %q", res.Status, res.Message, res.Detail, tt.want, tt.msg)
			}
			if res.CertExpiresAt == nil || !res.CertExpiresAt.Equal(notAfter) {
				t.Errorf("CertExpiresAt = %v, want %v", res.CertExpiresAt, notAfter)
			}
		})
	}
}

func TestSSLVerificationFailures(t *testing.T) {
	srv, pool := tlsServer(t)
	addr := strings.TrimPrefix(srv.URL, "https://")

	untrusted := (&SSL{Address: addr, ServerName: "127.0.0.1"}).Check(context.Background())
	if untrusted.Status != StatusDown || untrusted.Message != "untrusted certificate" {
		t.Errorf("untrusted: %s %q (%s)", untrusted.Status, untrusted.Message, untrusted.Detail)
	}

	wrongHost := (&SSL{Address: addr, ServerName: "pantau.invalid", RootCAs: pool}).Check(context.Background())
	if wrongHost.Status != StatusDown || wrongHost.Message != "certificate does not match host" {
		t.Errorf("wrong host: %s %q (%s)", wrongHost.Status, wrongHost.Message, wrongHost.Detail)
	}
	if strings.Contains(wrongHost.Message, "pantau.invalid") {
		t.Error("public message leaks hostname")
	}

	// A clock past NotAfter makes verification itself fail with x509.Expired.
	// crypto/tls uses Config.Time for that, which the checker does not expose,
	// so check the classification directly.
	err := x509.CertificateInvalidError{Reason: x509.Expired}
	if got := Describe(err); got != "certificate expired" {
		t.Errorf("Describe(expired) = %q", got)
	}
}

func TestSSLAddress(t *testing.T) {
	for in, want := range map[string][2]string{
		"example.com":                  {"example.com:443", "example.com"},
		"example.com:8443":             {"example.com:8443", "example.com"},
		"https://example.com/health":   {"example.com:443", "example.com"},
		"https://example.com:8443/x?y": {"example.com:8443", "example.com"},
		"[::1]:443":                    {"[::1]:443", "::1"},
	} {
		addr, host, err := sslAddress(in)
		if err != nil || addr != want[0] || host != want[1] {
			t.Errorf("sslAddress(%q) = %q, %q, %v; want %q, %q", in, addr, host, err, want[0], want[1])
		}
	}
	if _, _, err := sslAddress("http://example.com"); err == nil {
		t.Error("http:// target should be rejected")
	}
}

func TestNewSSLFromConfig(t *testing.T) {
	c, err := New(config.MonitorConfig{Type: config.TypeSSL, Target: "https://example.com", WarnBefore: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s := c.(*SSL)
	if s.Address != "example.com:443" || s.ServerName != "example.com" || s.WarnBefore != time.Hour {
		t.Errorf("got %+v", s)
	}
}
