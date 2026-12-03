package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"mime"
	"mime/quotedprintable"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	"github.com/andrianjunior8/pantau/internal/config"
)

// Email sends alerts through an SMTP server.
type Email struct {
	name     string
	Host     string
	Port     int
	Security string // config.SMTPStartTLS, config.SMTPTLS or config.SMTPNone
	Username string
	Password string
	From     string
	To       []string
	RootCAs  *x509.CertPool // nil means the system roots
}

func newEmail(c config.NotifierConfig) *Email {
	return &Email{
		name: c.Name, Host: c.SMTPHost, Port: c.SMTPPort, Security: c.Security,
		Username: c.Username, Password: c.Password, From: c.From, To: c.To,
	}
}

func (m *Email) Name() string { return m.name }

// Send implements Notifier. With starttls, a server that does not offer
// STARTTLS is an error: the password and the alert must not travel in clear.
func (m *Email) Send(ctx context.Context, e Event) error {
	from, err := mail.ParseAddress(m.From)
	if err != nil {
		return fmt.Errorf("parse from: %w", err)
	}
	to, err := parseAddresses(m.To)
	if err != nil {
		return fmt.Errorf("parse to: %w", err)
	}
	msg, err := message(from, to, e)
	if err != nil {
		return err
	}

	conn, err := m.dial(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
	}

	c, err := smtp.NewClient(conn, m.Host)
	if err != nil {
		return fmt.Errorf("smtp greeting: %w", err)
	}
	defer c.Close()
	if err := m.secure(c); err != nil {
		return err
	}
	if m.Username != "" {
		if err := c.Auth(smtp.PlainAuth("", m.Username, m.Password, m.Host)); err != nil {
			return fmt.Errorf("smtp auth: %w", err)
		}
	}
	return deliver(c, from, to, msg)
}

func parseAddresses(list []string) ([]*mail.Address, error) {
	addrs := make([]*mail.Address, 0, len(list))
	for _, s := range list {
		a, err := mail.ParseAddress(s)
		if err != nil {
			return nil, err
		}
		addrs = append(addrs, a)
	}
	return addrs, nil
}

func (m *Email) dial(ctx context.Context) (net.Conn, error) {
	addr := net.JoinHostPort(m.Host, strconv.Itoa(m.Port))
	if m.Security == config.SMTPTLS {
		d := tls.Dialer{Config: m.tlsConfig()}
		return d.DialContext(ctx, "tcp", addr)
	}
	var d net.Dialer
	return d.DialContext(ctx, "tcp", addr)
}

func (m *Email) secure(c *smtp.Client) error {
	if m.Security != config.SMTPStartTLS {
		return nil
	}
	if ok, _ := c.Extension("STARTTLS"); !ok {
		return errors.New("smtp server does not offer STARTTLS")
	}
	if err := c.StartTLS(m.tlsConfig()); err != nil {
		return fmt.Errorf("smtp starttls: %w", err)
	}
	return nil
}

func (m *Email) tlsConfig() *tls.Config {
	return &tls.Config{ServerName: m.Host, RootCAs: m.RootCAs, MinVersion: tls.VersionTLS12}
}

func deliver(c *smtp.Client, from *mail.Address, to []*mail.Address, msg []byte) error {
	if err := c.Mail(from.Address); err != nil {
		return fmt.Errorf("smtp mail from: %w", err)
	}
	for _, rcpt := range to {
		if err := c.Rcpt(rcpt.Address); err != nil {
			return fmt.Errorf("smtp rcpt to: %w", err)
		}
	}
	w, err := c.Data()
	if err != nil {
		return fmt.Errorf("smtp data: %w", err)
	}
	if _, err := w.Write(msg); err != nil {
		return fmt.Errorf("smtp data: %w", err)
	}
	if err := w.Close(); err != nil {
		return fmt.Errorf("smtp data: %w", err)
	}
	return c.Quit()
}

// message renders a plain-text email. The subject is the first line of the
// event text; header values are encoded, so no input can inject headers.
func message(from *mail.Address, to []*mail.Address, e Event) ([]byte, error) {
	text := e.Text()
	subject, _, _ := strings.Cut(text, "\n")
	subject = strings.ReplaceAll(subject, "\r", " ")

	recipients := make([]string, len(to))
	for i, a := range to {
		recipients[i] = a.String()
	}

	var buf bytes.Buffer
	header := func(k, v string) { fmt.Fprintf(&buf, "%s: %s\r\n", k, v) }
	header("From", from.String())
	header("To", strings.Join(recipients, ", "))
	header("Subject", mime.QEncoding.Encode("utf-8", subject))
	header("Date", e.At.Format(time.RFC1123Z))
	header("MIME-Version", "1.0")
	header("Content-Type", "text/plain; charset=utf-8")
	header("Content-Transfer-Encoding", "quoted-printable")
	buf.WriteString("\r\n")

	qp := quotedprintable.NewWriter(&buf)
	body := fmt.Sprintf("%s\n\nAt: %s\n\n-- \nSent by pantau\n", text, e.At.UTC().Format(time.RFC1123))
	if _, err := qp.Write([]byte(body)); err != nil {
		return nil, err
	}
	if err := qp.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
