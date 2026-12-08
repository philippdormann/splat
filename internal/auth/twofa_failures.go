// Rejected second-factor codes are counted per user so an operator can be
// emailed when a run of guesses looks like an attack. The counter lives in
// the database (not in process memory): it survives restarts and is shared
// by every server process pointed at the same instance.
package auth

import (
	"database/sql"
	"errors"
	"time"
)

const (
	// twoFAFailureWindow bounds one run of wrong codes. A quiet period
	// starts a fresh counter instead of alerting on old attempts.
	twoFAFailureWindow = 15 * time.Minute
	// twoFAFailureAlertAfter is the number of wrong codes that triggers one
	// security email per window.
	twoFAFailureAlertAfter = 5
)

// Record2FAFailure records a rejected second-factor code and reports
// whether this failure crossed the alert threshold for the current window.
// Database errors fail closed (no alert) rather than mailing on a guess.
func (s *Store) Record2FAFailure(userID int64) bool {
	now := time.Now().UTC()
	started := now.Format(time.RFC3339Nano)

	var attempts int
	var windowStart, notified string
	err := s.db.QueryRow(`SELECT attempts, window_started_at, notified_at FROM user_2fa_failures WHERE user_id = ?`, userID).
		Scan(&attempts, &windowStart, &notified)
	if errors.Is(err, sql.ErrNoRows) {
		_, err = s.db.Exec(`INSERT INTO user_2fa_failures (user_id, attempts, window_started_at, notified_at) VALUES (?, 1, ?, '')`, userID, started)
		return err == nil && twoFAFailureAlertAfter <= 1
	}
	if err != nil {
		return false
	}
	first, parseErr := time.Parse(time.RFC3339Nano, windowStart)
	if parseErr != nil || first.After(now) || now.Sub(first) > twoFAFailureWindow {
		attempts, notified, windowStart = 1, "", started
	} else {
		attempts++
	}

	alert := attempts >= twoFAFailureAlertAfter && notified == ""
	if alert {
		notified = started
	}
	_, err = s.db.Exec(`UPDATE user_2fa_failures SET attempts = ?, window_started_at = ?, notified_at = ? WHERE user_id = ?`,
		attempts, windowStart, notified, userID)
	return err == nil && alert
}

// Clear2FAFailures resets the counter after a successful second factor or
// when the factor is turned off/reset, so a later run starts from scratch.
func (s *Store) Clear2FAFailures(userID int64) {
	_, _ = s.db.Exec(`DELETE FROM user_2fa_failures WHERE user_id = ?`, userID)
}
