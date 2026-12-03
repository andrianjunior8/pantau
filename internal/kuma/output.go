package kuma

import (
	"bytes"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/andrianjunior8/pantau/internal/config"
)

// File is the generated pantau.yaml. Its fields mirror config.Config but
// omit what is empty or default, so the result reads like a hand-written file.
type File struct {
	Notifiers []PantauNotifier `yaml:"notifiers,omitempty"`
	Monitors  []PantauMonitor  `yaml:"monitors"`
}

// PantauNotifier is one generated notifiers entry.
type PantauNotifier struct {
	Name     string   `yaml:"name"`
	Type     string   `yaml:"type"`
	BotToken string   `yaml:"bot_token,omitempty"`
	ChatID   string   `yaml:"chat_id,omitempty"`
	URL      string   `yaml:"url,omitempty"`
	SMTPHost string   `yaml:"smtp_host,omitempty"`
	SMTPPort int      `yaml:"smtp_port,omitempty"`
	Security string   `yaml:"security,omitempty"`
	Username string   `yaml:"username,omitempty"`
	Password string   `yaml:"password,omitempty"`
	From     string   `yaml:"from,omitempty"`
	To       []string `yaml:"to,omitempty"`
}

// PantauMonitor is one generated monitors entry.
type PantauMonitor struct {
	ID               string            `yaml:"id,omitempty"`
	Name             string            `yaml:"name"`
	Type             string            `yaml:"type"`
	Target           string            `yaml:"target"`
	Interval         string            `yaml:"interval,omitempty"`
	Timeout          string            `yaml:"timeout,omitempty"`
	FailureThreshold int               `yaml:"failure_threshold,omitempty"`
	Method           string            `yaml:"method,omitempty"`
	Headers          map[string]string `yaml:"headers,omitempty"`
	ExpectedStatus   []any             `yaml:"expected_status,omitempty,flow"`
	Keyword          string            `yaml:"keyword,omitempty"`
	RecordType       string            `yaml:"record_type,omitempty"`
	Resolver         string            `yaml:"resolver,omitempty"`
	Packets          int               `yaml:"packets,omitempty"`
	Notify           []string          `yaml:"notify,omitempty,flow"`
}

// YAML renders the file with a header that says where it came from.
func (f *File) YAML(now time.Time) ([]byte, error) {
	var buf bytes.Buffer
	fmt.Fprintf(&buf, "# Imported from Uptime Kuma by `pantau import kuma` on %s.\n", now.Format("2006-01-02"))
	buf.WriteString("# Review it before use: see the import report for what was skipped or changed.\n")
	buf.WriteString("# Secrets are read from environment variables; their values are in the .env file.\n\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(f); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// EnvFile renders secrets as KEY=value lines, sorted by key. The format suits
// `docker run --env-file` and systemd's EnvironmentFile=.
func EnvFile(env map[string]string) []byte {
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var buf bytes.Buffer
	buf.WriteString("# Secrets imported from Uptime Kuma. Keep this file private.\n")
	for _, k := range keys {
		fmt.Fprintf(&buf, "%s=%s\n", k, env[k])
	}
	return buf.Bytes()
}

// Validate parses the rendered YAML with pantau's own loader, with the
// secrets in env standing in for the environment, so a file pantau would
// reject is never written.
func Validate(yamlText []byte, env map[string]string) error {
	expanded := os.Expand(string(yamlText), func(k string) string { return env[k] })
	if _, err := config.Parse([]byte(expanded)); err != nil {
		return fmt.Errorf("generated config is invalid (please report this as a bug): %w", err)
	}
	return nil
}

// envName turns parts into an environment variable name: MY_API_PASSWORD.
func envName(parts ...string) string {
	name := strings.ToUpper(strings.Join(parts, "_"))
	return strings.ReplaceAll(name, "-", "_")
}
