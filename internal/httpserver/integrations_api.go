package httpserver

import (
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/philippdormann/splat/internal/audit"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/webhooks"
)

func integrationJSON(in notifications.Integration) map[string]any {
	creds := map[string]any{}
	for k, v := range in.Credentials {
		creds[k] = v
	}
	// Mask secrets in responses; blank/• on write keeps the stored value.
	// Webhook URLs are capability URLs - mask the path for every provider.
	if u, _ := creds["url"].(string); u != "" {
		creds["url"] = maskURL(u)
	}
	switch in.Provider {
	case "telegram":
		if tok, _ := creds["bot_token"].(string); tok != "" {
			creds["bot_token"] = maskToken(tok)
		}
	case "smtp":
		if pw, _ := creds["password"].(string); pw != "" {
			creds["password"] = maskToken(pw)
		}
	case "generic":
		if sec, _ := creds["secret"].(string); sec != "" {
			creds["secret"] = maskToken(sec)
		}
		if hs, ok := creds["headers"].(map[string]any); ok {
			masked := map[string]any{}
			for k, v := range hs {
				if s, _ := v.(string); s != "" {
					masked[k] = maskToken(s)
				} else {
					masked[k] = v
				}
			}
			creds["headers"] = masked
		}
	}
	return map[string]any{
		"id": in.ID, "name": in.Name, "provider": in.Provider,
		"enabled": in.IsEnabled, "credentials": creds,
		"failureCount": in.FailureCount, "lastFailure": scrubKnownSecrets(in.LastFailure, in.Credentials),
	}
}

// mergeSecret keeps the stored secret when the client sends blank or a
// masked placeholder (mirrors the old bot-token convention). A mask sent
// with nothing stored behind it is rejected rather than being saved.
func mergeSecret(input, stored string) (string, error) {
	if input == "" {
		return stored, nil
	}
	if strings.Contains(input, "•") {
		if stored == "" {
			return "", fmt.Errorf("secret mask with no stored value")
		}
		return stored, nil
	}
	return input, nil
}

func toStringMap(v any) map[string]string {
	out := map[string]string{}
	if v == nil {
		return out
	}
	switch m := v.(type) {
	case map[string]string:
		for k, val := range m {
			out[k] = val
		}
	case map[string]any:
		for k, val := range m {
			if s, ok := val.(string); ok {
				out[k] = s
			}
		}
	}
	return out
}

func mergeCredentials(provider string, input map[string]any, stored map[string]any) (map[string]any, error) {
	if input == nil {
		input = map[string]any{}
	}
	if stored == nil {
		stored = map[string]any{}
	}
	out := map[string]any{}
	for k, v := range input {
		out[k] = v
	}
	for k, v := range stored {
		if _, ok := out[k]; !ok {
			out[k] = v
		}
	}
	// Webhook URLs are capability credentials like tokens: blank or masked
	// input keeps the stored URL (see integrationJSON/maskURL).
	if _, has := input["url"]; has {
		inURL, _ := input["url"].(string)
		stURL, _ := stored["url"].(string)
		v, err := mergeSecret(inURL, stURL)
		if err != nil {
			return nil, err
		}
		out["url"] = v
	}
	switch provider {
	case "telegram":
		inStr, _ := input["bot_token"].(string)
		stStr, _ := stored["bot_token"].(string)
		v, err := mergeSecret(inStr, stStr)
		if err != nil {
			return nil, err
		}
		out["bot_token"] = v
	case "smtp":
		inStr, _ := input["password"].(string)
		stStr, _ := stored["password"].(string)
		v, err := mergeSecret(inStr, stStr)
		if err != nil {
			return nil, err
		}
		out["password"] = v
	case "generic":
		inStr, _ := input["secret"].(string)
		stStr, _ := stored["secret"].(string)
		v, err := mergeSecret(inStr, stStr)
		if err != nil {
			return nil, err
		}
		out["secret"] = v
		// Headers: keep stored values when the client sends blank or a mask;
		// a mask with nothing stored behind it is rejected.
		inHeaders := toStringMap(input["headers"])
		stHeaders := toStringMap(stored["headers"])
		merged := map[string]string{}
		for k, val := range stHeaders {
			merged[k] = val
		}
		for k, val := range inHeaders {
			if val == "" {
				// leave stored value in place (already seeded)
				continue
			}
			if strings.Contains(val, "•") {
				if st, ok := stHeaders[k]; ok {
					if st == "" {
						return nil, fmt.Errorf("header mask with no stored value")
					}
					merged[k] = st
				} else {
					return nil, fmt.Errorf("header mask with no stored value")
				}
				continue
			}
			merged[k] = val
		}
		// Remove headers that were explicitly cleared? Keep stored for missing.
		out["headers"] = merged
		// If no headers at all, keep as map.
		if len(merged) == 0 {
			out["headers"] = map[string]string{}
		}
	}
	return out, nil
}

func validateIntegrationURL(provider string, creds map[string]any, override notifications.RoutingOverride) error {
	candidates := []string{}
	if override.URL != "" {
		candidates = append(candidates, override.URL)
	}
	if u, _ := creds["url"].(string); u != "" {
		candidates = append(candidates, u)
	}
	if provider == "slack" || provider == "discord" || provider == "teams" || provider == "sheets" || provider == "mattermost" || provider == "generic" {
		for _, u := range candidates {
			if err := webhooks.ValidateURL(u); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Server) apiIntegrationsList(w http.ResponseWriter, r *http.Request) {
	list, err := s.Notifications.Integrations()
	if err != nil {
		s.Logger.Error("list integrations", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	out := make([]map[string]any, 0, len(list))
	for _, in := range list {
		out = append(out, integrationJSON(in))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiIntegrationsCreate(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Name        string         `json:"name"`
		Provider    string         `json:"provider"`
		Enabled     bool           `json:"enabled"`
		Credentials map[string]any `json:"credentials"`
	}
	if !decodeJSON(r, &input) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	merged, err := mergeCredentials(input.Provider, input.Credentials, nil)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "Not saved: "+err.Error())
		return
	}
	if err := validateIntegrationURL(input.Provider, merged, notifications.RoutingOverride{}); err != nil {
		writeAPIError(w, http.StatusBadRequest, "Not saved: "+err.Error())
		return
	}
	in, err := s.Notifications.CreateIntegration(notifications.Integration{
		Name: input.Name, Provider: input.Provider, Credentials: merged, IsEnabled: input.Enabled,
	})
	if err != nil {
		s.Logger.Error("create integration", "error", err)
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.audit(r, audit.SettingsSaved, "integration", strconv.FormatInt(in.ID, 10), `{"op":"create"}`)
	writeJSON(w, http.StatusCreated, integrationJSON(in))
}

func (s *Server) apiIntegrationsUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	var input struct {
		Name        string         `json:"name"`
		Provider    string         `json:"provider"`
		Enabled     bool           `json:"enabled"`
		Credentials map[string]any `json:"credentials"`
	}
	if !decodeJSON(r, &input) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	stored, err := s.Notifications.GetIntegration(id)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	provider := input.Provider
	if provider == "" {
		provider = stored.Provider
	}
	merged, err := mergeCredentials(provider, input.Credentials, stored.Credentials)
	if err != nil {
		writeAPIError(w, http.StatusBadRequest, "Not saved: "+err.Error())
		return
	}
	if err := validateIntegrationURL(provider, merged, notifications.RoutingOverride{}); err != nil {
		writeAPIError(w, http.StatusBadRequest, "Not saved: "+err.Error())
		return
	}
	in, err := s.Notifications.UpdateIntegration(notifications.Integration{
		ID: id, Name: input.Name, Provider: provider, Credentials: merged, IsEnabled: input.Enabled,
	})
	if err != nil {
		s.Logger.Error("update integration", "error", err)
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.audit(r, audit.SettingsSaved, "integration", strconv.FormatInt(id, 10), `{"op":"update"}`)
	writeJSON(w, http.StatusOK, integrationJSON(in))
}

func (s *Server) apiIntegrationsDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.Notifications.DeleteIntegration(id); err != nil {
		s.Logger.Error("delete integration", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r, audit.SettingsSaved, "integration", strconv.FormatInt(id, 10), `{"op":"delete"}`)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) apiIntegrationsTest(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	var input struct {
		RoutingOverride notifications.RoutingOverride `json:"routingOverride"`
	}
	_ = decodeJSON(r, &input)
	err = s.Notifications.SendTestIntegration(r.Context(), id, input.RoutingOverride)
	msg := "Test notification sent."
	ok := true
	if err != nil {
		msg = "Failed to send: " + err.Error()
		ok = false
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": ok, "message": msg})
}

// --- alert rules (integrations version) ---

func ruleJSON(r notifications.Rule) map[string]any {
	var projectID any
	if r.ProjectID.Valid {
		projectID = r.ProjectID.Int64
	}
	links := make([]map[string]any, 0, len(r.Integrations))
	for _, l := range r.Integrations {
		override := l.Override
		if override.ExtraHeaders != nil {
			masked := map[string]string{}
			for k, v := range override.ExtraHeaders {
				if v != "" {
					masked[k] = maskToken(v)
				} else {
					masked[k] = v
				}
			}
			override.ExtraHeaders = masked
		}
		if override.URL != "" {
			override.URL = maskURL(override.URL)
		}
		links = append(links, map[string]any{
			"integrationId": l.IntegrationID, "provider": l.Provider,
			"integrationName": l.IntegrationName, "isEnabled": l.IsEnabled,
			"routingOverride": override,
		})
	}
	return map[string]any{
		"id": r.ID, "name": r.Name, "projectId": projectID,
		"environment": r.Environment, "notifyNewIssue": r.NotifyNewIssue,
		"notifyThreshold": r.NotifyThreshold, "notifyReopened": r.NotifyReopened, "notifyNewEvent": r.NotifyNewEvent,
		"cooldownSeconds": r.CooldownSeconds, "integrations": links,
	}
}

type ruleIntegrationInput struct {
	IntegrationID   int64                         `json:"integrationId"`
	RoutingOverride notifications.RoutingOverride `json:"routingOverride"`
}

type ruleInput struct {
	Name            string                 `json:"name"`
	ProjectID       *int64                 `json:"projectId"`
	Environment     string                 `json:"environment"`
	NotifyNewIssue  bool                   `json:"notifyNewIssue"`
	NotifyThreshold int64                  `json:"notifyThreshold"`
	NotifyReopened  bool                   `json:"notifyReopened"`
	NotifyNewEvent  bool                   `json:"notifyNewEvent"`
	CooldownSeconds int                    `json:"cooldownSeconds"`
	Integrations    []ruleIntegrationInput `json:"integrations"`
}

// mergeRoutingOverride keeps stored secret header values when the client
// sends blank or a masked placeholder, and rejects a mask with nothing
// stored behind it.
func mergeRoutingOverride(input, stored notifications.RoutingOverride) (notifications.RoutingOverride, error) {
	out := input
	if out.ExtraHeaders == nil {
		out.ExtraHeaders = map[string]string{}
	}
	// seed stored headers not present in input
	for k, v := range stored.ExtraHeaders {
		if _, ok := out.ExtraHeaders[k]; !ok {
			out.ExtraHeaders[k] = v
		}
	}
	for k, v := range input.ExtraHeaders {
		if v == "" {
			if st, ok := stored.ExtraHeaders[k]; ok {
				out.ExtraHeaders[k] = st
			} else {
				delete(out.ExtraHeaders, k)
			}
			continue
		}
		if strings.Contains(v, "•") {
			st, ok := stored.ExtraHeaders[k]
			if !ok || st == "" {
				return notifications.RoutingOverride{}, fmt.Errorf("header mask with no stored value")
			}
			out.ExtraHeaders[k] = st
		}
	}
	// other fields pass through; a masked URL keeps the stored one
	if input.URL == "" {
		out.URL = stored.URL
	} else if strings.Contains(input.URL, "•") {
		if stored.URL == "" {
			return notifications.RoutingOverride{}, fmt.Errorf("url mask with no stored value")
		}
		out.URL = stored.URL
	}
	if len(input.To) == 0 {
		out.To = stored.To
	}
	if input.ChatID == "" {
		out.ChatID = stored.ChatID
	}
	return out, nil
}

func (s *Server) apiRulesList(w http.ResponseWriter, r *http.Request) {
	rules, err := s.Notifications.Rules()
	if err != nil {
		s.Logger.Error("list rules", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	if pid := r.URL.Query().Get("project_id"); pid != "" {
		filtered := []notifications.Rule{}
		for _, rule := range rules {
			if rule.ProjectID.Valid && strconv.FormatInt(rule.ProjectID.Int64, 10) == pid {
				filtered = append(filtered, rule)
			} else if !rule.ProjectID.Valid && pid == "null" {
				filtered = append(filtered, rule)
			}
		}
		rules = filtered
	}
	out := make([]map[string]any, 0, len(rules))
	for _, rule := range rules {
		out = append(out, ruleJSON(rule))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) apiRulesCreate(w http.ResponseWriter, r *http.Request) {
	var input ruleInput
	if !decodeJSON(r, &input) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	for i := range input.Integrations {
		l := &input.Integrations[i]
		in, err := s.Notifications.GetIntegration(l.IntegrationID)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "integration not found")
			return
		}
		mergedOverride, err := mergeRoutingOverride(l.RoutingOverride, notifications.RoutingOverride{})
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "Not saved: "+err.Error())
			return
		}
		l.RoutingOverride = mergedOverride
		if err := validateIntegrationURL(in.Provider, in.Credentials, l.RoutingOverride); err != nil {
			writeAPIError(w, http.StatusBadRequest, "Not saved: "+err.Error())
			return
		}
	}
	rule, err := s.Notifications.CreateRule(input.toRule(0))
	if err != nil {
		s.Logger.Error("create rule", "error", err)
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.audit(r, audit.RuleChanged, "rule", strconv.FormatInt(rule.ID, 10), `{"op":"create"}`)
	writeJSON(w, http.StatusCreated, ruleJSON(rule))
}

func (s *Server) apiRulesUpdate(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	var input ruleInput
	if !decodeJSON(r, &input) {
		writeAPIError(w, http.StatusBadRequest, "invalid JSON")
		return
	}
	storedRule, _ := s.Notifications.GetRule(id)
	storedByIntegration := map[int64]notifications.RoutingOverride{}
	if storedRule.ID != 0 {
		for _, l := range storedRule.Integrations {
			storedByIntegration[l.IntegrationID] = l.Override
		}
	}
	for i := range input.Integrations {
		l := &input.Integrations[i]
		in, err := s.Notifications.GetIntegration(l.IntegrationID)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "integration not found")
			return
		}
		storedOverride := notifications.RoutingOverride{}
		if v, ok := storedByIntegration[l.IntegrationID]; ok {
			storedOverride = v
		}
		mergedOverride, err := mergeRoutingOverride(l.RoutingOverride, storedOverride)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "Not saved: "+err.Error())
			return
		}
		l.RoutingOverride = mergedOverride
		if err := validateIntegrationURL(in.Provider, in.Credentials, l.RoutingOverride); err != nil {
			writeAPIError(w, http.StatusBadRequest, "Not saved: "+err.Error())
			return
		}
	}
	rule, err := s.Notifications.UpdateRule(input.toRule(id))
	if err != nil {
		s.Logger.Error("update rule", "error", err)
		writeAPIError(w, http.StatusBadRequest, err.Error())
		return
	}
	s.audit(r, audit.RuleChanged, "rule", strconv.FormatInt(id, 10), `{"op":"update"}`)
	writeJSON(w, http.StatusOK, ruleJSON(rule))
}

func (s *Server) apiRulesDelete(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeAPIError(w, http.StatusNotFound, "not found")
		return
	}
	if err := s.Notifications.DeleteRule(id); err != nil {
		s.Logger.Error("delete rule", "error", err)
		writeAPIError(w, http.StatusInternalServerError, "internal error")
		return
	}
	s.audit(r, audit.RuleChanged, "rule", strconv.FormatInt(id, 10), `{"op":"delete"}`)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (i ruleInput) toRule(id int64) notifications.Rule {
	r := notifications.Rule{
		ID: id, Name: i.Name, Environment: i.Environment,
		NotifyNewIssue: i.NotifyNewIssue, NotifyThreshold: i.NotifyThreshold,
		NotifyReopened: i.NotifyReopened, NotifyNewEvent: i.NotifyNewEvent, CooldownSeconds: i.CooldownSeconds,
	}
	if i.ProjectID != nil {
		r.ProjectID = sql.NullInt64{Int64: *i.ProjectID, Valid: true}
	}
	for _, l := range i.Integrations {
		r.Integrations = append(r.Integrations, notifications.RuleIntegration{
			IntegrationID: l.IntegrationID, Override: l.RoutingOverride,
		})
	}
	return r
}
