package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

var event = Event{
	MonitorID: "api", MonitorName: "API", Target: "https://api.example.com",
	From: "up", To: "down", Message: "HTTP 503", At: time.Now(),
}

func capture(t *testing.T, status int) (*httptest.Server, *map[string]any, *string) {
	t.Helper()
	var body map[string]any
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		if r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("content-type = %q", r.Header.Get("Content-Type"))
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("request body is not JSON: %v", err)
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(srv.Close)
	return srv, &body, &path
}

func TestTelegram(t *testing.T) {
	srv, body, path := capture(t, http.StatusOK)
	tg := &Telegram{name: "tg", Token: "TOKEN", ChatID: "42", APIBase: srv.URL}
	if err := tg.Send(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if *path != "/botTOKEN/sendMessage" {
		t.Errorf("path = %q", *path)
	}
	if (*body)["chat_id"] != "42" || !strings.Contains((*body)["text"].(string), "API is DOWN") {
		t.Errorf("body = %v", *body)
	}
}

func TestDiscord(t *testing.T) {
	srv, body, _ := capture(t, http.StatusNoContent)
	e := event
	e.To = "up"
	if err := (&Discord{URL: srv.URL}).Send(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains((*body)["content"].(string), "back UP") {
		t.Errorf("body = %v", *body)
	}
}

func TestSlack(t *testing.T) {
	srv, body, _ := capture(t, http.StatusOK)
	if err := (&Slack{URL: srv.URL}).Send(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains((*body)["text"].(string), "API is DOWN") {
		t.Errorf("body = %v", *body)
	}
}

func TestEventText(t *testing.T) {
	for _, tt := range []struct{ from, to, want string }{
		{"up", "down", "🔴 API is DOWN"},
		{"up", "degraded", "🟡 API is DEGRADED"},
		{"down", "degraded", "🟡 API is responding again but DEGRADED"},
		{"down", "up", "🟢 API is back UP"},
		{"degraded", "up", "🟢 API is healthy again"},
	} {
		e := event
		e.From, e.To = tt.from, tt.to
		if got := e.Text(); !strings.HasPrefix(got, tt.want+"\n") {
			t.Errorf("%s->%s: %q", tt.from, tt.to, got)
		}
	}
}

func TestWebhookSendsRawEvent(t *testing.T) {
	srv, body, _ := capture(t, http.StatusOK)
	if err := (&Webhook{URL: srv.URL}).Send(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	if (*body)["monitor_id"] != "api" || (*body)["to"] != "down" {
		t.Errorf("body = %v", *body)
	}
}

func TestErrorStatusIsReported(t *testing.T) {
	srv, _, _ := capture(t, http.StatusBadRequest)
	err := (&Webhook{URL: srv.URL}).Send(context.Background(), event)
	if err == nil || !strings.Contains(err.Error(), "status 400") {
		t.Fatalf("err = %v", err)
	}
}

func TestTelegramErrorDoesNotLeakToken(t *testing.T) {
	// Port 1 on localhost refuses connections, producing a *url.Error.
	tg := &Telegram{Token: "SUPER-SECRET", ChatID: "1", APIBase: "http://127.0.0.1:1"}
	err := tg.Send(context.Background(), event)
	if err == nil {
		t.Fatal("expected error")
	}
	if strings.Contains(err.Error(), "SUPER-SECRET") {
		t.Fatalf("error leaks token: %v", err)
	}
}
