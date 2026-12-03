package notify

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/mail"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"github.com/andrianjunior8/pantau/internal/config"
)

// received is what the fake SMTP server saw in one session.
type received struct {
	tls   bool
	auth  string // decoded AUTH PLAIN credentials
	from  string
	rcpts []string
	data  string
}

// fakeSMTP serves one SMTP session. With implicitTLS the listener speaks TLS
// from the first byte; otherwise offerStartTLS controls the STARTTLS extension.
type fakeSMTP struct {
	t             *testing.T
	tlsConfig     *tls.Config
	roots         *x509.CertPool
	implicitTLS   bool
	offerStartTLS bool
}

func newFakeSMTP(t *testing.T) *fakeSMTP {
	t.Helper()
	// Borrow httptest's certificate, valid for 127.0.0.1.
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return &fakeSMTP{t: t, tlsConfig: &tls.Config{Certificates: srv.TLS.Certificates}, roots: roots}
}

// start listens and returns the port plus a channel that gets the session.
func (f *fakeSMTP) start() (int, <-chan received) {
	f.t.Helper()
	var (
		ln  net.Listener
		err error
	)
	if f.implicitTLS {
		ln, err = tls.Listen("tcp", "127.0.0.1:0", f.tlsConfig)
	} else {
		ln, err = net.Listen("tcp", "127.0.0.1:0")
	}
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = ln.Close() })
	got := make(chan received, 1)
	go f.serve(ln, got)
	return ln.Addr().(*net.TCPAddr).Port, got
}

func (f *fakeSMTP) serve(ln net.Listener, got chan<- received) {
	conn, err := ln.Accept()
	if err != nil {
		return
	}
	defer conn.Close()
	r := received{tls: f.implicitTLS}
	defer func() { got <- r }()

	tp := textproto.NewConn(conn)
	reply := func(line string) { _ = tp.PrintfLine("%s", line) }
	reply("220 fake ESMTP")
	for {
		line, err := tp.ReadLine()
		if err != nil {
			return
		}
		verb, arg, _ := strings.Cut(line, " ")
		switch strings.ToUpper(verb) {
		case "EHLO":
			reply("250-fake")
			if f.offerStartTLS && !r.tls {
				reply("250-STARTTLS")
			}
			reply("250 AUTH PLAIN")
		case "STARTTLS":
			reply("220 ready")
			tlsConn := tls.Server(conn, f.tlsConfig)
			if err := tlsConn.Handshake(); err != nil {
				return
			}
			conn, tp, r.tls = tlsConn, textproto.NewConn(tlsConn), true
		case "AUTH":
			_, cred, _ := strings.Cut(arg, " ")
			decoded, _ := base64.StdEncoding.DecodeString(cred)
			r.auth = string(decoded)
			reply("235 ok")
		case "MAIL":
			r.from = arg
			reply("250 ok")
		case "RCPT":
			r.rcpts = append(r.rcpts, arg)
			reply("250 ok")
		case "DATA":
			reply("354 go ahead")
			data, err := tp.ReadDotBytes()
			if err != nil {
				return
			}
			r.data = string(data)
			reply("250 queued")
		case "QUIT":
			reply("221 bye")
			return
		default:
			reply("250 ok")
		}
	}
}

func emailNotifier(f *fakeSMTP, port int, security string) *Email {
	m := newEmail(config.NotifierConfig{
		Name: "email", SMTPHost: "127.0.0.1", SMTPPort: port, Security: security,
		Username: "bot", Password: "s3cret",
		From: "pantau <alerts@example.com>", To: []string{"ops@example.com", "Oncall <oncall@example.com>"},
	})
	m.RootCAs = f.roots
	return m
}

func sendWithTimeout(m *Email) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return m.Send(ctx, event)
}

func TestEmailStartTLS(t *testing.T) {
	f := newFakeSMTP(t)
	f.offerStartTLS = true
	port, got := f.start()

	if err := sendWithTimeout(emailNotifier(f, port, config.SMTPStartTLS)); err != nil {
		t.Fatal(err)
	}
	r := <-got
	if !r.tls {
		t.Error("session was not upgraded to TLS")
	}
	if r.auth != "\x00bot\x00s3cret" {
		t.Errorf("auth = %q", r.auth)
	}
	if r.from != "FROM:<alerts@example.com>" {
		t.Errorf("from = %q", r.from)
	}
	if want := []string{"TO:<ops@example.com>", "TO:<oncall@example.com>"}; strings.Join(r.rcpts, " ") != strings.Join(want, " ") {
		t.Errorf("rcpts = %v, want %v", r.rcpts, want)
	}

	msg, err := mail.ReadMessage(strings.NewReader(r.data))
	if err != nil {
		t.Fatalf("not a valid message: %v\n%s", err, r.data)
	}
	subject, err := new(mime.WordDecoder).DecodeHeader(msg.Header.Get("Subject"))
	if err != nil || subject != "🔴 API is DOWN" {
		t.Errorf("subject = %q (%v)", subject, err)
	}
	if to := msg.Header.Get("To"); !strings.Contains(to, "oncall@example.com") {
		t.Errorf("To header = %q", to)
	}
	body, _ := io.ReadAll(msg.Body)
	if !strings.Contains(string(body), "HTTP 503") {
		t.Errorf("body = %q", body)
	}
}

func TestEmailImplicitTLS(t *testing.T) {
	f := newFakeSMTP(t)
	f.implicitTLS = true
	port, got := f.start()

	if err := sendWithTimeout(emailNotifier(f, port, config.SMTPTLS)); err != nil {
		t.Fatal(err)
	}
	if r := <-got; !r.tls || r.data == "" {
		t.Errorf("tls = %v, data delivered = %v", r.tls, r.data != "")
	}
}

// A server that does not offer STARTTLS must never see the password.
func TestEmailRequiresStartTLS(t *testing.T) {
	f := newFakeSMTP(t)
	port, got := f.start()

	err := sendWithTimeout(emailNotifier(f, port, config.SMTPStartTLS))
	if err == nil || !strings.Contains(err.Error(), "STARTTLS") {
		t.Fatalf("err = %v, want STARTTLS error", err)
	}
	if r := <-got; r.auth != "" || r.data != "" {
		t.Errorf("sent over plaintext: auth %q, data %q", r.auth, r.data)
	}
}

func TestEmailPlainRelayWithoutAuth(t *testing.T) {
	f := newFakeSMTP(t)
	port, got := f.start()

	m := emailNotifier(f, port, config.SMTPNone)
	m.Username, m.Password = "", ""
	if err := sendWithTimeout(m); err != nil {
		t.Fatal(err)
	}
	if r := <-got; r.tls || r.auth != "" || r.data == "" {
		t.Errorf("tls %v, auth %q, data delivered %v", r.tls, r.auth, r.data != "")
	}
}

func TestEmailConnectionRefused(t *testing.T) {
	m := newEmail(config.NotifierConfig{
		SMTPHost: "127.0.0.1", SMTPPort: 1, Security: config.SMTPNone,
		From: "a@example.com", To: []string{"b@example.com"},
	})
	if err := sendWithTimeout(m); err == nil {
		t.Fatal("expected error")
	}
}

func TestEmailSubjectCannotInjectHeaders(t *testing.T) {
	e := event
	e.MonitorName = "API\r\nBcc: attacker@example.com"
	from := &mail.Address{Address: "a@example.com"}
	msg, err := message(from, []*mail.Address{{Address: "b@example.com"}}, e)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := mail.ReadMessage(strings.NewReader(string(msg)))
	if err != nil {
		t.Fatal(err)
	}
	if bcc := parsed.Header.Get("Bcc"); bcc != "" {
		t.Errorf("header injected: Bcc %q", bcc)
	}
}
