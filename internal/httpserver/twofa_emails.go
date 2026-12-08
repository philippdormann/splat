package httpserver

import (
	"fmt"
	"strings"
	"time"
)

// Account-security notices use the same SMTP integration as invitations.
// They are best-effort: a delivery failure is logged, never returned to the
// user as a failed 2FA change or login.
type twoFAEmailKind string

const (
	twoFAEnabled           twoFAEmailKind = "enabled"
	twoFADisabled          twoFAEmailKind = "disabled"
	twoFAReset             twoFAEmailKind = "reset"
	twoFACodesRolled       twoFAEmailKind = "codes_rolled"
	twoFATooManyCodes      twoFAEmailKind = "too_many_wrong_codes"
	passkeyAdded           twoFAEmailKind = "passkey_added"
	passkeyRemoved         twoFAEmailKind = "passkey_removed"
	passkeyPasswordlessOn  twoFAEmailKind = "passkey_passwordless_enabled"
	passkeyPasswordlessOff twoFAEmailKind = "passkey_passwordless_disabled"
	passkeyCodesRolled     twoFAEmailKind = "passkey_codes_regenerated"
	passkeysReset          twoFAEmailKind = "passkeys_reset"
)

// notifyPasskeyChange reuses the best-effort security-email path so a
// passkey change is announced exactly like a TOTP change.
func (s *Server) notifyPasskeyChange(userID int64, kind twoFAEmailKind) {
	s.notify2FAChange(userID, kind)
}

// notify2FAChange emails the affected user (when they have an address) about
// a change to their second factor or a run of rejected codes.
func (s *Server) notify2FAChange(userID int64, kind twoFAEmailKind) {
	if s.Notifications == nil || s.Auth == nil {
		return
	}
	to := s.Auth.EmailOf(userID)
	if to == "" {
		return
	}
	subject, body := s.twoFAEmail(userID, kind)
	if s.PublicURL != "" {
		body += "\nSecurity settings: " + strings.TrimSuffix(s.PublicURL, "/") + "/security\n"
	}
	body += "If this was not you, contact your administrator.\n"
	if err := s.Notifications.SendSecurityEmail(to, subject, body); err != nil {
		s.Logger.Error("send two-factor security email", "error", err, "user_id", userID, "event", string(kind))
	}
}

func (s *Server) twoFAEmail(userID int64, kind twoFAEmailKind) (subject, body string) {
	username := s.Auth.UsernameOf(userID)
	at := time.Now().UTC().Format(time.RFC3339)
	switch kind {
	case twoFAEnabled:
		return "Two-factor authentication enabled",
			fmt.Sprintf("Hi %s,\n\nTwo-factor authentication was enabled for your Splat account at %s.\nTen single-use recovery codes were generated when you set it up; store them somewhere safe.\n", username, at)
	case twoFADisabled:
		return "Two-factor authentication disabled",
			fmt.Sprintf("Hi %s,\n\nTwo-factor authentication was disabled for your Splat account at %s.\nYour recovery codes were discarded.\n", username, at)
	case twoFAReset:
		return "Two-factor authentication reset",
			fmt.Sprintf("Hi %s,\n\nAn administrator reset two-factor authentication for your Splat account at %s.\nYou will need to set up a new authenticator at your next sign-in.\n", username, at)
	case twoFACodesRolled:
		return "Two-factor recovery codes replaced",
			fmt.Sprintf("Hi %s,\n\nYour Splat recovery codes were replaced at %s.\nThe old codes no longer work; store the new ones somewhere safe.\n", username, at)
	case twoFATooManyCodes:
		return "Multiple failed two-factor attempts",
			fmt.Sprintf("Hi %s,\n\nWe rejected several incorrect two-factor codes for your Splat account at %s.\nIf someone else is trying to sign in as you, change your password or contact your administrator.\n", username, at)
	case passkeyAdded:
		return "Passkey added",
			fmt.Sprintf("Hi %s,\n\nA passkey was added to your Splat account at %s.\nIf this was not you, remove it under Security settings immediately.\n", username, at)
	case passkeyRemoved:
		return "Passkey removed",
			fmt.Sprintf("Hi %s,\n\nA passkey was removed from your Splat account at %s.\n", username, at)
	case passkeyPasswordlessOn:
		return "Password sign-in disabled for your account",
			fmt.Sprintf("Hi %s,\n\nYour Splat account now signs in with a passkey at %s.\nTen single-use recovery codes were generated; store them somewhere safe in case you lose all your devices.\n", username, at)
	case passkeyPasswordlessOff:
		return "Password sign-in restored for your account",
			fmt.Sprintf("Hi %s,\n\nPassword sign-in was restored for your Splat account at %s.\nYour passkey recovery codes were discarded.\n", username, at)
	case passkeyCodesRolled:
		return "Passkey recovery codes replaced",
			fmt.Sprintf("Hi %s,\n\nYour Splat passkey recovery codes were replaced at %s.\nThe old codes no longer work; store the new ones somewhere safe.\n", username, at)
	case passkeysReset:
		return "Passkeys reset by an administrator",
			fmt.Sprintf("Hi %s,\n\nAn administrator removed all passkeys and passkey recovery codes from your Splat account at %s.\nAsk them for a new password before signing in again.\n", username, at)
	default:
		return "Two-factor authentication security notice", fmt.Sprintf("Hi %s,\n", username)
	}
}
