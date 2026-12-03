package checker

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/andrianjunior8/pantau/internal/config"
)

func httpMonitor(target string) config.MonitorConfig {
	return config.MonitorConfig{Type: config.TypeHTTP, Target: target, Method: "GET", Timeout: 2 * time.Second}
}

func TestHTTP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok":
			if _, err := w.Write([]byte("hello pantau")); err != nil {
				t.Errorf("write: %v", err)
			}
		case "/fail":
			w.WriteHeader(http.StatusServiceUnavailable)
		case "/header":
			if r.Header.Get("Authorization") != "Bearer x" {
				w.WriteHeader(http.StatusUnauthorized)
			}
		case "/slow":
			time.Sleep(500 * time.Millisecond)
		}
	}))
	defer srv.Close()

	tests := []struct {
		name    string
		mutate  func(*config.MonitorConfig)
		path    string
		timeout time.Duration
		want    Status
		msg     string
	}{
		{name: "ok", path: "/ok", want: StatusUp, msg: "HTTP 200"},
		{name: "server error", path: "/fail", want: StatusDown, msg: "unexpected status 503"},
		{name: "expected custom status", path: "/fail", want: StatusUp,
			mutate: func(m *config.MonitorConfig) { m.ExpectedStatus = []int{503} }},
		{name: "keyword found", path: "/ok", want: StatusUp,
			mutate: func(m *config.MonitorConfig) { m.Type, m.Keyword = config.TypeKeyword, "pantau" }},
		{name: "keyword missing", path: "/ok", want: StatusDown, msg: `keyword "bye" not found`,
			mutate: func(m *config.MonitorConfig) { m.Type, m.Keyword = config.TypeKeyword, "bye" }},
		{name: "headers sent", path: "/header", want: StatusUp,
			mutate: func(m *config.MonitorConfig) { m.Headers = map[string]string{"Authorization": "Bearer x"} }},
		{name: "timeout", path: "/slow", timeout: 50 * time.Millisecond, want: StatusDown, msg: "timeout"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := httpMonitor(srv.URL + tt.path)
			if tt.mutate != nil {
				tt.mutate(&m)
			}
			c, err := New(m)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if tt.timeout > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tt.timeout)
				defer cancel()
			}
			res := c.Check(ctx)
			if res.Status != tt.want {
				t.Fatalf("status = %s (%s), want %s", res.Status, res.Message, tt.want)
			}
			if tt.msg != "" && !strings.Contains(res.Message, tt.msg) {
				t.Errorf("message = %q, want it to contain %q", res.Message, tt.msg)
			}
			if res.CheckedAt.IsZero() {
				t.Error("CheckedAt not set")
			}
		})
	}
}

func TestTCP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()

	up := (&TCP{Address: addr}).Check(context.Background())
	if up.Status != StatusUp {
		t.Fatalf("open port: %s %s", up.Status, up.Message)
	}

	ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	down := (&TCP{Address: addr}).Check(ctx)
	if down.Status != StatusDown {
		t.Fatalf("closed port reported %s", down.Status)
	}
	if down.Message != "connection refused" {
		t.Errorf("message = %q, want connection refused", down.Message)
	}
	// The public message must not reveal the address; the detail keeps it for logs.
	if strings.Contains(down.Message, "127.0.0.1") || !strings.Contains(down.Detail, "127.0.0.1") {
		t.Errorf("message=%q detail=%q", down.Message, down.Detail)
	}
}

func TestSlowResponseIsDegraded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/slow" {
			time.Sleep(150 * time.Millisecond)
		}
		if r.URL.Path == "/broken" {
			time.Sleep(150 * time.Millisecond)
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	for path, want := range map[string]Status{"/fast": StatusUp, "/slow": StatusDegraded, "/broken": StatusDown} {
		m := httpMonitor(srv.URL + path)
		m.DegradedLatency = 100 * time.Millisecond
		c, err := New(m)
		if err != nil {
			t.Fatal(err)
		}
		res := c.Check(context.Background())
		if res.Status != want {
			t.Errorf("%s: status = %s (%s), want %s", path, res.Status, res.Message, want)
		}
		if want == StatusDegraded && !strings.HasPrefix(res.Message, "slow response: ") {
			t.Errorf("%s: message = %q", path, res.Message)
		}
	}
}

func TestDescribeHidesHosts(t *testing.T) {
	m := httpMonitor("http://does-not-exist.invalid/")
	c, _ := New(m)
	res := c.Check(context.Background())
	if res.Message != "DNS lookup failed" {
		t.Errorf("message = %q (detail %q)", res.Message, res.Detail)
	}
	if strings.Contains(res.Message, "invalid") {
		t.Errorf("message leaks host: %q", res.Message)
	}
}
