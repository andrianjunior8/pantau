// Package notify delivers state-change alerts and maintenance announcements
// to chat apps, email and webhooks.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	neturl "net/url"
	"strings"
	"time"

	"github.com/andrianjunior8/pantau/internal/config"
)

// Kinds of alert, sent as "kind" in webhook payloads.
const (
	KindStateChange        = "state_change"
	KindMaintenanceStarted = "maintenance_started"
	KindMaintenanceEnded   = "maintenance_ended"
)

// Alert is anything a notifier delivers. Webhooks receive it as JSON.
type Alert interface {
	// Text is the human-readable alert. Its first line is a summary.
	Text() string
	// OccurredAt is when the change happened.
	OccurredAt() time.Time
}

// Summary is the first line of an alert's text, for subjects and logs.
func Summary(a Alert) string {
	first, _, _ := strings.Cut(a.Text(), "\n")
	return first
}

// Event describes a confirmed state change of a monitor.
type Event struct {
	MonitorID   string    `json:"monitor_id"`
	MonitorName string    `json:"monitor_name"`
	Target      string    `json:"target"`
	From        string    `json:"from"`
	To          string    `json:"to"`
	Message     string    `json:"message"`
	At          time.Time `json:"at"`
}

// Text renders the event as a short human-readable message.
func (e Event) Text() string {
	var icon, verb string
	switch {
	case e.To == "up" && e.From == "degraded":
		icon, verb = "🟢", "is healthy again"
	case e.To == "up":
		icon, verb = "🟢", "is back UP"
	case e.To == "degraded" && e.From == "down":
		icon, verb = "🟡", "is responding again but DEGRADED"
	case e.To == "degraded":
		icon, verb = "🟡", "is DEGRADED"
	default:
		icon, verb = "🔴", "is DOWN"
	}
	return fmt.Sprintf("%s %s %s\n%s\n%s", icon, e.MonitorName, verb, e.Target, e.Message)
}

// OccurredAt implements Alert.
func (e Event) OccurredAt() time.Time { return e.At }

// MarshalJSON adds "kind" so webhook receivers can tell alerts apart.
func (e Event) MarshalJSON() ([]byte, error) {
	type fields Event // drops this method, avoiding recursion
	return json.Marshal(struct {
		Kind string `json:"kind"`
		fields
	}{KindStateChange, fields(e)})
}

// MaintenanceEvent announces that a maintenance window started or ended.
type MaintenanceEvent struct {
	Kind   string `json:"kind"` // KindMaintenanceStarted or KindMaintenanceEnded
	Window string `json:"window"`
	// Monitors names the covered monitors; empty means all of them.
	Monitors []string  `json:"monitors"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	At       time.Time `json:"at"`
}

// Text implements Alert.
func (e MaintenanceEvent) Text() string {
	affected := "all monitors"
	if len(e.Monitors) > 0 {
		affected = strings.Join(e.Monitors, ", ")
	}
	if e.Kind == KindMaintenanceEnded {
		return fmt.Sprintf("✅ Maintenance finished: %s\nAffected: %s\nAlerts are back on.", e.Window, affected)
	}
	return fmt.Sprintf("🔧 Maintenance started: %s\nAffects: %s\nUntil %s. Alerts are paused for these monitors.",
		e.Window, affected, e.End.Format("2006-01-02 15:04 MST"))
}

// OccurredAt implements Alert.
func (e MaintenanceEvent) OccurredAt() time.Time { return e.At }

// Notifier sends alerts somewhere.
type Notifier interface {
	Name() string
	Send(ctx context.Context, a Alert) error
}

var defaultClient = &http.Client{Timeout: 15 * time.Second}

// New builds a notifier from config.
func New(c config.NotifierConfig) (Notifier, error) {
	switch c.Type {
	case config.NotifierTelegram:
		return &Telegram{name: c.Name, Token: c.BotToken, ChatID: c.ChatID, APIBase: "https://api.telegram.org"}, nil
	case config.NotifierDiscord:
		return &Discord{name: c.Name, URL: c.URL}, nil
	case config.NotifierSlack:
		return &Slack{name: c.Name, URL: c.URL}, nil
	case config.NotifierWebhook:
		return &Webhook{name: c.Name, URL: c.URL}, nil
	case config.NotifierEmail:
		return newEmail(c), nil
	default:
		return nil, fmt.Errorf("unknown notifier type %q", c.Type)
	}
}

// Telegram sends messages through a bot.
type Telegram struct {
	name    string
	Token   string
	ChatID  string
	APIBase string
}

func (t *Telegram) Name() string { return t.name }

func (t *Telegram) Send(ctx context.Context, a Alert) error {
	url := fmt.Sprintf("%s/bot%s/sendMessage", t.APIBase, t.Token)
	return postJSON(ctx, url, map[string]any{
		"chat_id":                  t.ChatID,
		"text":                     a.Text(),
		"disable_web_page_preview": true,
	})
}

// Discord posts to a channel webhook.
type Discord struct {
	name string
	URL  string
}

func (d *Discord) Name() string { return d.name }

func (d *Discord) Send(ctx context.Context, a Alert) error {
	return postJSON(ctx, d.URL, map[string]any{"content": a.Text()})
}

// Slack posts to an incoming webhook.
type Slack struct {
	name string
	URL  string
}

func (s *Slack) Name() string { return s.name }

func (s *Slack) Send(ctx context.Context, a Alert) error {
	return postJSON(ctx, s.URL, map[string]any{"text": a.Text()})
}

// Webhook posts the raw event as JSON, for wiring into anything else
// (WhatsApp gateways, n8n, Zapier...).
type Webhook struct {
	name string
	URL  string
}

func (w *Webhook) Name() string { return w.name }

func (w *Webhook) Send(ctx context.Context, a Alert) error {
	return postJSON(ctx, w.URL, a)
}

func postJSON(ctx context.Context, url string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := defaultClient.Do(req)
	if err != nil {
		// *url.Error embeds the full URL, which for Telegram contains the bot
		// token. Drop it so secrets never reach the logs.
		var ue *neturl.Error
		if errors.As(err, &ue) {
			return fmt.Errorf("%s request failed: %w", ue.Op, ue.Err)
		}
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("status %d: %s", resp.StatusCode, bytes.TrimSpace(snippet))
	}
	return nil
}
