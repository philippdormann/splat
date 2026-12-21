package tracmetrics

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/logs"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

// Alerts groups the existing stores reused to turn a breaching monitor
// into a normal Splat issue (and thus through every configured alert
// channel, including mute/ignore suppression and per-issue cooldowns).
type Alerts struct {
	Issues        *issues.Store
	Notifications *notifications.Store
	Projects      *projects.Store
	Logger        *slog.Logger
	PublicURL     string
}

const (
	MonitorStatusOK       = "ok"
	MonitorStatusAlerting = "alerting"

	ComparisonAbove = "above"
	ComparisonBelow = "below"
)

// Monitor is one threshold rule over a metric aggregate. The JSON tags
// are the API representation.
type Monitor struct {
	ID              int64      `json:"id"`
	ProjectID       int64      `json:"projectId"`
	Name            string     `json:"name"`
	MetricName      string     `json:"metricName"`
	MetricType      string     `json:"metricType"`
	Unit            string     `json:"unit"`
	AnyUnit         bool       `json:"anyUnit"`
	Aggregate       string     `json:"aggregate"`
	Query           string     `json:"query"`
	Environment     string     `json:"environment"`
	GroupBy         string     `json:"groupBy"`
	WindowMinutes   int        `json:"windowMinutes"`
	Comparison      string     `json:"comparison"`
	Threshold       float64    `json:"threshold"`
	Status          string     `json:"status"`
	LastValue       *float64   `json:"lastValue"`
	LastEvaluatedAt *time.Time `json:"lastEvaluatedAt"`
	IssueID         int64      `json:"issueId"`
	CreatedAt       time.Time  `json:"createdAt"`
	UpdatedAt       time.Time  `json:"updatedAt"`
}

// MonitorInput is the validated, user-editable part of a monitor.
type MonitorInput struct {
	Name          string  `json:"name"`
	MetricName    string  `json:"metricName"`
	MetricType    string  `json:"metricType"`
	Unit          string  `json:"unit"`
	AnyUnit       bool    `json:"anyUnit"`
	Aggregate     string  `json:"aggregate"`
	Query         string  `json:"query"`
	Environment   string  `json:"environment"`
	GroupBy       string  `json:"groupBy"`
	WindowMinutes int     `json:"windowMinutes"`
	Comparison    string  `json:"comparison"`
	Threshold     float64 `json:"threshold"`
}

func validateMonitorInput(in *MonitorInput) error {
	in.Name = strings.TrimSpace(in.Name)
	in.MetricName = sentryprotocol.NormalizeMetricName(strings.TrimSpace(in.MetricName))
	in.MetricType = strings.ToLower(strings.TrimSpace(in.MetricType))
	in.Aggregate = strings.ToLower(strings.TrimSpace(in.Aggregate))
	in.Comparison = strings.ToLower(strings.TrimSpace(in.Comparison))
	in.Query = strings.TrimSpace(in.Query)
	in.Environment = strings.TrimSpace(in.Environment)
	in.GroupBy = strings.TrimSpace(in.GroupBy)
	if in.Name == "" {
		return errors.New("name is required")
	}
	if in.MetricName == "" {
		return errors.New("metricName is required")
	}
	if !sentryprotocol.ValidMetricType(in.MetricType) {
		return fmt.Errorf("unknown metricType %q", in.MetricType)
	}
	canonical, err := NormalizeAggregates(in.MetricType, []string{in.Aggregate})
	if err != nil {
		return err
	}
	if len(canonical) > 0 {
		in.Aggregate = canonical[0]
	}
	if in.WindowMinutes < 5 || in.WindowMinutes > 24*60 {
		return errors.New("windowMinutes must be between 5 and 1440")
	}
	if in.Comparison != ComparisonAbove && in.Comparison != ComparisonBelow {
		return errors.New("comparison must be above or below")
	}
	if math.IsNaN(in.Threshold) || math.IsInf(in.Threshold, 0) {
		return errors.New("threshold must be a finite number")
	}
	if in.GroupBy != "" {
		for _, clause := range strings.Fields(in.GroupBy) {
			if strings.TrimSpace(clause) == "" {
				return errors.New("groupBy must be a single attribute key")
			}
		}
		if strings.ContainsAny(in.GroupBy, " \t\n") {
			return errors.New("groupBy must be a single attribute key")
		}
	}
	if in.Query != "" {
		// Validated against the same parser the read path uses.
		if _, _, err := logs.AttrConditions(in.Query, false); err != nil {
			return err
		}
	}
	return nil
}

const monitorColumns = `id, project_id, name, metric_name, metric_type, metric_unit, aggregate, query,
	environment, group_by, window_minutes, comparison, threshold, status, last_value, last_evaluated_at,
	issue_id, created_at, updated_at`

func scanMonitor(row interface{ Scan(...any) error }) (*Monitor, error) {
	var m Monitor
	var unit sql.NullString
	var lastValue sql.NullFloat64
	var lastEval, created, updated string
	if err := row.Scan(&m.ID, &m.ProjectID, &m.Name, &m.MetricName, &m.MetricType, &unit, &m.Aggregate, &m.Query,
		&m.Environment, &m.GroupBy, &m.WindowMinutes, &m.Comparison, &m.Threshold, &m.Status, &lastValue, &lastEval,
		&m.IssueID, &created, &updated); err != nil {
		return nil, err
	}
	if unit.Valid {
		m.Unit = unit.String
	} else {
		m.AnyUnit = true
	}
	if lastValue.Valid {
		v := lastValue.Float64
		m.LastValue = &v
	}
	if lastEval != "" {
		t := parseStoredTime(lastEval)
		m.LastEvaluatedAt = &t
	}
	m.CreatedAt = parseStoredTime(created)
	m.UpdatedAt = parseStoredTime(updated)
	return &m, nil
}

func monitorUnitArg(in MonitorInput) any {
	if in.AnyUnit {
		return nil
	}
	return in.Unit
}

func (s *Store) CreateMonitor(ctx context.Context, projectID int64, in MonitorInput) (*Monitor, error) {
	if err := validateMonitorInput(&in); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	var id int64
	var err error
	args := []any{projectID, in.Name, in.MetricName, in.MetricType, monitorUnitArg(in), in.Aggregate, in.Query, in.Environment, in.GroupBy, in.WindowMinutes, in.Comparison, in.Threshold, now, now}
	if s.db.IsPostgres() {
		err = s.db.QueryRowContext(ctx, `INSERT INTO metric_monitors
			(project_id, name, metric_name, metric_type, metric_unit, aggregate, query, environment, group_by, window_minutes, comparison, threshold, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`, args...).Scan(&id)
	} else {
		var res sql.Result
		res, err = s.db.ExecContext(ctx, `INSERT INTO metric_monitors
			(project_id, name, metric_name, metric_type, metric_unit, aggregate, query, environment, group_by, window_minutes, comparison, threshold, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`, args...)
		if err == nil {
			id, err = res.LastInsertId()
		}
	}
	if err != nil {
		return nil, err
	}
	return s.GetMonitor(projectID, id)
}

func (s *Store) GetMonitor(projectID, id int64) (*Monitor, error) {
	m, err := scanMonitor(s.db.QueryRow(`SELECT `+monitorColumns+` FROM metric_monitors WHERE project_id = ? AND id = ?`, projectID, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return m, err
}

func (s *Store) ListMonitors(projectID int64) ([]Monitor, error) {
	rows, err := s.db.Query(`SELECT `+monitorColumns+` FROM metric_monitors WHERE project_id = ? ORDER BY name, id`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Monitor{}
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *m)
	}
	return out, rows.Err()
}

func sameRule(a *Monitor, in MonitorInput) bool {
	unitSame := (a.AnyUnit && in.AnyUnit) || (!a.AnyUnit && !in.AnyUnit && a.Unit == in.Unit)
	return a.MetricName == in.MetricName && a.MetricType == in.MetricType && unitSame &&
		a.Aggregate == in.Aggregate && a.Query == in.Query && a.Environment == in.Environment &&
		a.GroupBy == in.GroupBy && a.WindowMinutes == in.WindowMinutes &&
		a.Comparison == in.Comparison && a.Threshold == in.Threshold
}

// UpdateMonitor replaces a monitor's editable configuration. Changing
// what it reads or its rule starts it over (status/last value reset)
// and resolves its open issue; a name-only edit keeps its state.
func (s *Store) UpdateMonitor(ctx context.Context, projectID, id int64, in MonitorInput) (*Monitor, error) {
	if err := validateMonitorInput(&in); err != nil {
		return nil, err
	}
	existing, err := s.GetMonitor(projectID, id)
	if err != nil {
		return nil, err
	}
	reset := !sameRule(existing, in)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	status := existing.Status
	var lastValue any
	if reset {
		status = MonitorStatusOK
	} else if existing.LastValue != nil {
		lastValue = *existing.LastValue
	}
	issueID := existing.IssueID
	lastEval := ""
	if existing.LastEvaluatedAt != nil {
		lastEval = existing.LastEvaluatedAt.UTC().Format(time.RFC3339Nano)
	}
	if reset {
		issueID = 0
		lastEval = ""
	}
	res, err := s.db.ExecContext(ctx, `UPDATE metric_monitors SET name = ?, metric_name = ?, metric_type = ?, metric_unit = ?,
		aggregate = ?, query = ?, environment = ?, group_by = ?, window_minutes = ?, comparison = ?, threshold = ?,
		status = ?, last_value = ?, last_evaluated_at = ?, issue_id = ?, updated_at = ?
		WHERE project_id = ? AND id = ?`,
		in.Name, in.MetricName, in.MetricType, monitorUnitArg(in), in.Aggregate, in.Query, in.Environment, in.GroupBy,
		in.WindowMinutes, in.Comparison, in.Threshold, status, lastValue, lastEval, issueID, now, projectID, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	if reset && existing.IssueID != 0 {
		s.resolveMonitorIssue(existing.IssueID)
	}
	return s.GetMonitor(projectID, id)
}

// DeleteMonitor removes a monitor, resolving its open issue first.
func (s *Store) DeleteMonitor(ctx context.Context, projectID, id int64) error {
	existing, err := s.GetMonitor(projectID, id)
	if err != nil {
		return err
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM metric_monitors WHERE project_id = ? AND id = ?`, projectID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if existing.IssueID != 0 {
		s.resolveMonitorIssue(existing.IssueID)
	}
	return nil
}

func (s *Store) resolveMonitorIssue(issueID int64) {
	if s.alerts.Issues == nil || issueID == 0 {
		return
	}
	if err := s.alerts.Issues.SetStatusBy(issueID, issues.StatusResolved, "system"); err != nil && s.alerts.Logger != nil {
		s.alerts.Logger.Error("metric monitor issue resolve failed", "error", err, "issue", issueID)
	}
}

// evaluationInterval is how often a monitor is read: every minute for
// windows under 30 minutes, every 5 minutes up to 2 hours, then every
// 15 minutes (Sentry's resolution for its window).
func evaluationInterval(windowMinutes int) time.Duration {
	switch {
	case windowMinutes < 30:
		return time.Minute
	case windowMinutes < 120:
		return 5 * time.Minute
	default:
		return 15 * time.Minute
	}
}

// Run evaluates due monitors every interval until ctx is done.
func (s *Store) Run(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := s.EvaluateDue(ctx, time.Now().UTC()); err != nil && s.alerts.Logger != nil {
				s.alerts.Logger.Error("metric monitor evaluation", "error", err)
			}
		}
	}
}

// EvaluateDue evaluates one bounded batch of due monitors.
func (s *Store) EvaluateDue(ctx context.Context, now time.Time) (int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+monitorColumns+` FROM metric_monitors ORDER BY last_evaluated_at ASC, id ASC LIMIT 200`)
	if err != nil {
		return 0, err
	}
	var monitors []Monitor
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		monitors = append(monitors, *m)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	evaluated := 0
	for i := range monitors {
		m := &monitors[i]
		if m.LastEvaluatedAt != nil && now.Sub(*m.LastEvaluatedAt) < evaluationInterval(m.WindowMinutes) {
			continue
		}
		if err := s.EvaluateOne(ctx, m, now); err != nil {
			return evaluated, err
		}
		evaluated++
	}
	return evaluated, nil
}

type monitorValue struct {
	group *string
	value float64
}

// EvaluateOne reads a monitor's window once and opens/resolves/reopens
// its issue on transitions. A window with no value (no samples for an
// avg/percentile/last rule) leaves the monitor as it was. While
// breaching, repeated evaluations neither create issues nor bump
// counts; a manual resolve of the issue while still breaching is
// reopened on the next read. Exported for tests and direct callers.
func (s *Store) EvaluateOne(ctx context.Context, m *Monitor, now time.Time) error {
	window := time.Duration(m.WindowMinutes) * time.Minute
	q := Query{
		Identity:   Identity{Name: m.MetricName, Type: m.MetricType, Unit: m.Unit, AnyUnit: m.AnyUnit},
		Since:      now.Add(-window),
		Until:      now,
		Attributes: m.Query,
		GroupBy:    m.GroupBy,
	}
	if m.Environment != "" {
		q.Environments = []string{m.Environment}
	}
	partials, _, err := s.computePartials(m.ProjectID, q, []string{m.Aggregate}, window)
	if err != nil {
		return err
	}
	entries := []monitorValue{}
	for key, p := range partials {
		if key.idx != 0 {
			continue
		}
		v := p.value(m.Aggregate, m.MetricType, window.Seconds())
		if v == nil {
			continue
		}
		entries = append(entries, monitorValue{group: groupPtr(key), value: *v})
	}
	sort.Slice(entries, func(i, j int) bool {
		gi, gj := "", ""
		if entries[i].group != nil {
			gi = *entries[i].group
		}
		if entries[j].group != nil {
			gj = *entries[j].group
		}
		return gi < gj
	})

	breaching := false
	var breach *monitorValue
	for i := range entries {
		e := &entries[i]
		if (m.Comparison == ComparisonAbove && e.value > m.Threshold) ||
			(m.Comparison == ComparisonBelow && e.value < m.Threshold) {
			breaching = true
			if breach == nil {
				breach = e
			}
		}
	}

	nowStr := now.UTC().Format(time.RFC3339Nano)
	var lastValue any
	status := m.Status
	issueID := m.IssueID
	if len(entries) > 0 {
		display := entries[0].value
		if breach != nil {
			display = breach.value
		}
		lastValue = display
		m.LastValue = &display
	}

	switch {
	case breaching:
		if status != MonitorStatusAlerting {
			if id, err := s.openMonitorIssue(ctx, m, breach, now); err == nil {
				issueID = id
			} else {
				s.logMonitorError("metric monitor issue open failed", err, m)
			}
			status = MonitorStatusAlerting
		} else if issueID != 0 && s.alerts.Issues != nil {
			// A manual resolve while still breaching does not stick.
			if iss, err := s.alerts.Issues.Get(issueID); err == nil && iss.Status == issues.StatusResolved {
				if id, err := s.openMonitorIssue(ctx, m, breach, now); err == nil {
					issueID = id
				} else {
					s.logMonitorError("metric monitor issue reopen failed", err, m)
				}
			}
		}
	case len(entries) > 0 && status == MonitorStatusAlerting:
		if issueID != 0 {
			s.resolveMonitorIssue(issueID)
		}
		status = MonitorStatusOK
		issueID = 0
	}
	if m.Status == "" {
		status = MonitorStatusOK
	}
	m.Status = status
	m.IssueID = issueID
	evalAt := now
	m.LastEvaluatedAt = &evalAt
	_, err = s.db.ExecContext(ctx, `UPDATE metric_monitors SET status = ?, last_value = ?, last_evaluated_at = ?, issue_id = ?, updated_at = ? WHERE id = ?`,
		status, lastValue, nowStr, issueID, nowStr, m.ID)
	return err
}

func (s *Store) logMonitorError(msg string, err error, m *Monitor) {
	if s.alerts.Logger != nil {
		s.alerts.Logger.Error(msg, "error", err, "monitor", m.Name)
	}
}

// openMonitorIssue upserts the monitor's one issue and hands it to the
// normal notification rules.
func (s *Store) openMonitorIssue(ctx context.Context, m *Monitor, breach *monitorValue, now time.Time) (int64, error) {
	if s.alerts.Issues == nil {
		return m.IssueID, nil
	}
	value := m.Threshold
	var groupText string
	if breach != nil {
		value = breach.value
		if breach.group != nil && m.GroupBy != "" {
			groupText = fmt.Sprintf(" (%s=%s)", m.GroupBy, *breach.group)
		}
	}
	message := fmt.Sprintf("%s of %s was %s, %s %s over the last %s%s",
		m.Aggregate, m.MetricName, formatMetricValue(value), m.Comparison, formatMetricValue(m.Threshold),
		windowLabel(m.WindowMinutes), groupText)
	if m.Environment != "" {
		message += fmt.Sprintf(" in %s", m.Environment)
	}
	if m.Query != "" {
		message += fmt.Sprintf(" with %s", m.Query)
	}
	title := sentryprotocol.Clamp(fmt.Sprintf("Metric monitor: %s", m.Name), sentryprotocol.MaxName)
	env := m.Environment
	if env == "" && s.alerts.Projects != nil {
		if p, err := s.alerts.Projects.Get(m.ProjectID); err == nil {
			env = p.DefaultEnvironment
		}
	}
	fp := fmt.Sprintf("metricmonitor|%d", m.ID)
	result, err := s.alerts.Issues.Upsert(ctx, m.ProjectID, fp, title, "MetricMonitor", message, m.MetricName, "error", env, "", now)
	if err != nil {
		return m.IssueID, err
	}
	s.notifyMonitor(ctx, m, env, result, message)
	return result.Issue.ID, nil
}

func (s *Store) notifyMonitor(ctx context.Context, m *Monitor, env string, result *issues.UpsertResult, message string) {
	if s.alerts.Notifications == nil || result == nil {
		return
	}
	projectName := strconv.FormatInt(m.ProjectID, 10)
	if s.alerts.Projects != nil {
		if p, err := s.alerts.Projects.Get(m.ProjectID); err == nil {
			projectName = p.Name
		}
	}
	issueURL := ""
	if s.alerts.PublicURL != "" {
		issueURL = fmt.Sprintf("%s/issues/%d", strings.TrimSuffix(s.alerts.PublicURL, "/"), result.Issue.ID)
	}
	s.alerts.Notifications.Evaluate(ctx, notifications.AlertEvent{
		IssueID: result.Issue.ID, ProjectID: m.ProjectID, ProjectName: projectName,
		Environment: env, ExceptionType: "MetricMonitor", Message: message,
		Level: result.Issue.Level, EventCount: result.Issue.EventCount,
		IsNew: result.IsNew, Reopened: result.Reopened,
		Status: string(result.Issue.Status), Timestamp: result.Issue.LastSeen, IssueURL: issueURL,
	})
}

func formatMetricValue(v float64) string {
	return strconv.FormatFloat(v, 'g', -1, 64)
}

func windowLabel(minutes int) string {
	if minutes >= 60 && minutes%60 == 0 {
		h := minutes / 60
		if h == 1 {
			return "1 hour"
		}
		return fmt.Sprintf("%d hours", h)
	}
	if minutes == 1 {
		return "1 minute"
	}
	return fmt.Sprintf("%d minutes", minutes)
}
