package notifications

import (
	"encoding/json"

	"github.com/philippdormann/splat/internal/email"
)

// securitySubject prefixes account-security notices so mail rules can
// separate them from issue alerts and invitations.
const securitySubject = "[Splat] Security: "

// SendSecurityEmail delivers a plain-text account-security notice through
// the first enabled SMTP integration. Like invitations, it is best-effort:
// a missing or broken mail integration never fails the underlying change.
func (s *Store) SendSecurityEmail(toEmail, subject, body string) error {
	cfg, ok, err := s.firstSMTPConfig()
	if err != nil || !ok {
		return err
	}
	return email.SendRaw(cfg, toEmail, securitySubject+subject, body)
}

// firstSMTPConfig reads the first enabled SMTP integration's credentials.
// Integrations without a host or sender are skipped, so an incomplete row
// cannot block mail delivered by a later one.
func (s *Store) firstSMTPConfig() (email.Config, bool, error) {
	integrations, err := s.Integrations()
	if err != nil {
		return email.Config{}, false, err
	}
	for _, in := range integrations {
		if !in.IsEnabled || in.Provider != "smtp" {
			continue
		}
		host := credsString(in.Credentials, "host")
		from := credsString(in.Credentials, "from")
		if host == "" || from == "" {
			continue
		}
		username, _ := in.Credentials["username"].(string)
		password, _ := in.Credentials["password"].(string)
		useTLS := true
		if v, ok := in.Credentials["use_tls"].(bool); ok {
			useTLS = v
		}
		return email.Config{
			Host: host, Port: smtpPort(in.Credentials), Username: username,
			Password: password, From: from, UseTLS: useTLS,
		}, true, nil
	}
	return email.Config{}, false, nil
}

func smtpPort(creds map[string]any) int {
	switch v := creds["port"].(type) {
	case float64:
		return int(v)
	case int:
		return v
	case int64:
		return int(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			return int(n)
		}
	}
	return 587
}
