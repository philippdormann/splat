package crons

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/notifications"
	"github.com/philippdormann/splat/internal/projects"
	"github.com/philippdormann/splat/internal/sentryprotocol"
	"github.com/philippdormann/splat/internal/strutil"
)

// checkinRetentionDays is the fallback age window when neither the
// instance default nor a per-project override is configured on the
// Storage page (retention_default_check_ins / check_ins_days).
const checkinRetentionDays = 90

// maxCheckinsPerMonitorEnv caps retained check-ins per monitor and
// environment: a chatty minutely job keeps its newest 720 runs even
// inside the age window, so history stays bounded per monitor.
const maxCheckinsPerMonitorEnv = 720

var ErrNotFound = errors.New("cron monitor not found")

// Monitor is one scheduled job in a project. The JSON tags are the API
// representation (embedded in MonitorView): without them encoding/json
// emits the Go field names (PascalCase), which the dashboard - expecting
// camelCase like every other endpoint - cannot read.
type Monitor struct {
	ID                int64     `json:"id"`
	ProjectID         int64     `json:"projectId"`
	Slug              string    `json:"slug"`
	Name              string    `json:"name"`
	ScheduleType      string    `json:"scheduleType"`
	ScheduleValue     string    `json:"scheduleValue"`
	Timezone          string    `json:"timezone"`
	CheckinMargin     int       `json:"checkinMargin"`     // grace period in minutes
	MaxRuntime        int       `json:"maxRuntime"`        // minutes; 0 disables the in_progress watchdog
	FailureTolerance  int       `json:"failureTolerance"`  // consecutive failures allowed before an issue opens
	RecoveryTolerance int       `json:"recoveryTolerance"` // consecutive successes required to resolve it
	MutedUntil        time.Time `json:"mutedUntil"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
}

// EnvState is the per-environment watchdog state of a monitor.
type EnvState struct {
	ID               int64
	MonitorID        int64
	Environment      string
	Status           string // ok | in_progress | error | missed | too_long
	ExpectedAt       time.Time
	PendingID        string
	PendingStartedAt time.Time
	Failures         int
	Successes        int
	IssueID          int64
	LastCheckinAt    time.Time
}

// EnvView is the API representation of one environment's state.
type EnvView struct {
	Environment   string    `json:"environment"`
	Status        string    `json:"status"`
	ExpectedAt    time.Time `json:"expectedAt"`
	NextRunAt     time.Time `json:"nextRunAt"`
	LastCheckinAt time.Time `json:"lastCheckinAt"`
	Failures      int       `json:"failures"`
	IssueID       int64     `json:"issueId"`
}

// MonitorView adds the next-run preview and environment states to a monitor.
type MonitorView struct {
	Monitor
	NextRunAt    time.Time `json:"nextRunAt"`
	Environments []EnvView `json:"environments"`
}

// CheckInRecord is one stored check-in (retained per the Storage
// check-in window, newest 720 per monitor/environment at most).
type CheckInRecord struct {
	ID          int64     `json:"id"`
	Environment string    `json:"environment"`
	CheckInID   string    `json:"checkInId"`
	Status      string    `json:"status"`
	DurationSec float64   `json:"durationSec"`
	ReceivedAt  time.Time `json:"receivedAt"`
	Release     string    `json:"release"`
}

// Input is the validated, user-editable part of a monitor.
type Input struct {
	Slug              string `json:"slug"`
	Name              string `json:"name"`
	ScheduleType      string `json:"scheduleType"`
	ScheduleValue     string `json:"scheduleValue"`
	Timezone          string `json:"timezone"`
	CheckinMargin     int    `json:"checkinMargin"`
	MaxRuntime        int    `json:"maxRuntime"`
	FailureTolerance  int    `json:"failureTolerance"`
	RecoveryTolerance int    `json:"recoveryTolerance"`
}

// Alerts groups the existing stores reused to turn a failed check-in into a
// normal Splat issue (and thus through every configured alert channel).
type Alerts struct {
	Issues        *issues.Store
	Notifications *notifications.Store
	Projects      *projects.Store
	Logger        *slog.Logger
	PublicURL     string
}

type Store struct {
	db     *database.DB
	alerts Alerts
}

func NewStore(db *database.DB, alerts Alerts) *Store { return &Store{db: db, alerts: alerts} }

// Run watches all monitors every interval and purges expired check-ins once
// per hour. It is meant to be started as a goroutine by the server.
func (s *Store) Run(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	ticks := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ticks++
			if err := s.Check(ctx); err != nil && s.alerts.Logger != nil {
				s.alerts.Logger.Error("cron watcher", "error", err)
			}
			if ticks%120 == 0 {
				if _, err := s.PurgeByRetention(ctx); err != nil && s.alerts.Logger != nil {
					s.alerts.Logger.Error("cron check-in purge", "error", err)
				}
			}
		}
	}
}

// Ingest records one check-in, updates its environment's watchdog state and
// opens or resolves the corresponding issue. Unknown slugs are auto-created
// from the SDK's monitor_config so a check-in is never silently dropped.
func (s *Store) Ingest(ctx context.Context, project *projects.Project, in *sentryprotocol.CheckIn) error {
	if in == nil || in.MonitorSlug == "" {
		return errors.New("check-in missing monitor_slug")
	}
	status := strings.ToLower(in.Status)
	switch status {
	case "ok", "in_progress", "error":
	default:
		return fmt.Errorf("invalid check-in status %q", in.Status)
	}

	m, err := s.ensureMonitor(project.ID, in)
	if err != nil {
		return err
	}
	schedule, err := ParseSchedule(m.ScheduleType, m.ScheduleValue, m.Timezone)
	if err != nil {
		return err
	}
	env := strutil.FirstNonEmpty(in.Environment, project.DefaultEnvironment, "production")
	state, err := s.ensureEnv(m.ID, env)
	if err != nil {
		return err
	}

	now := time.Now().UTC()
	checkinID := in.CheckInID
	if checkinID == "" {
		var err error
		if checkinID, err = strutil.NewID(); err != nil {
			return err
		}
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO monitor_checkins (monitor_id, environment, check_in_id, status, duration_ms, received_at, release)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, m.ID, env, checkinID, status, in.Duration*1000, stamp(now), in.Release)
	if err != nil {
		return err
	}

	switch status {
	case "in_progress":
		state.Status = status
		state.PendingID = checkinID
		state.PendingStartedAt = now
		state.Successes = 0
	case "error":
		state.Status = status
		state.Failures++
		state.Successes = 0
		state.ExpectedAt = schedule.Next(now)
		if state.Failures > m.FailureTolerance {
			s.reportIssue(ctx, *m, state, "failed", now)
		}
	case "ok":
		state.Status = status
		state.PendingID, state.PendingStartedAt = "", time.Time{}
		state.Failures = 0
		state.Successes++
		state.ExpectedAt = schedule.Next(now)
		if state.IssueID != 0 && state.Successes > m.RecoveryTolerance {
			s.resolveIssue(state.IssueID)
			state.IssueID = 0
		}
	}
	state.LastCheckinAt = now
	return s.saveEnv(ctx, state)
}

// Check evaluates every monitor once: in_progress jobs past max_runtime,
// and schedules past their expected time plus grace, are counted as failures
// and reported when the failure tolerance is exceeded.
func (s *Store) Check(ctx context.Context) error {
	now := time.Now().UTC()
	rows, err := s.db.QueryContext(ctx, `SELECT id, project_id, slug, name, schedule_type, schedule_value, timezone, checkin_margin, max_runtime, failure_tolerance, recovery_tolerance, muted_until, created_at, updated_at FROM monitors`)
	if err != nil {
		return err
	}
	var monitors []Monitor
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			rows.Close()
			return err
		}
		monitors = append(monitors, m)
	}
	rows.Close()

	for _, m := range monitors {
		if m.MutedUntil.After(now) {
			continue // maintenance window: record check-ins, but stay quiet
		}
		schedule, err := ParseSchedule(m.ScheduleType, m.ScheduleValue, m.Timezone)
		if err != nil {
			continue
		}
		states, err := s.envStates(m.ID)
		if err != nil {
			return err
		}
		for _, state := range states {
			grace := time.Duration(m.CheckinMargin) * time.Minute
			if state.Status == "in_progress" && m.MaxRuntime > 0 && !state.PendingStartedAt.IsZero() {
				deadline := state.PendingStartedAt.Add(time.Duration(m.MaxRuntime)*time.Minute + grace)
				if !now.After(deadline) {
					continue
				}
				state.Status = "too_long"
				state.PendingID, state.PendingStartedAt = "", time.Time{}
			} else {
				if state.ExpectedAt.IsZero() {
					state.ExpectedAt = schedule.Next(now)
					if err := s.saveEnv(ctx, &state); err != nil {
						return err
					}
					continue
				}
				if !now.After(state.ExpectedAt.Add(grace)) {
					continue
				}
				state.Status = "missed"
			}
			state.Failures++
			state.Successes = 0
			state.ExpectedAt = schedule.Next(now)
			if state.Failures > m.FailureTolerance {
				s.reportIssue(ctx, m, &state, state.Status, now)
			}
			if err := s.saveEnv(ctx, &state); err != nil {
				return err
			}
		}
	}
	return nil
}

// Purge deletes check-ins received before cutoff.
func (s *Store) Purge(ctx context.Context, cutoff time.Time) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM monitor_checkins WHERE received_at < ?`, stamp(cutoff))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// effectiveCheckinDays resolves a project's check-in age window: the
// per-project override wins, then the instance default, then the 90-day
// fallback. A stored -1 (or a default the operator set to forever)
// disables age-based deletion; the per-monitor cap still applies.
func (s *Store) effectiveCheckinDays(ctx context.Context, projectID int64) (int, bool) {
	var override sql.NullInt64
	_ = s.db.QueryRowContext(ctx, `SELECT check_ins_days FROM project_retention_overrides WHERE project_id = ?`, projectID).Scan(&override)
	if override.Valid {
		if override.Int64 < 0 {
			return 0, false
		}
		return int(override.Int64), true
	}
	var def sql.NullString
	if err := s.db.QueryRowContext(ctx, `SELECT value FROM instance_settings WHERE key = 'retention_default_check_ins'`).Scan(&def); err == nil && def.Valid {
		if n, err := strconv.Atoi(def.String); err == nil {
			if n < 0 {
				return 0, false
			}
			return n, true
		}
	}
	return checkinRetentionDays, true
}

// PurgeByRetention deletes check-ins past each project's configured age
// window, then trims every monitor/environment to its newest
// maxCheckinsPerMonitorEnv rows.
func (s *Store) PurgeByRetention(ctx context.Context) (int64, error) {
	var total int64
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT project_id FROM monitors`)
	if err != nil {
		return 0, err
	}
	var projectIDs []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err == nil {
			projectIDs = append(projectIDs, id)
		}
	}
	rows.Close()
	now := time.Now().UTC()
	for _, pid := range projectIDs {
		days, aged := s.effectiveCheckinDays(ctx, pid)
		if !aged {
			continue
		}
		res, err := s.db.ExecContext(ctx, `DELETE FROM monitor_checkins WHERE monitor_id IN (SELECT id FROM monitors WHERE project_id = ?) AND received_at < ?`,
			pid, stamp(now.AddDate(0, 0, -days)))
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
	}
	// Per-monitor cap, independent of the age window.
	groups, err := s.db.QueryContext(ctx, `SELECT monitor_id, environment FROM monitor_checkins GROUP BY monitor_id, environment HAVING COUNT(*) > ?`, maxCheckinsPerMonitorEnv)
	if err != nil {
		return total, err
	}
	type group struct {
		monitorID   int64
		environment string
	}
	var over []group
	for groups.Next() {
		var g group
		if err := groups.Scan(&g.monitorID, &g.environment); err == nil {
			over = append(over, g)
		}
	}
	groups.Close()
	for _, g := range over {
		res, err := s.db.ExecContext(ctx, `DELETE FROM monitor_checkins WHERE monitor_id = ? AND environment = ? AND id NOT IN (
			SELECT id FROM monitor_checkins WHERE monitor_id = ? AND environment = ? ORDER BY received_at DESC, id DESC LIMIT ?)`,
			g.monitorID, g.environment, g.monitorID, g.environment, maxCheckinsPerMonitorEnv)
		if err != nil {
			return total, err
		}
		n, _ := res.RowsAffected()
		total += n
	}
	return total, nil
}

// List returns all monitors of a project with their next-run preview.
func (s *Store) List(projectID int64) ([]MonitorView, error) {
	rows, err := s.db.Query(`SELECT id, project_id, slug, name, schedule_type, schedule_value, timezone, checkin_margin, max_runtime, failure_tolerance, recovery_tolerance, muted_until, created_at, updated_at FROM monitors WHERE project_id = ? ORDER BY slug`, projectID)
	if err != nil {
		return nil, err
	}
	var monitors []Monitor
	for rows.Next() {
		m, err := scanMonitor(rows)
		if err != nil {
			rows.Close()
			return nil, err
		}
		monitors = append(monitors, m)
	}
	rows.Close()

	out := make([]MonitorView, 0, len(monitors))
	for _, m := range monitors {
		view, err := s.View(&m)
		if err != nil {
			continue
		}
		out = append(out, view)
	}
	return out, nil
}

// View builds the API representation of one monitor, including the next-run
// preview in the monitor's timezone and its per-environment states.
func (s *Store) View(m *Monitor) (MonitorView, error) {
	schedule, err := ParseSchedule(m.ScheduleType, m.ScheduleValue, m.Timezone)
	if err != nil {
		return MonitorView{}, err
	}
	states, err := s.envStates(m.ID)
	if err != nil {
		return MonitorView{}, err
	}
	view := MonitorView{Monitor: *m, NextRunAt: schedule.Next(time.Now().UTC()), Environments: make([]EnvView, 0, len(states))}
	for _, state := range states {
		expected := state.ExpectedAt
		if expected.IsZero() {
			expected = view.NextRunAt
		}
		view.Environments = append(view.Environments, EnvView{
			Environment: state.Environment, Status: state.Status,
			ExpectedAt: expected, NextRunAt: expected,
			LastCheckinAt: state.LastCheckinAt, Failures: state.Failures, IssueID: state.IssueID,
		})
	}
	return view, nil
}

// Create adds a monitor to a project.
func (s *Store) Create(projectID int64, in Input) (*Monitor, error) {
	if err := validate(in); err != nil {
		return nil, err
	}
	now := stamp(time.Now().UTC())
	var err error
	var id int64
	if s.db.IsPostgres() {
		err = s.db.QueryRow(`INSERT INTO monitors (project_id, slug, name, schedule_type, schedule_value, timezone, checkin_margin, max_runtime, failure_tolerance, recovery_tolerance, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
			projectID, in.Slug, in.Name, in.ScheduleType, in.ScheduleValue, in.Timezone, in.CheckinMargin, in.MaxRuntime, in.FailureTolerance, in.RecoveryTolerance, now, now).Scan(&id)
	} else {
		var res sql.Result
		res, err = s.db.Exec(`INSERT INTO monitors (project_id, slug, name, schedule_type, schedule_value, timezone, checkin_margin, max_runtime, failure_tolerance, recovery_tolerance, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			projectID, in.Slug, in.Name, in.ScheduleType, in.ScheduleValue, in.Timezone, in.CheckinMargin, in.MaxRuntime, in.FailureTolerance, in.RecoveryTolerance, now, now)
		if err == nil {
			id, err = res.LastInsertId()
		}
	}
	if err != nil {
		return nil, err
	}
	return s.Get(projectID, id)
}

// Update replaces a monitor's editable configuration.
func (s *Store) Update(projectID, id int64, in Input) (*Monitor, error) {
	if err := validate(in); err != nil {
		return nil, err
	}
	res, err := s.db.Exec(`UPDATE monitors SET slug = ?, name = ?, schedule_type = ?, schedule_value = ?, timezone = ?, checkin_margin = ?, max_runtime = ?, failure_tolerance = ?, recovery_tolerance = ?, updated_at = ? WHERE project_id = ? AND id = ?`,
		in.Slug, in.Name, in.ScheduleType, in.ScheduleValue, in.Timezone, in.CheckinMargin, in.MaxRuntime, in.FailureTolerance, in.RecoveryTolerance, stamp(time.Now().UTC()), projectID, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.Get(projectID, id)
}

// SetMute silences a monitor until "until"; a zero time unmutes it.
func (s *Store) SetMute(projectID, id int64, until time.Time) error {
	muted := ""
	if until.After(time.Now().UTC()) {
		muted = stamp(until)
	}
	res, err := s.db.Exec(`UPDATE monitors SET muted_until = ?, updated_at = ? WHERE project_id = ? AND id = ?`, muted, stamp(time.Now().UTC()), projectID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Delete removes a monitor and all of its environments and check-ins.
func (s *Store) Delete(projectID, id int64) error {
	res, err := s.db.Exec(`DELETE FROM monitors WHERE project_id = ? AND id = ?`, projectID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Get returns one monitor of a project.
func (s *Store) Get(projectID, id int64) (*Monitor, error) {
	row := s.db.QueryRow(`SELECT id, project_id, slug, name, schedule_type, schedule_value, timezone, checkin_margin, max_runtime, failure_tolerance, recovery_tolerance, muted_until, created_at, updated_at FROM monitors WHERE project_id = ? AND id = ?`, projectID, id)
	m, err := scanMonitor(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &m, err
}

// Checkins returns the newest check-ins of a monitor.
func (s *Store) Checkins(projectID, id int64, limit int) ([]CheckInRecord, error) {
	if _, err := s.Get(projectID, id); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT id, environment, check_in_id, status, duration_ms, received_at, release
		FROM monitor_checkins WHERE monitor_id = ? ORDER BY received_at DESC, id DESC LIMIT ?`, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []CheckInRecord{}
	for rows.Next() {
		var c CheckInRecord
		var received string
		if err := rows.Scan(&c.ID, &c.Environment, &c.CheckInID, &c.Status, &c.DurationSec, &received, &c.Release); err != nil {
			return nil, err
		}
		c.ReceivedAt, _ = time.Parse(time.RFC3339Nano, received)
		out = append(out, c)
	}
	return out, rows.Err()
}

// --- internals ---

func validate(in Input) error {
	if strings.TrimSpace(in.Slug) == "" {
		return errors.New("slug is required")
	}
	if _, err := ParseSchedule(in.ScheduleType, in.ScheduleValue, in.Timezone); err != nil {
		return err
	}
	if in.CheckinMargin < 0 || in.MaxRuntime < 0 || in.FailureTolerance < 0 || in.RecoveryTolerance < 0 {
		return errors.New("tolerances, grace period and max runtime must not be negative")
	}
	return nil
}

func (s *Store) ensureMonitor(projectID int64, in *sentryprotocol.CheckIn) (*Monitor, error) {
	m, err := s.getBySlug(projectID, in.MonitorSlug)
	if err == nil {
		return m, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	input := Input{Slug: in.MonitorSlug, Name: in.MonitorSlug, ScheduleType: "interval", ScheduleValue: "1h", Timezone: "UTC"}
	if cfg := in.MonitorConfig; cfg != nil {
		if cfg.Schedule.Type != "" {
			input.ScheduleType = strings.ToLower(cfg.Schedule.Type)
			input.ScheduleValue = cfg.Schedule.Value
		}
		if cfg.Timezone != "" {
			input.Timezone = cfg.Timezone
		}
		if cfg.CheckinMargin != nil {
			input.CheckinMargin = *cfg.CheckinMargin
		}
		if cfg.MaxRuntime != nil {
			input.MaxRuntime = *cfg.MaxRuntime
		}
	}
	// A bad SDK config must not turn into a 500 (the SDK fires and forgets),
	// so fall back to the safe hourly default rather than rejecting the item.
	if err := validate(input); err != nil {
		input = Input{Slug: in.MonitorSlug, Name: in.MonitorSlug, ScheduleType: "interval", ScheduleValue: "1h", Timezone: "UTC"}
	}
	return s.Create(projectID, input)
}

func (s *Store) getBySlug(projectID int64, slug string) (*Monitor, error) {
	row := s.db.QueryRow(`SELECT id, project_id, slug, name, schedule_type, schedule_value, timezone, checkin_margin, max_runtime, failure_tolerance, recovery_tolerance, muted_until, created_at, updated_at FROM monitors WHERE project_id = ? AND slug = ?`, projectID, slug)
	m, err := scanMonitor(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &m, err
}

func (s *Store) ensureEnv(monitorID int64, env string) (*EnvState, error) {
	state, err := s.getEnv(monitorID, env)
	if err == nil {
		return state, nil
	}
	if !errors.Is(err, ErrNotFound) {
		return nil, err
	}
	if _, err := s.db.Exec(`INSERT INTO monitor_environments (monitor_id, environment, status) VALUES (?, ?, 'ok')`, monitorID, env); err != nil {
		return nil, err
	}
	return s.getEnv(monitorID, env)
}

func (s *Store) getEnv(monitorID int64, env string) (*EnvState, error) {
	row := s.db.QueryRow(`SELECT id, monitor_id, environment, status, expected_at, pending_id, pending_started_at, failures, successes, issue_id, last_checkin_at FROM monitor_environments WHERE monitor_id = ? AND environment = ?`, monitorID, env)
	state, err := scanEnv(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	return state, err
}

func (s *Store) envStates(monitorID int64) ([]EnvState, error) {
	rows, err := s.db.Query(`SELECT id, monitor_id, environment, status, expected_at, pending_id, pending_started_at, failures, successes, issue_id, last_checkin_at FROM monitor_environments WHERE monitor_id = ?`, monitorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []EnvState{}
	for rows.Next() {
		state, err := scanEnv(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, *state)
	}
	return out, rows.Err()
}

func (s *Store) saveEnv(ctx context.Context, state *EnvState) error {
	_, err := s.db.ExecContext(ctx, `UPDATE monitor_environments SET status = ?, expected_at = ?, pending_id = ?, pending_started_at = ?, failures = ?, successes = ?, issue_id = ?, last_checkin_at = ? WHERE id = ?`,
		state.Status, stamp(state.ExpectedAt), state.PendingID, stamp(state.PendingStartedAt), state.Failures, state.Successes, state.IssueID, stamp(state.LastCheckinAt), state.ID)
	return err
}

// reportIssue opens (or bumps) a regular Splat issue for the monitor and hands
// it to the existing notification rules; a resolved issue is reopened by Upsert.
func (s *Store) reportIssue(ctx context.Context, m Monitor, state *EnvState, reason string, at time.Time) {
	if s.alerts.Issues == nil {
		return
	}
	title := fmt.Sprintf("Cron monitor %s: %s in %s", strutil.FirstNonEmpty(m.Name, m.Slug), strings.ReplaceAll(reason, "_", " "), state.Environment)
	message := fmt.Sprintf("Scheduled job %q (%s, %s) %s.", m.Slug, m.ScheduleValue, m.Timezone, strings.ReplaceAll(reason, "_", " "))
	fp := "crons|" + strconv.FormatInt(m.ID, 10) + "|" + state.Environment
	result, err := s.alerts.Issues.Upsert(ctx, m.ProjectID, fp, title, "CronMonitor", message, m.Slug, "error", state.Environment, "", at)
	if err != nil {
		if s.alerts.Logger != nil {
			s.alerts.Logger.Error("cron issue upsert failed", "error", err, "monitor", m.Slug)
		}
		return
	}
	state.IssueID = result.Issue.ID
	if s.alerts.Notifications == nil {
		return
	}
	projectName := m.Slug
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
		Environment: state.Environment, ExceptionType: "CronMonitor", Message: message,
		Level:      result.Issue.Level,
		EventCount: result.Issue.EventCount, IsNew: result.IsNew, Reopened: result.Reopened,
		Status: string(result.Issue.Status), Timestamp: at, IssueURL: issueURL,
	})
}

func (s *Store) resolveIssue(id int64) {
	if s.alerts.Issues == nil || id == 0 {
		return
	}
	if err := s.alerts.Issues.SetStatusBy(id, issues.StatusResolved, "system"); err != nil && s.alerts.Logger != nil {
		s.alerts.Logger.Error("cron issue resolve failed", "error", err, "issue", id)
	}
}

// --- scan helpers ---

type scanner interface{ Scan(...any) error }

func scanMonitor(row scanner) (Monitor, error) {
	var m Monitor
	var muted, created, updated string
	err := row.Scan(&m.ID, &m.ProjectID, &m.Slug, &m.Name, &m.ScheduleType, &m.ScheduleValue, &m.Timezone,
		&m.CheckinMargin, &m.MaxRuntime, &m.FailureTolerance, &m.RecoveryTolerance, &muted, &created, &updated)
	if err != nil {
		return m, err
	}
	if muted != "" {
		m.MutedUntil, _ = time.Parse(time.RFC3339Nano, muted)
	}
	m.CreatedAt, _ = time.Parse(time.RFC3339Nano, created)
	m.UpdatedAt, _ = time.Parse(time.RFC3339Nano, updated)
	return m, nil
}

func scanEnv(row scanner) (*EnvState, error) {
	var state EnvState
	var expected, pendingID, pendingStart, last string
	err := row.Scan(&state.ID, &state.MonitorID, &state.Environment, &state.Status, &expected, &pendingID, &pendingStart,
		&state.Failures, &state.Successes, &state.IssueID, &last)
	if err != nil {
		return nil, err
	}
	state.ExpectedAt, _ = time.Parse(time.RFC3339Nano, expected)
	state.PendingID = pendingID
	state.PendingStartedAt, _ = time.Parse(time.RFC3339Nano, pendingStart)
	state.LastCheckinAt, _ = time.Parse(time.RFC3339Nano, last)
	return &state, nil
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}
