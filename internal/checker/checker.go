// Package checker performs a single health check against a target.
package checker

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/andrianjunior8/pantau/internal/config"
)

// Status is the outcome of one check.
type Status string

const (
	StatusUp Status = "up"
	// StatusDegraded means the target works but needs attention: it is slow,
	// or its certificate expires soon. It counts as available for uptime.
	StatusDegraded Status = "degraded"
	StatusDown     Status = "down"
)

// Result is what a single check produced.
type Result struct {
	Status  Status        `json:"status"`
	Latency time.Duration `json:"latency"`
	// Message is safe to show on a public status page: it never contains
	// hostnames, IPs or URLs.
	Message string `json:"message"`
	// Detail is the raw error for logs and the CLI. It may reveal internal
	// addresses, so it is never serialized.
	Detail    string    `json:"-"`
	CheckedAt time.Time `json:"checked_at"`
	// CertExpiresAt is set by ssl checks: the earliest expiry in the chain.
	CertExpiresAt *time.Time `json:"cert_expires_at,omitempty"`
}

// Checker runs one check. Implementations must be safe for concurrent use
// and must respect ctx cancellation.
type Checker interface {
	Check(ctx context.Context) Result
}

// maxBody caps how much of a response is read for keyword matching.
const maxBody = 1 << 20

// New builds the checker for a monitor.
func New(m config.MonitorConfig) (Checker, error) {
	var c Checker
	switch m.Type {
	case config.TypeHTTP, config.TypeKeyword:
		c = newHTTP(m)
	case config.TypeTCP:
		c = &TCP{Address: m.Target}
	case config.TypeSSL:
		s, err := newSSL(m)
		if err != nil {
			return nil, err
		}
		c = s
	case config.TypeDNS:
		c = newDNS(m)
	case config.TypePing:
		if err := CheckICMP(); err != nil {
			return nil, err
		}
		c = &Ping{Host: m.Target, Packets: m.Packets}
	default:
		return nil, fmt.Errorf("unknown monitor type %q", m.Type)
	}
	if m.DegradedLatency > 0 {
		c = &SlowAsDegraded{Checker: c, Threshold: m.DegradedLatency}
	}
	return c, nil
}

// SlowAsDegraded reports an otherwise successful check as degraded when it
// took longer than Threshold.
type SlowAsDegraded struct {
	Checker
	Threshold time.Duration
}

// Check implements Checker.
func (s *SlowAsDegraded) Check(ctx context.Context) Result {
	res := s.Checker.Check(ctx)
	if res.Status == StatusUp && res.Latency > s.Threshold {
		res.Status = StatusDegraded
		res.Message = fmt.Sprintf("slow response: %s (limit %s)", res.Latency.Round(time.Millisecond), s.Threshold)
	}
	return res
}

// HTTP checks an HTTP(S) endpoint and, optionally, that the body contains a keyword.
type HTTP struct {
	URL            string
	Method         string
	Headers        map[string]string
	ExpectedStatus []int
	Keyword        string
	Client         *http.Client
}

func newHTTP(m config.MonitorConfig) *HTTP {
	h := &HTTP{
		URL:            m.Target,
		Method:         m.Method,
		Headers:        m.Headers,
		ExpectedStatus: m.ExpectedStatus,
		Client: &http.Client{
			Transport: &http.Transport{
				Proxy:               http.ProxyFromEnvironment,
				TLSHandshakeTimeout: m.Timeout,
				TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
				// One connection per monitor is enough, and disabling keep-alives
				// means every check measures a fresh connection like a real visitor.
				DisableKeepAlives: true,
			},
		},
	}
	if m.Type == config.TypeKeyword {
		h.Keyword = m.Keyword
	}
	return h
}

// Check implements Checker.
func (h *HTTP) Check(ctx context.Context) Result {
	start := time.Now()
	res := Result{CheckedAt: start}

	req, err := http.NewRequestWithContext(ctx, h.Method, h.URL, nil)
	if err != nil {
		return down(res, start, err)
	}
	req.Header.Set("User-Agent", "pantau-uptime-monitor")
	for k, v := range h.Headers {
		req.Header.Set(k, v)
	}

	resp, err := h.Client.Do(req)
	if err != nil {
		return down(res, start, err)
	}
	defer resp.Body.Close()

	var body []byte
	if h.Keyword != "" {
		body, err = io.ReadAll(io.LimitReader(resp.Body, maxBody))
		if err != nil {
			return down(res, start, err)
		}
	} else {
		// Drain a little so the latency includes the first bytes of the body.
		_, _ = io.CopyN(io.Discard, resp.Body, 4096)
	}
	res.Latency = time.Since(start)

	if !h.statusOK(resp.StatusCode) {
		res.Status = StatusDown
		res.Message = fmt.Sprintf("unexpected status %d", resp.StatusCode)
		return res
	}
	if h.Keyword != "" && !strings.Contains(string(body), h.Keyword) {
		res.Status = StatusDown
		res.Message = fmt.Sprintf("keyword %q not found", h.Keyword)
		return res
	}
	res.Status = StatusUp
	res.Message = fmt.Sprintf("HTTP %d", resp.StatusCode)
	return res
}

func (h *HTTP) statusOK(code int) bool {
	if len(h.ExpectedStatus) == 0 {
		return code >= 200 && code < 400
	}
	return slices.Contains(h.ExpectedStatus, code)
}

// TCP checks that a TCP connection can be opened.
type TCP struct {
	Address string
}

// Check implements Checker.
func (t *TCP) Check(ctx context.Context) Result {
	start := time.Now()
	res := Result{CheckedAt: start}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", t.Address)
	if err != nil {
		return down(res, start, err)
	}
	res.Latency = time.Since(start)
	_ = conn.Close()
	res.Status = StatusUp
	res.Message = "connected"
	return res
}

func down(res Result, start time.Time, err error) Result {
	res.Status = StatusDown
	res.Latency = time.Since(start)
	res.Message = Describe(err)
	res.Detail = err.Error()
	return res
}

// Describe maps an error to a short public reason without addresses.
func Describe(err error) string {
	var (
		dnsErr  *net.DNSError
		certErr *tls.CertificateVerificationError
		x509Err x509.UnknownAuthorityError
		hostErr x509.HostnameError
		invErr  x509.CertificateInvalidError
		netErr  net.Error
		opErr   *net.OpError
	)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &dnsErr):
		return "DNS lookup failed"
	case errors.As(err, &invErr) && invErr.Reason == x509.Expired:
		return "certificate expired"
	case errors.As(err, &hostErr):
		return "certificate does not match host"
	case errors.As(err, &x509Err):
		return "untrusted certificate"
	case errors.As(err, &certErr), errors.As(err, &invErr):
		return "invalid TLS certificate"
	case errors.As(err, &netErr) && netErr.Timeout():
		return "timeout"
	case errors.Is(err, syscall.ECONNREFUSED), strings.Contains(err.Error(), "refused"):
		return "connection refused"
	case errors.Is(err, syscall.ECONNRESET), strings.Contains(err.Error(), "reset by peer"),
		strings.Contains(err.Error(), "forcibly closed"): // Windows WSAECONNRESET
		return "connection reset"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "connection closed unexpectedly"
	case errors.As(err, &opErr):
		return "connection failed"
	default:
		return "request failed"
	}
}
