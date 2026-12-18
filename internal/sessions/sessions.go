// Package sessions ingests Sentry session envelopes and aggregates
// release health from them: crash-free sessions/users, session-health
// timeseries, and the per-release rollup behind the releases view.
//
// Two shapes arrive on the same envelope endpoint: individual session
// updates (type "session", upserted by sid) and aggregate buckets
// (type "sessions", summed per day/release/environment). Crash-free
// session counts use both; per-user rates use individual sessions only,
// since aggregate buckets cannot be deduplicated across days without
// per-user rows.
package sessions

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/strutil"
)

// SessionUpdate is one "session" envelope item.
// Reference: https://develop.sentry.dev/sdk/sessions/
type SessionUpdate struct {
	SID         string         `json:"sid"`
	DistinctID  any            `json:"did"`
	Started     string         `json:"started"`
	Timestamp   string         `json:"timestamp"`
	Duration    float64        `json:"duration"`
	Status      string         `json:"status"`
	Errors      int            `json:"errors"`
	Attrs       map[string]any `json:"attrs"`
	Release     string         `json:"release"`
	Environment string         `json:"environment"`
}

// AggregateBucket is one entry of a "sessions" envelope item.
type AggregateBucket struct {
	Started  string `json:"started"`
	Exited   int    `json:"exited"`
	Errored  int    `json:"errored"`
	Crashed  int    `json:"crashed"`
	Abnormal int    `json:"abnormal"`
	// Unhandled is protocol 1.6.0: uncaught errors the process survived.
	// Like Relay, we fold it into errored rather than crashed.
	Unhandled   int    `json:"unhandled"`
	Release     string `json:"release"`
	Environment string `json:"environment"`
}

type aggregatesPayload struct {
	Aggregates []AggregateBucket `json:"aggregates"`
	Attrs      map[string]any    `json:"attrs"`
}

func strAttr(attrs map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := attrs[k]; ok {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

func distinctID(v any) string {
	switch t := v.(type) {
	case string:
		return t
	case float64:
		// JSON numbers decode as float64; render integrally when whole.
		if t == float64(int64(t)) {
			return fmt.Sprintf("%d", int64(t))
		}
		return fmt.Sprintf("%v", t)
	case nil:
		return ""
	default:
		return fmt.Sprintf("%v", t)
	}
}

var knownStatuses = map[string]bool{
	"ok": true, "exited": true, "errored": true, "crashed": true, "abnormal": true,
}

// A session with errors, or in any state other than ok/exited, is errored.
// Crashed and abnormal sessions are included in that tally, but counted only
// once: they are also the fatal ones below.
const erroredExpr = `(errors > 0 OR status NOT IN ('ok','exited'))`

const fatalExpr = `status IN ('crashed','abnormal')`

func normalizeStatus(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		// A session init has no status yet and is healthy until told otherwise.
		return "ok"
	}
	if s == "unhandled" {
		// Protocol 1.6.0: the JS SDKs send this instead of crashed since v11
		// for an unhandled error the process survived. Relay counts it as
		// errored, never crashed.
		return "errored"
	}
	if knownStatuses[s] {
		return s
	}
	// Unknown future statuses must not read as healthy: that inflates health.
	return "errored"
}

// healthyCount clamps at zero. An SDK resending a terminal update can push
// the errored tally past total, but a negative healthy count is meaningless.
func healthyCount(total, errored int64) int64 {
	if healthy := total - errored; healthy > 0 {
		return healthy
	}
	return 0
}

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

// UpsertSession records one individual session update, keyed by sid.
func (s *Store) UpsertSession(projectID int64, raw []byte) error {
	var u SessionUpdate
	if err := json.Unmarshal(raw, &u); err != nil {
		return fmt.Errorf("decode session: %w", err)
	}
	if strings.TrimSpace(u.SID) == "" {
		return fmt.Errorf("session missing sid")
	}
	release := u.Release
	if release == "" {
		release = strAttr(u.Attrs, "release")
	}
	env := u.Environment
	if env == "" {
		env = strAttr(u.Attrs, "environment")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err := s.db.Exec(`
		INSERT INTO sdk_sessions (project_id, sid, distinct_id, release, environment, status, errors, started, duration_secs, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (project_id, sid) DO UPDATE SET
			distinct_id = excluded.distinct_id,
			release = excluded.release,
			environment = excluded.environment,
			status = excluded.status,
			errors = excluded.errors,
			started = excluded.started,
			duration_secs = excluded.duration_secs,
			updated_at = excluded.updated_at`,
		projectID, u.SID, distinctID(u.DistinctID), release, env,
		normalizeStatus(u.Status), u.Errors, u.Started, u.Duration, now)
	return err
}

// AddAggregates folds one "sessions" envelope item into per-minute
// buckets. SDKs group aggregate sessions by their started timestamp
// rounded down to the minute, so keeping that resolution (instead of
// truncating to the day) lets the health chart bucket aggregates by
// hour for short windows. Rows written before this change hold a bare
// YYYY-MM-DD day in the same column; those still feed whole-window
// totals and daily timeseries points.
func (s *Store) AddAggregates(projectID int64, raw []byte) error {
	var p aggregatesPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		return fmt.Errorf("decode session aggregates: %w", err)
	}
	defRelease := strAttr(p.Attrs, "release")
	defEnv := strAttr(p.Attrs, "environment")
	for _, b := range p.Aggregates {
		release := b.Release
		if release == "" {
			release = defRelease
		}
		env := b.Environment
		if env == "" {
			env = defEnv
		}
		day := bucketMinute(b.Started)
		// Unhandled sessions survived, so they belong in errored, not crashed.
		errored := b.Errored + b.Unhandled
		_, err := s.db.Exec(`
			INSERT INTO sdk_session_buckets (day, project_id, release, environment, exited, errored, crashed, abnormal)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (day, project_id, release, environment) DO UPDATE SET
				exited = sdk_session_buckets.exited + excluded.exited,
				errored = sdk_session_buckets.errored + excluded.errored,
				crashed = sdk_session_buckets.crashed + excluded.crashed,
				abnormal = sdk_session_buckets.abnormal + excluded.abnormal`,
			day, projectID, release, env, b.Exited, errored, b.Crashed, b.Abnormal)
		if err != nil {
			return err
		}
	}
	return nil
}

// bucketMinute reduces an aggregate start timestamp to its UTC minute
// bucket ("YYYY-MM-DDTHH:MM"), the grouping SDKs send. Unparseable
// input lands in the current minute's bucket rather than being dropped.
func bucketMinute(ts string) string {
	if t, err := time.Parse(time.RFC3339Nano, ts); err == nil {
		return t.UTC().Format("2006-01-02T15:04")
	}
	if t, err := time.Parse("2006-01-02T15:04:05", strings.TrimSuffix(ts, "Z")); err == nil {
		return t.Format("2006-01-02T15:04")
	}
	return time.Now().UTC().Format("2006-01-02T15:04")
}

// CrashFree aggregates release health over the window. Release "" means
// all releases; the zero time means all-time.
func (s *Store) CrashFree(projectID int64, release string, since time.Time) (Summary, error) {
	var out Summary
	// Individual sessions: only crashed/abnormal are fatal. Errored sessions
	// (including unhandled and unknown statuses) are not crashes.
	var total, bad int64
	var totalUsers, badUsers int64
	q := `SELECT COUNT(*), SUM(CASE WHEN ` + fatalExpr + ` THEN 1 ELSE 0 END),
		COUNT(DISTINCT CASE WHEN distinct_id != '' THEN distinct_id END),
		COUNT(DISTINCT CASE WHEN distinct_id != '' AND ` + fatalExpr + ` THEN distinct_id END)
		FROM sdk_sessions WHERE project_id = ? AND updated_at >= ?`
	qargs := []any{projectID, strutil.FormatTime(since)}
	if release != "" {
		q += ` AND release = ?`
		qargs = append(qargs, release)
	}
	var badNull, usersNull, badUsersNull sql.NullInt64
	if err := s.db.QueryRow(q, qargs...).Scan(&total, &badNull, &usersNull, &badUsersNull); err != nil {
		return out, err
	}
	bad = badNull.Int64
	totalUsers = usersNull.Int64
	badUsers = badUsersNull.Int64

	// Aggregate buckets add session counts (not users).
	var bexited, berrored, bcrashed, babnormal sql.NullInt64
	bq := `SELECT SUM(exited), SUM(errored), SUM(crashed), SUM(abnormal)
		FROM sdk_session_buckets WHERE project_id = ? AND day >= ?`
	day := since.UTC().Format("2006-01-02")
	if since.IsZero() {
		day = ""
	}
	bargs := []any{projectID, day}
	if release != "" {
		bq += ` AND release = ?`
		bargs = append(bargs, release)
	}
	if err := s.db.QueryRow(bq, bargs...).Scan(&bexited, &berrored, &bcrashed, &babnormal); err != nil {
		return out, err
	}
	total += bexited.Int64 + berrored.Int64 + bcrashed.Int64 + babnormal.Int64
	bad += bcrashed.Int64 + babnormal.Int64

	out.TotalSessions = total
	out.TotalUsers = totalUsers
	if total > 0 {
		out.CrashFreeSessions = float64(healthyCount(total, bad)) / float64(total) * 100
	}
	if totalUsers > 0 {
		out.CrashFreeUsers = float64(healthyCount(totalUsers, badUsers)) / float64(totalUsers) * 100
	}
	return out, nil
}

// Summary is crash-free health over a window.
type Summary struct {
	TotalSessions     int64   `json:"totalSessions"`
	TotalUsers        int64   `json:"users"`
	CrashFreeSessions float64 `json:"crashFreeSessions"`
	CrashFreeUsers    float64 `json:"crashFreeUsers"`
}

// HealthPoint is one timeseries bucket for the session-health area chart.
type HealthPoint struct {
	Bucket  string `json:"bucket"`
	Healthy int64  `json:"healthy"`
	Crashed int64  `json:"crashed"`
}

// HealthTimeseries buckets individual sessions by start time plus
// aggregate buckets by their bucket time. Windows up to two days use
// hourly buckets ("YYYY-MM-DD HH:00", like the dashboard volume
// charts); longer windows use daily buckets ("YYYY-MM-DD"). Daily
// buckets for a 24h window produced just two points - a full day and
// the current partial day - which charted as a straight cliff.
//
// Aggregate rows stored before per-minute buckets landed hold a bare
// day ("YYYY-MM-DD") with no intra-day placement; hourly mode skips
// them (whole-window totals in CrashFree still count them).
func (s *Store) HealthTimeseries(projectID int64, since time.Time) ([]HealthPoint, error) {
	hourly := time.Since(since) <= 2*24*time.Hour

	// label maps a raw "YYYY-MM-DDTHH:MM:SS..." prefix to the chart
	// bucket for the window grain. The second result is false for
	// day-only buckets in hourly mode.
	label := func(raw string) (string, bool) {
		switch {
		case len(raw) >= 13:
			if hourly {
				return raw[:10] + " " + raw[11:13] + ":00", true
			}
			return raw[:10], true
		case len(raw) == 10 && !hourly:
			return raw, true
		case len(raw) == 10:
			return "", false
		default:
			// Missing started timestamp: attribute to the window's
			// first bucket, as before.
			if hourly {
				return since.UTC().Format("2006-01-02 15:00"), true
			}
			return since.UTC().Format("2006-01-02"), true
		}
	}

	byBucket := map[string]*HealthPoint{}
	add := func(raw string, healthy, crashed int64) {
		bucket, ok := label(raw)
		if !ok {
			return
		}
		p := byBucket[bucket]
		if p == nil {
			p = &HealthPoint{Bucket: bucket}
			byBucket[bucket] = p
		}
		p.Healthy += healthy
		p.Crashed += crashed
	}

	rows, err := s.db.Query(`
		SELECT substr(started, 1, 13) AS bucket, COUNT(*),
			SUM(CASE WHEN `+erroredExpr+` THEN 1 ELSE 0 END),
			SUM(CASE WHEN `+fatalExpr+` THEN 1 ELSE 0 END)
		FROM sdk_sessions WHERE project_id = ? AND updated_at >= ?
		GROUP BY bucket ORDER BY bucket`, projectID, strutil.FormatTime(since))
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var bucket string
		var total, errored, fatal sql.NullInt64
		if err := rows.Scan(&bucket, &total, &errored, &fatal); err != nil {
			rows.Close()
			return nil, err
		}
		add(bucket, healthyCount(total.Int64, errored.Int64), fatal.Int64)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// A bucket's errored column already includes unhandled sessions; add the
	// fatal ones to get the full errored tally, but never count them as
	// healthy.
	brows, err := s.db.Query(`
		SELECT substr(day, 1, 13) AS bucket,
			SUM(exited + errored + crashed + abnormal),
			SUM(errored + crashed + abnormal),
			SUM(crashed + abnormal)
		FROM sdk_session_buckets WHERE project_id = ? AND day >= ?
		GROUP BY bucket ORDER BY bucket`, projectID, since.UTC().Format("2006-01-02"))
	if err != nil {
		return nil, err
	}
	defer brows.Close()
	for brows.Next() {
		var bucket string
		var total, errored, fatal sql.NullInt64
		if err := brows.Scan(&bucket, &total, &errored, &fatal); err != nil {
			return nil, err
		}
		add(bucket, healthyCount(total.Int64, errored.Int64), fatal.Int64)
	}
	if err := brows.Err(); err != nil {
		return nil, err
	}

	// Both sources merge into one map; sort so the chart runs in
	// chronological order regardless of which source reported first.
	labels := make([]string, 0, len(byBucket))
	for b := range byBucket {
		labels = append(labels, b)
	}
	sort.Strings(labels)
	out := make([]HealthPoint, 0, len(labels))
	for _, b := range labels {
		out = append(out, *byBucket[b])
	}
	return out, nil
}

// ReleaseHealth is one row of the releases view.
type ReleaseHealth struct {
	Release           string  `json:"release"`
	Events            int64   `json:"events"`
	Issues            int64   `json:"issues"`
	Sessions          int64   `json:"sessions"`
	Users             int64   `json:"users"`
	Transactions      int64   `json:"transactions"`
	CrashFreeSessions float64 `json:"crashFreeSessions"`
	CrashFreeUsers    float64 `json:"crashFreeUsers"`
	FirstSeen         string  `json:"firstSeen"`
	LastSeen          string  `json:"lastSeen"`
}

// Releases rolls every release seen by a project into one row each,
// most recently active first.
func (s *Store) Releases(projectID int64) ([]ReleaseHealth, error) {
	db := s.db
	byRelease := map[string]*ReleaseHealth{}
	var order []string
	touch := func(release string) *ReleaseHealth {
		r, ok := byRelease[release]
		if !ok {
			r = &ReleaseHealth{Release: release}
			byRelease[release] = r
			order = append(order, release)
		}
		return r
	}
	lastActivity := map[string]string{}

	rows, err := db.Query(`
		SELECT COALESCE(NULLIF(release, ''), '(none)'),
			COUNT(*), COUNT(DISTINCT issue_id),
			MIN(timestamp), MAX(timestamp)
		FROM events WHERE project_id = ? GROUP BY 1 ORDER BY MAX(timestamp) DESC`, projectID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var release, first, last string
		var events, issues int64
		if err := rows.Scan(&release, &events, &issues, &first, &last); err != nil {
			rows.Close()
			return nil, err
		}
		r := touch(release)
		r.Events, r.Issues, r.FirstSeen, r.LastSeen = events, issues, first, last
		lastActivity[release] = last
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	srows, err := db.Query(`
		SELECT COALESCE(NULLIF(release, ''), '(none)'), COUNT(*),
			COUNT(DISTINCT CASE WHEN distinct_id != '' THEN distinct_id END),
			MIN(started), MAX(updated_at)
		FROM sdk_sessions WHERE project_id = ? GROUP BY 1`, projectID)
	if err != nil {
		return nil, err
	}
	for srows.Next() {
		var release, first, last string
		var n, users int64
		if err := srows.Scan(&release, &n, &users, &first, &last); err != nil {
			srows.Close()
			return nil, err
		}
		r := touch(release)
		r.Sessions += n
		r.Users += users
		if first != "" && (r.FirstSeen == "" || first < r.FirstSeen) {
			r.FirstSeen = first
		}
		if last != "" && (r.LastSeen == "" || last > r.LastSeen) {
			r.LastSeen = last
			lastActivity[release] = last
		}
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return nil, err
	}

	// Transactions (distributed traces) also record their release.
	trows, err := db.Query(`
		SELECT COALESCE(NULLIF(release, ''), '(none)'), COUNT(*),
			MIN(timestamp), MAX(timestamp)
		FROM transactions WHERE project_id = ? GROUP BY 1`, projectID)
	if err != nil {
		return nil, err
	}
	for trows.Next() {
		var release, first, last string
		var n int64
		if err := trows.Scan(&release, &n, &first, &last); err != nil {
			trows.Close()
			return nil, err
		}
		r := touch(release)
		r.Transactions += n
		if first != "" && (r.FirstSeen == "" || first < r.FirstSeen) {
			r.FirstSeen = first
		}
		if last != "" && (r.LastSeen == "" || last > r.LastSeen) {
			r.LastSeen = last
			lastActivity[release] = last
		}
	}
	trows.Close()
	if err := trows.Err(); err != nil {
		return nil, err
	}

	// Crash-free per release, all-time.
	for _, release := range order {
		rel := release
		if rel == "(none)" {
			rel = ""
		}
		sum, err := s.CrashFree(projectID, rel, time.Time{})
		if err != nil {
			return nil, err
		}
		byRelease[release].Sessions = sum.TotalSessions
		byRelease[release].Users = sum.TotalUsers
		byRelease[release].CrashFreeSessions = sum.CrashFreeSessions
		byRelease[release].CrashFreeUsers = sum.CrashFreeUsers
	}

	// The registry also holds versions registered ahead of any events (a
	// release automation call creates one before the build reports in). Show
	// those as empty rows so the releases view agrees with the CLI.
	rrows, err := db.Query(`SELECT release, first_seen FROM releases WHERE project_id = ?`, projectID)
	if err != nil {
		return nil, err
	}
	for rrows.Next() {
		var release, first string
		if err := rrows.Scan(&release, &first); err != nil {
			rrows.Close()
			return nil, err
		}
		if release == "" {
			continue
		}
		if _, ok := byRelease[release]; !ok {
			r := touch(release)
			r.FirstSeen, r.LastSeen, lastActivity[release] = first, first, first
		}
	}
	rrows.Close()
	if err := rrows.Err(); err != nil {
		return nil, err
	}

	// Most recent activity first.
	sort.SliceStable(order, func(i, j int) bool {
		return lastActivity[order[i]] > lastActivity[order[j]]
	})
	out := make([]ReleaseHealth, 0, len(order))
	for _, release := range order {
		out = append(out, *byRelease[release])
	}
	return out, nil
}

// ReleaseEnvRow breaks one release down by environment.
type ReleaseEnvRow struct {
	Environment string
	Events      int64
	Sessions    int64
}

// ReleaseEnvironments counts a release's events and sessions per
// environment, busiest first. Release "" reads as "(none)", matching the
// Releases rollup's label for empty releases.
func (s *Store) ReleaseEnvironments(projectID int64, release string) ([]ReleaseEnvRow, error) {
	db := s.db
	byEnv := map[string]*ReleaseEnvRow{}
	var order []string
	touch := func(env string) *ReleaseEnvRow {
		if env == "" {
			env = "(none)"
		}
		r, ok := byEnv[env]
		if !ok {
			r = &ReleaseEnvRow{Environment: env}
			byEnv[env] = r
			order = append(order, env)
		}
		return r
	}

	rows, err := db.Query(`
		SELECT COALESCE(NULLIF(environment, ''), '(none)'), COUNT(*)
		FROM events WHERE project_id = ? AND release = ? GROUP BY 1`, projectID, release)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var env string
		var n int64
		if err := rows.Scan(&env, &n); err != nil {
			rows.Close()
			return nil, err
		}
		touch(env).Events = n
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	srows, err := db.Query(`
		SELECT COALESCE(NULLIF(environment, ''), '(none)'), COUNT(*)
		FROM sdk_sessions WHERE project_id = ? AND release = ? GROUP BY 1`, projectID, release)
	if err != nil {
		return nil, err
	}
	for srows.Next() {
		var env string
		var n int64
		if err := srows.Scan(&env, &n); err != nil {
			srows.Close()
			return nil, err
		}
		touch(env).Sessions = n
	}
	srows.Close()
	if err := srows.Err(); err != nil {
		return nil, err
	}

	sort.SliceStable(order, func(i, j int) bool {
		a, b := byEnv[order[i]], byEnv[order[j]]
		if a.Events != b.Events {
			return a.Events > b.Events
		}
		return a.Sessions > b.Sessions
	})
	out := make([]ReleaseEnvRow, 0, len(order))
	for _, env := range order {
		out = append(out, *byEnv[env])
	}
	return out, nil
}
