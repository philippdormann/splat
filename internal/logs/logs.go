// Package logs stores the structured log records SDKs send as envelope
// items with {"type":"log"} (logger.info/warn/...). They are queryable per
// project by level, environment, text, trace and stored attributes - and
// unlike events they never create issues or notify.
package logs

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

type Store struct{ db *database.DB }

func NewStore(db *database.DB) *Store { return &Store{db: db} }

type Entry struct {
	ID          int64
	ProjectID   int64
	Timestamp   time.Time
	Level       string
	Message     string
	TraceID     string
	SpanID      string
	Release     string
	Environment string
	Attributes  string // raw JSON object
}

// MaxBatch caps stored records per envelope item: a single "log" item can
// carry hundreds of records and readBody already bounds the request at
// 2MiB, so this only drops pathological overflow, oldest-first preserved.
const MaxBatch = 1000

// InsertBatch persists one parsed log batch. Attributes may carry release
// / environment hints under well-known keys; otherwise the project's
// default environment applies and release stays empty.
func (s *Store) InsertBatch(projectID int64, defaultEnv string, batch *sentryprotocol.LogBatch) error {
	if batch == nil || len(batch.Items) == 0 {
		return nil
	}
	items := batch.Items
	if len(items) > MaxBatch {
		items = items[:MaxBatch]
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	stmt, err := tx.Prepare(`INSERT INTO logs
		(project_id, timestamp, level, message, trace_id, span_id, release, environment, attributes_json)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		tx.Rollback()
		return err
	}
	defer stmt.Close()
	for _, rec := range items {
		ts, ok := sentryprotocol.ParseFlexibleTimestamp(rec.Timestamp)
		if ok && !ts.After(time.Unix(0, 0).UTC()) {
			continue // one stale line must not drop the rest of the batch
		}
		if !ok {
			ts = time.Now().UTC() // keep the old fallback for a missing timestamp
		}
		attrs := strings.TrimSpace(string(rec.Attributes))
		if attrs == "" || attrs == "null" {
			attrs = "{}"
		}
		release, env := attrHint(rec.Attributes, "release", "sentry.release"), attrHint(rec.Attributes, "environment", "sentry.environment")
		if env == "" {
			env = defaultEnv
		}
		s := sentryprotocol.Clamp
		msg := s(rec.Text(), sentryprotocol.MaxLogMessage)
		if _, err := stmt.Exec(projectID,
			ts.UTC().Format(time.RFC3339Nano),
			s(rec.NormalizedLevel(), sentryprotocol.MaxLevel), msg,
			s(rec.TraceID, sentryprotocol.MaxTraceID), s(rec.SpanID, sentryprotocol.MaxSpanID),
			s(release, sentryprotocol.MaxRelease), s(env, sentryprotocol.MaxEnvironment), attrs); err != nil {
			tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

// attrHint reads a best-effort string attribute trying each key in order.
func attrHint(raw []byte, keys ...string) string {
	// Minimal parse without encoding/json into map[string]any: attributes
	// are small and this path runs per record.
	var m map[string]string
	if err := json.Unmarshal(raw, &m); err == nil {
		for _, k := range keys {
			if v := m[k]; v != "" {
				return v
			}
		}
	}
	return ""
}

// ErrInvalidFilter marks a malformed attribute filter expression so callers
// can answer with a client error instead of an internal one.
var ErrInvalidFilter = errors.New("invalid attribute filter")

// Filter selects log records. The singular fields are the original API and
// keep working; the slice fields let a caller pass several values, which
// match as any-of. Values within one filter are OR-ed, different filters
// are AND-ed.
type Filter struct {
	Level        string // "" = any
	Environment  string // "" = any
	Query        string // substring on message
	TraceID      string
	Levels       []string
	Environments []string
	Queries      []string
	TraceIDs     []string

	// Attributes is a whitespace-separated list of conditions on the stored
	// JSON object: key:value, key>num, key>=num, key<num, key<=num,
	// key:lo..hi (numeric or lexical range), key:a,b and key:[a,b].
	Attributes string
	Limit      int
	Offset     int
}

// filterValues normalizes the legacy single value and any multi-value
// variants. Comma-separated values are accepted for identifier-like
// filters; message queries keep their commas and are passed as repeated
// values only.
func filterValues(single string, many []string, splitCommas bool) []string {
	seen := map[string]bool{}
	out := []string{}
	add := func(v string) {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	for _, group := range append([]string{single}, many...) {
		if splitCommas {
			for _, part := range strings.Split(group, ",") {
				add(part)
			}
		} else {
			add(group)
		}
	}
	return out
}

func anyOfClause(column, op string, n int) string {
	parts := make([]string, n)
	for i := range parts {
		parts[i] = column + " " + op + " ?"
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

// attrCond is one parsed attribute filter condition.
type attrCond struct {
	key  string
	kind string // eq, cmp, range, in
	cmp  string
	num  float64

	numRange     bool
	strRange     bool
	loNum, hiNum float64
	loStr, hiStr string

	values []string // in
	value  string   // eq
}

func isAttrKeyChar(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') || r == '_' || r == '.' || r == '-'
}

// splitAttrClauses splits on whitespace outside brackets and quotes so
// service:[api, web] and owner:"Ann Lee" stay single conditions.
func splitAttrClauses(expr string) []string {
	out := []string{}
	var cur strings.Builder
	depth := 0
	var quote rune
	for _, r := range expr {
		if quote != 0 {
			cur.WriteRune(r)
			if r == quote {
				quote = 0
			}
			continue
		}
		switch {
		case r == '"' || r == '\'':
			quote = r
			cur.WriteRune(r)
		case r == '[':
			depth++
			cur.WriteRune(r)
		case r == ']':
			if depth > 0 {
				depth--
			}
			cur.WriteRune(r)
		case unicode.IsSpace(r) && depth == 0:
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteRune(r)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

// splitAttrValues splits a value list on commas outside quotes, dropping
// surrounding quotes from individual values.
func splitAttrValues(s string) []string {
	out := []string{}
	var cur strings.Builder
	var quote rune
	add := func() {
		if v := strings.TrimSpace(cur.String()); v != "" {
			out = append(out, v)
		}
		cur.Reset()
	}
	for _, r := range s {
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
			continue
		}
		switch {
		case r == '"' || r == '\'':
			quote = r
		case r == ',':
			add()
		default:
			cur.WriteRune(r)
		}
	}
	add()
	return out
}

func parseAttrClause(s string) (attrCond, bool) {
	runes := []rune(strings.TrimSpace(s))
	i := 0
	for i < len(runes) && isAttrKeyChar(runes[i]) {
		i++
	}
	if i == 0 || i == len(runes) {
		return attrCond{}, false
	}
	key := string(runes[:i])
	rest := strings.TrimSpace(string(runes[i:]))

	// Numeric comparisons.
	for _, op := range []string{">=", "<=", ">", "<"} {
		if strings.HasPrefix(rest, op) {
			num, err := strconv.ParseFloat(strings.TrimSpace(rest[len(op):]), 64)
			if err != nil {
				return attrCond{}, false
			}
			return attrCond{key: key, kind: "cmp", cmp: op, num: num}, true
		}
	}
	if !strings.HasPrefix(rest, ":") {
		return attrCond{}, false
	}

	val := strings.TrimSpace(rest[1:])
	if val == "" {
		return attrCond{}, false
	}
	// Bracketed value list: key:[a, b].
	if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
		values := splitAttrValues(strings.TrimSpace(val[1 : len(val)-1]))
		if len(values) == 0 {
			return attrCond{}, false
		}
		return attrCond{key: key, kind: "in", values: values}, true
	}
	// Numeric or lexical range: key:10..20.
	if !strings.Contains(val, "[") && strings.Contains(val, "..") {
		parts := strings.SplitN(val, "..", 2)
		loStr, hiStr := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
		if loStr == "" || hiStr == "" {
			return attrCond{}, false
		}
		loNum, loErr := strconv.ParseFloat(loStr, 64)
		hiNum, hiErr := strconv.ParseFloat(hiStr, 64)
		if loErr == nil && hiErr == nil {
			return attrCond{key: key, kind: "range", numRange: true, loNum: loNum, hiNum: hiNum}, true
		}
		return attrCond{key: key, kind: "range", strRange: true, loStr: loStr, hiStr: hiStr}, true
	}
	// Comma-separated value list or a single value.
	values := splitAttrValues(val)
	if len(values) == 0 {
		return attrCond{}, false
	}
	if len(values) > 1 {
		return attrCond{key: key, kind: "in", values: values}, true
	}
	return attrCond{key: key, kind: "eq", value: values[0]}, true
}

func validateAttrKey(key string) error {
	if key == "" {
		return fmt.Errorf("empty attribute key")
	}
	for _, r := range key {
		if !isAttrKeyChar(r) {
			return fmt.Errorf("invalid attribute key %q", key)
		}
	}
	return nil
}

// jsonPath quotes the key so dots and dashes are literal key characters
// rather than nested path segments.
func jsonPath(key string) string { return `$."` + key + `"` }

// Expressions use the database's native JSON access. Placeholders stay
// "?" and are rebound by database.DB on Postgres.
func attrStringExpr(key string, isPg bool) string {
	if isPg {
		return "attributes_json::json->>'" + key + "'"
	}
	return `CAST(json_extract(attributes_json, '` + jsonPath(key) + `') AS TEXT)`
}

func attrNumExpr(key string, isPg bool) string {
	if isPg {
		return "(attributes_json::json->>'" + key + "')::double precision"
	}
	return `CAST(json_extract(attributes_json, '` + jsonPath(key) + `') AS REAL)`
}

// attrNumberGuard keeps non-numeric JSON values from comparing as zero on
// SQLite, matching Postgres where casting text to a number would fail.
func attrNumberGuard(key string, isPg bool) string {
	if isPg {
		return "jsonb_typeof(attributes_json::jsonb->'" + key + "') = 'number'"
	}
	return `json_type(attributes_json, '` + jsonPath(key) + `') IN ('integer','real')`
}

func (c attrCond) toSQL(isPg bool) (string, []any, error) {
	if err := validateAttrKey(c.key); err != nil {
		return "", nil, err
	}
	switch c.kind {
	case "eq":
		return attrStringExpr(c.key, isPg) + " = ?", []any{c.value}, nil
	case "cmp":
		return "(" + attrNumberGuard(c.key, isPg) + " AND " + attrNumExpr(c.key, isPg) + " " + c.cmp + " ?)", []any{c.num}, nil
	case "range":
		if c.numRange {
			expr := attrNumExpr(c.key, isPg)
			return "(" + attrNumberGuard(c.key, isPg) + " AND " + expr + " >= ? AND " + expr + " <= ?)", []any{c.loNum, c.hiNum}, nil
		}
		expr := attrStringExpr(c.key, isPg)
		return "(" + expr + " >= ? AND " + expr + " <= ?)", []any{c.loStr, c.hiStr}, nil
	case "in":
		if len(c.values) == 0 {
			return "1 = 0", nil, nil
		}
		args := make([]any, len(c.values))
		for i, v := range c.values {
			args[i] = v
		}
		return attrStringExpr(c.key, isPg) + " IN (" + strings.TrimSuffix(strings.Repeat("?,", len(args)), ",") + ")", args, nil
	}
	return "", nil, fmt.Errorf("unknown attribute condition kind %q", c.kind)
}

// attrConditions parses a whole expression into SQL fragments and args.
func attrConditions(expr string, isPg bool) ([]string, []any, error) {
	where := []string{}
	args := []any{}
	for _, clause := range splitAttrClauses(expr) {
		if strings.EqualFold(clause, "AND") {
			continue
		}
		cond, ok := parseAttrClause(clause)
		if !ok {
			return nil, nil, fmt.Errorf("%w: %q", ErrInvalidFilter, clause)
		}
		frag, condArgs, err := cond.toSQL(isPg)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %v", ErrInvalidFilter, err)
		}
		where = append(where, frag)
		args = append(args, condArgs...)
	}
	return where, args, nil
}

func (s *Store) List(projectID int64, f Filter) ([]Entry, error) {
	where := "WHERE project_id = ?"
	args := []any{projectID}

	for _, filter := range []struct {
		single string
		many   []string
		column string
		op     string
		wrap   func(string) string
	}{
		{f.Level, f.Levels, "level", "=", func(v string) string { return strings.ToLower(v) }},
		{f.Environment, f.Environments, "environment", "=", nil},
		{f.TraceID, f.TraceIDs, "trace_id", "=", nil},
		{f.Query, f.Queries, "message", "LIKE", func(v string) string { return "%" + v + "%" }},
	} {
		values := filterValues(filter.single, filter.many, filter.column != "message")
		if len(values) == 0 {
			continue
		}
		if filter.wrap != nil {
			for i, v := range values {
				values[i] = filter.wrap(v)
			}
		}
		where += " AND " + anyOfClause(filter.column, filter.op, len(values))
		for _, v := range values {
			args = append(args, v)
		}
	}

	if strings.TrimSpace(f.Attributes) != "" {
		frags, attrArgs, err := attrConditions(f.Attributes, s.db.IsPostgres())
		if err != nil {
			return nil, err
		}
		for _, frag := range frags {
			where += " AND " + frag
		}
		args = append(args, attrArgs...)
	}

	limit := f.Limit
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT id, project_id, timestamp, level, message,
		trace_id, span_id, release, environment, attributes_json
		FROM logs `+where+` ORDER BY timestamp DESC, id DESC LIMIT ? OFFSET ?`,
		append(args, limit, f.Offset)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var ts string
		if err := rows.Scan(&e.ID, &e.ProjectID, &ts, &e.Level, &e.Message,
			&e.TraceID, &e.SpanID, &e.Release, &e.Environment, &e.Attributes); err != nil {
			return nil, err
		}
		e.Timestamp, _ = time.Parse(time.RFC3339Nano, ts)
		out = append(out, e)
	}
	return out, rows.Err()
}

// SweepBefore deletes records older than cutoff for retention, returning
// the row count removed.
func (s *Store) SweepBefore(projectID int64, cutoff time.Time) (int64, error) {
	res, err := s.db.Exec(`DELETE FROM logs WHERE project_id = ? AND timestamp < ?`,
		projectID, cutoff.UTC().Format(time.RFC3339Nano))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
