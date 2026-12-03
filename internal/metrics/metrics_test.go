package metrics

import (
	"strings"
	"testing"
	"time"
)

func TestWriteText(t *testing.T) {
	r := New()
	r.AddMonitor("web", `My "Web"`, "http")
	r.AddMonitor("cert", "Cert", "ssl")
	r.AddMonitor("idle", "Idle", "tcp")

	at := time.Unix(1_800_000_000, 0)
	expiry := time.Unix(1_900_000_000, 0)
	r.ObserveCheck("web", "up", 30*time.Millisecond, at, nil)
	r.ObserveCheck("web", "up", 2*time.Second, at, nil)
	r.ObserveCheck("web", "down", 20*time.Second, at, nil) // beyond the last bucket
	r.SetState("web", "down")
	r.ObserveCheck("cert", "degraded", 100*time.Millisecond, at, &expiry)
	r.SetState("cert", "degraded")
	r.SetMaintenance("cert", true)
	r.SetMaintenance("ghost", true)                     // unknown monitor is ignored
	r.ObserveCheck("ghost", "up", time.Second, at, nil) // unknown monitor is ignored
	r.IncNotification("tg", NotifySent)
	r.IncNotification("tg", NotifySent)
	r.IncNotification("tg", NotifyFailed)

	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	out := b.String()

	for _, want := range []string{
		`pantau_monitor_up{monitor="cert",name="Cert",type="ssl"} 1`,
		`pantau_monitor_up{monitor="web",name="My \"Web\"",type="http"} 0`,
		`pantau_monitor_degraded{monitor="cert"} 1`,
		`pantau_monitor_degraded{monitor="web"} 0`,
		`pantau_monitor_maintenance{monitor="cert"} 1`,
		`pantau_monitor_maintenance{monitor="idle"} 0`,
		`pantau_checks_total{monitor="web",status="down"} 1`,
		`pantau_checks_total{monitor="web",status="up"} 2`,
		`pantau_check_duration_seconds_bucket{monitor="web",le="0.05"} 1`,
		`pantau_check_duration_seconds_bucket{monitor="web",le="2.5"} 2`,
		`pantau_check_duration_seconds_bucket{monitor="web",le="10"} 2`,
		`pantau_check_duration_seconds_bucket{monitor="web",le="+Inf"} 3`,
		`pantau_check_duration_seconds_sum{monitor="web"} 22.03`,
		`pantau_check_duration_seconds_count{monitor="web"} 3`,
		`pantau_last_check_timestamp_seconds{monitor="web"} 1.8e+09`,
		`pantau_cert_expiry_timestamp_seconds{monitor="cert"} 1.9e+09`,
		`pantau_notifications_total{notifier="tg",result="failed"} 1`,
		`pantau_notifications_total{notifier="tg",result="sent"} 2`,
		"# TYPE pantau_check_duration_seconds histogram",
	} {
		if !strings.Contains(out, want+"\n") {
			t.Errorf("missing line %q", want)
		}
	}
	for _, unwanted := range []string{`pantau_monitor_up{monitor="idle"`, "ghost", `cert_expiry_timestamp_seconds{monitor="web"`} {
		if strings.Contains(out, unwanted) {
			t.Errorf("unexpected %q in output", unwanted)
		}
	}
}

func TestBucketBoundaryIsInclusive(t *testing.T) {
	r := New()
	r.AddMonitor("m", "m", "http")
	r.ObserveCheck("m", "up", 100*time.Millisecond, time.Now(), nil) // exactly le="0.1"
	var b strings.Builder
	if err := r.WriteText(&b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `pantau_check_duration_seconds_bucket{monitor="m",le="0.1"} 1`) {
		t.Errorf("a 0.1s check must count in le=\"0.1\":\n%s", b.String())
	}
}
