package notifications

import (
	"fmt"

	"github.com/philippdormann/splat/internal/email"
)

// SendInviteEmail delivers a team invitation through the first enabled
// SMTP integration. Returns nil (no-op) when no SMTP integration is
// configured, so invite creation never fails for missing email infra:
// the token link is always returned for manual copy.
func (s *Store) SendInviteEmail(toEmail, username, link string) error {
	cfg, ok, err := s.firstSMTPConfig()
	if err != nil || !ok {
		return err
	}
	subject := "[Splat] You are invited to join Splat"
	body := fmt.Sprintf("Hi %s,\n\nYou have been invited to join Splat.\n\nAccept your invitation (expires in 48 hours):\n%s\n\nIf you did not expect this, ignore this email.\n", username, link)
	return email.SendRaw(cfg, toEmail, subject, body)
}
