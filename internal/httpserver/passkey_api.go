package httpserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/philippdormann/splat/internal/audit"
	"github.com/philippdormann/splat/internal/auth"
)

// Passkey HTTP API. Registration is session-only; login is a discoverable
// WebAuthn ceremony (no username needed) that can also be started in
// conditional mediation so browsers offer passkeys in the username field's
// autofill. A passkey assertion counts as MFA, so it issues a session
// directly even when instance-wide 2FA is required.

func (s *Server) passkeyEnabled(w http.ResponseWriter) bool {
	if !s.Passkeys.Enabled() {
		writeAPIError(w, http.StatusNotFound, "passkeys are not available")
		return false
	}
	return true
}

func (s *Server) passkeyUser(r *http.Request) (int64, bool) {
	return s.sessionUser(r)
}

func (s *Server) apiPasskeyConfig(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled": s.Passkeys.Enabled(),
		"rpId":    s.Passkeys.RPID(),
	})
}

func (s *Server) apiPasskeyStatus(w http.ResponseWriter, r *http.Request) {
	userID, ok := s.passkeyUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	passkeys, err := s.Passkeys.List(userID)
	if err != nil {
		s.Logger.Error("list passkeys", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"enabled":                s.Passkeys.Enabled(),
		"rpId":                   s.Passkeys.RPID(),
		"passkeys":               passkeys,
		"passwordless":           s.Passkeys.Passwordless(userID),
		"recoveryCodesRemaining": s.Passkeys.PasskeyRecoveryCodesRemaining(userID),
	})
}

func (s *Server) apiPasskeyRegisterBegin(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyEnabled(w) {
		return
	}
	userID, ok := s.passkeyUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	creation, ceremony, err := s.Passkeys.BeginRegistration(userID)
	if err != nil {
		s.Logger.Error("begin passkey registration", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"publicKey": creation.Response, "ceremony": ceremony})
}

func (s *Server) apiPasskeyRegisterFinish(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyEnabled(w) {
		return
	}
	userID, ok := s.passkeyUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var input struct {
		Ceremony   string          `json:"ceremony"`
		Name       string          `json:"name"`
		Credential json.RawMessage `json:"credential"`
	}
	if !decodeJSON(r, &input) || input.Ceremony == "" || len(input.Credential) == 0 {
		writeAPIError(w, http.StatusBadRequest, "ceremony and credential are required")
		return
	}
	p, err := s.Passkeys.FinishRegistration(userID, input.Ceremony, input.Name, input.Credential)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "could not register passkey: "+err.Error())
		return
	}
	s.audit(r, audit.PasskeyAdded, "passkey", strconv.FormatInt(p.ID, 10), `{"name":`+jsonString(input.Name)+`}`)
	s.notifyPasskeyChange(userID, passkeyAdded)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "passkey": p})
}

func (s *Server) apiPasskeyDelete(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyEnabled(w) {
		return
	}
	userID, ok := s.passkeyUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.Passkeys.Delete(userID, id); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.audit(r, audit.PasskeyRemoved, "passkey", strconv.FormatInt(id, 10), "{}")
	s.notifyPasskeyChange(userID, passkeyRemoved)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiPasskeyRename(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyEnabled(w) {
		return
	}
	userID, ok := s.passkeyUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	var input struct {
		Name string `json:"name"`
	}
	if !decodeJSON(r, &input) || input.Name == "" {
		writeAPIError(w, http.StatusBadRequest, "name is required")
		return
	}
	if err := s.Passkeys.Rename(userID, id, input.Name); err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// jsonString quotes a value for embedding in an audit detail string.
func jsonString(v string) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (s *Server) apiPasskeyLoginBegin(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyEnabled(w) {
		return
	}
	var input struct {
		Conditional bool `json:"conditional"`
	}
	_ = decodeJSON(r, &input)
	assertion, ceremony, err := s.Passkeys.BeginLogin(input.Conditional)
	if err != nil {
		s.Logger.Error("begin passkey login", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"publicKey": assertion.Response,
		"mediation": assertion.Mediation,
		"ceremony":  ceremony,
	})
}

func (s *Server) apiPasskeyLoginFinish(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyEnabled(w) {
		return
	}
	var input struct {
		Ceremony   string          `json:"ceremony"`
		Credential json.RawMessage `json:"credential"`
	}
	if !decodeJSON(r, &input) || input.Ceremony == "" || len(input.Credential) == 0 {
		writeAPIError(w, http.StatusBadRequest, "ceremony and credential are required")
		return
	}
	userID, credentialID, err := s.Passkeys.FinishLogin(input.Ceremony, input.Credential)
	if err != nil {
		// One generic rejection: a bad assertion, an expired ceremony and
		// an unknown credential are indistinguishable to the caller.
		s.auditAs(0, "", s.clientIP(r), audit.LoginFailed, "user", "", `{"via":"passkey"}`)
		writeAPIError(w, http.StatusUnauthorized, "invalid passkey")
		return
	}
	if err := s.issuePasskeySession(w, r, userID, "passkey", credentialID); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// apiPasskeyLoginRecovery is the rescue path for passwordless accounts that
// lost every device. Codes are single-use and the response stays generic so
// usernames and code validity cannot be probed.
func (s *Server) apiPasskeyLoginRecovery(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyEnabled(w) {
		return
	}
	var input struct {
		Username string `json:"username"`
		Code     string `json:"code"`
	}
	if !decodeJSON(r, &input) || input.Username == "" || input.Code == "" {
		writeAPIError(w, http.StatusBadRequest, "username and code are required")
		return
	}
	var userID int64
	err := s.DB.QueryRow(`SELECT id FROM users WHERE username = ?`, input.Username).Scan(&userID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		s.Logger.Error("passkey recovery lookup", "error", err)
	}
	if errors.Is(err, sql.ErrNoRows) || !s.Passkeys.UsePasskeyRecoveryCode(userID, input.Code) {
		s.auditAs(0, input.Username, s.clientIP(r), audit.LoginFailed, "user", "", `{"via":"passkey_recovery_code"}`)
		writeAPIError(w, http.StatusUnauthorized, "invalid recovery code")
		return
	}
	if err := s.issuePasskeySession(w, r, userID, "passkey_recovery_code", ""); err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) issuePasskeySession(w http.ResponseWriter, r *http.Request, userID int64, via, credentialID string) error {
	token, expires, err := s.Auth.CreateSession(userID)
	if err != nil {
		return err
	}
	auth.SetSessionCookie(w, token, expires, s.CookieSecure)
	detail := `{"via":` + jsonString(via)
	if credentialID != "" {
		detail += `,"credential":` + jsonString(credentialID)
	}
	detail += "}"
	s.auditAs(userID, s.Auth.UsernameOf(userID), s.clientIP(r), audit.Login, "user", strconv.FormatInt(userID, 10), detail)
	_ = s.Auth.TouchLastLogin(userID)
	return nil
}

func (s *Server) apiPasskeyPasswordlessEnable(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyEnabled(w) {
		return
	}
	userID, ok := s.passkeyUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var input struct {
		Password string `json:"password"`
	}
	if !decodeJSON(r, &input) || !s.checkPassword(w, r, userID, input.Password) {
		return
	}
	codes, err := s.Passkeys.EnablePasswordless(userID)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.audit(r, audit.PasskeyPasswordlessOn, "user", strconv.FormatInt(userID, 10), "{}")
	s.notifyPasskeyChange(userID, passkeyPasswordlessOn)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "recoveryCodes": codes})
}

func (s *Server) apiPasskeyPasswordlessDisable(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyEnabled(w) {
		return
	}
	userID, ok := s.passkeyUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var input struct {
		Password string `json:"password"`
	}
	if !decodeJSON(r, &input) || !s.checkPassword(w, r, userID, input.Password) {
		return
	}
	if err := s.Passkeys.DisablePasswordless(userID); err != nil {
		s.Logger.Error("disable passwordless", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r, audit.PasskeyPasswordlessOff, "user", strconv.FormatInt(userID, 10), "{}")
	s.notifyPasskeyChange(userID, passkeyPasswordlessOff)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiPasskeyRecoveryRegenerate(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyEnabled(w) {
		return
	}
	userID, ok := s.passkeyUser(r)
	if !ok {
		writeAPIError(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var input struct {
		Password string `json:"password"`
	}
	if !decodeJSON(r, &input) || !s.checkPassword(w, r, userID, input.Password) {
		return
	}
	codes, err := s.Passkeys.RegeneratePasskeyRecoveryCodes(userID)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.audit(r, audit.PasskeyCodesRolled, "user", strconv.FormatInt(userID, 10), "{}")
	s.notifyPasskeyChange(userID, passkeyCodesRolled)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "recoveryCodes": codes})
}

// apiUsersResetPasskeys lets an admin recover a locked-out passwordless
// account: all passkeys and recovery codes stop working and password sign-in
// is restored. An admin should set a fresh password immediately afterwards.
func (s *Server) apiUsersResetPasskeys(w http.ResponseWriter, r *http.Request) {
	if !s.passkeyEnabled(w) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.Passkeys.ResetAll(id); err != nil {
		s.Logger.Error("reset passkeys", "error", err, "user_id", id)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	// A passkey reset revokes live sessions and assistant connections
	// too: an attacker holding either must not keep access after the
	// credential rescue.
	s.revokeSessionsAndAssistants(id)
	s.audit(r, audit.PasskeysReset, "user", strconv.FormatInt(id, 10), "{}")
	s.notifyPasskeyChange(id, passkeysReset)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
