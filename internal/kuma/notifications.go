package kuma

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/andrianjunior8/pantau/internal/config"
)

const defaultTelegramServer = "https://api.telegram.org"

// notifications converts the active notifications that imported monitors
// use, in database order, and returns the pantau notifier name for each
// converted Kuma notification ID. origin holds the Kuma ID of each monitor.
func (c *converter) notifications(src *Source, origin []int64) map[int64]string {
	used := map[int64]bool{}
	for _, monitorID := range origin {
		for _, id := range src.Links[monitorID] {
			used[id] = true
		}
	}

	names := map[int64]string{}
	for _, n := range src.Notifications {
		if !used[n.ID] {
			continue
		}
		if n.Name == "" {
			n.Name = fmt.Sprintf("Notification %d", n.ID)
		}
		if !n.Active {
			c.skip("notification", n.Name, "disabled in Uptime Kuma")
			continue
		}
		base := config.Slugify(n.Name)
		if base == "" {
			base = fmt.Sprintf("notifier-%d", n.ID)
		}
		name := uniqueName(base, c.notifierIDs)
		notifier, reason := c.notifier(n, name)
		if reason != "" {
			delete(c.notifierIDs, name)
			c.skip("notification", n.Name, reason)
			continue
		}
		c.res.File.Notifiers = append(c.res.File.Notifiers, notifier)
		names[n.ID] = name
	}
	return names
}

// notifier converts one notification; name is its unique pantau name and
// prefixes its secrets.
func (c *converter) notifier(n Notification, name string) (PantauNotifier, string) {
	get := func(key string) string { return configString(n.Config, key) }
	need := func(fields ...string) string {
		for _, f := range fields {
			if get(f) == "" {
				return fmt.Sprintf("%s is empty", f)
			}
		}
		return ""
	}
	pn := PantauNotifier{Name: name}

	switch n.Type {
	case "telegram":
		if reason := need("telegramBotToken", "telegramChatID"); reason != "" {
			return pn, reason
		}
		pn.Type = config.NotifierTelegram
		pn.BotToken = c.secret(envName(name, "bot_token"), get("telegramBotToken"))
		pn.ChatID = get("telegramChatID")
		if server := strings.TrimRight(get("telegramServerUrl"), "/"); server != "" && server != defaultTelegramServer {
			c.warn("notification", n.Name, "uses the Telegram server %s; pantau always uses %s", server, defaultTelegramServer)
		}
		if get("telegramMessageThreadID") != "" {
			c.warn("notification", n.Name, "posts to a topic thread; pantau posts to the chat itself")
		}
	case "discord":
		if reason := need("discordWebhookUrl"); reason != "" {
			return pn, reason
		}
		pn.Type = config.NotifierDiscord
		pn.URL = c.secret(envName(name, "webhook_url"), get("discordWebhookUrl"))
	case "slack":
		if reason := need("slackwebhookURL"); reason != "" {
			return pn, reason
		}
		pn.Type = config.NotifierSlack
		pn.URL = c.secret(envName(name, "webhook_url"), get("slackwebhookURL"))
	case "webhook":
		if reason := need("webhookURL"); reason != "" {
			return pn, reason
		}
		pn.Type = config.NotifierWebhook
		pn.URL = c.secret(envName(name, "url"), get("webhookURL"))
		c.warn("notification", n.Name, "pantau's webhook JSON differs from Uptime Kuma's; update the receiving end (see README, \"Other channels\")")
	case "smtp":
		return c.emailNotifier(n, pn)
	default:
		return pn, fmt.Sprintf("type %q is not supported (pantau has telegram, discord, slack, webhook and email)", n.Type)
	}
	return pn, ""
}

func (c *converter) emailNotifier(n Notification, pn PantauNotifier) (PantauNotifier, string) {
	get := func(key string) string { return configString(n.Config, key) }
	pn.Type = config.NotifierEmail
	pn.SMTPHost = get("smtpHost")
	pn.From = get("smtpFrom")
	pn.To = splitAddresses(get("smtpTo"), get("smtpCC"))
	if pn.SMTPHost == "" || pn.From == "" || len(pn.To) == 0 {
		return pn, "smtpHost, smtpFrom or smtpTo is empty"
	}
	if get("smtpCC") != "" {
		c.warn("notification", n.Name, "CC recipients were added to \"to\"")
	}
	if get("smtpBCC") != "" {
		c.warn("notification", n.Name, "BCC recipients were left out: pantau has no BCC, and listing them in \"to\" would reveal them")
	}

	port, _ := strconv.Atoi(get("smtpPort"))
	if port > 0 && port != config.DefaultSMTPPort {
		pn.SMTPPort = port
	}
	user, password := get("smtpUsername"), get("smtpPassword")
	if (user == "") != (password == "") {
		c.warn("notification", n.Name, "has only a username or only a password; pantau needs both, so login was left out")
		user, password = "", ""
	}
	pn.Username = user
	if password != "" {
		pn.Password = c.secret(envName(pn.Name, "password"), password)
	}

	// nodemailer: secure means TLS from the start; otherwise STARTTLS when
	// offered, unless ignored.
	switch {
	case configBool(n.Config, "smtpSecure"):
		if port != 465 {
			pn.Security = config.SMTPTLS
		}
	case configBool(n.Config, "smtpIgnoreSTARTTLS") && password == "":
		pn.Security = config.SMTPNone
	case configBool(n.Config, "smtpIgnoreSTARTTLS"):
		c.warn("notification", n.Name, "skips STARTTLS in Uptime Kuma; pantau requires it when sending a password")
	case port == 465:
		pn.Security = config.SMTPStartTLS // pantau would otherwise assume TLS on 465
	}
	if configBool(n.Config, "smtpIgnoreTLSError") {
		c.warn("notification", n.Name, "ignores TLS errors in Uptime Kuma, but pantau verifies the server's certificate")
	}
	return pn, ""
}

// splitAddresses splits comma-separated address lists into one list.
func splitAddresses(lists ...string) []string {
	var out []string
	for _, list := range lists {
		for _, a := range strings.Split(list, ",") {
			if a = strings.TrimSpace(a); a != "" {
				out = append(out, a)
			}
		}
	}
	return out
}

// configString reads a provider setting, which Kuma may store as a string,
// a number or a boolean.
func configString(cfg map[string]any, key string) string {
	switch v := cfg[key].(type) {
	case nil:
		return ""
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return fmt.Sprint(v)
	}
}

func configBool(cfg map[string]any, key string) bool {
	switch v := cfg[key].(type) {
	case bool:
		return v
	case string:
		b, _ := strconv.ParseBool(v)
		return b
	case float64:
		return v != 0
	default:
		return false
	}
}
