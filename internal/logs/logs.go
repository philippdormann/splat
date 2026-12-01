// Package logs stores the structured log records SDKs send as envelope
// items with {"type":"log"} (Sentry's logs product: logger.info/warn/...).
// They are queryable per project by level, environment, text, and trace -
// and unlike events they never create issues or notify.
package logs

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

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

type Filter struct {
	Level       string // "" = any
	Environment string // "" = any
	Query       string // substring on message
	TraceID     string
	Limit       int
	Offset      int

	// Attribute filter expression(s) over the stored JSON attributes.
	// Accepted forms: key:value (string match), key>num, key>=num,
	// key<num, key<=num, key:a..b (range), key:a,b or key:[a,b]
	// (multi-value). Multiple aliases are accepted so callers can use
	// whichever name is natural.
	Attributes            string
	Attribute             string
	Attr                  string
	Attrs                 string
	AttributeFilter       string
	AttrFilter            string
	AttributesFilter      string
	AttrsFilter           string
	AttributeQuery        string
	AttrQuery             string
	AttributesQuery       string
	AttrsQuery            string
	AttributeExpression   string
	AttrExpression        string
	AttributesExpression  string
	AttrsExpression       string
	AttributeFilters      string
	AttrFilters           string
	AttributesFilters     string
	AttrsFilters          string
}

// attrCond is a parsed attribute filter condition.
type attrCond struct {
	key string
	// kind: eq, cmp, range, in
	kind string
	// cmp operator for kind=cmp
	cmp string
	num float64
	// range
	numRange bool
	strRange bool
	loNum, hiNum float64
	loStr, hiStr string
	// in
	values []string
	// eq
	value string
}

func isAttrKeyChar(r rune) bool {
	return (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
		(r >= '0' && r <= '9') || r == '_' || r == '.' || r == '-'
}

func parseAttrClause(s string) (attrCond, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return attrCond{}, false
	}
	i := 0
	runes := []rune(s)
	for i < len(runes) && isAttrKeyChar(runes[i]) {
		i++
	}
	if i == 0 {
		return attrCond{}, false
	}
	key := string(runes[:i])
	rest := strings.TrimSpace(string(runes[i:]))
	if rest == "" {
		return attrCond{}, false
	}
	// numeric comparisons
	for _, op := range []string{">=", "<=", ">", "<"} {
		if strings.HasPrefix(rest, op) {
			numStr := strings.TrimSpace(rest[len(op):])
			num, err := strconv.ParseFloat(numStr, 64)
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
	// range a..b
	if !strings.HasPrefix(val, "[") && strings.Contains(val, "..") {
		parts := strings.SplitN(val, "..", 2)
		loStr := strings.TrimSpace(parts[0])
		hiStr := strings.TrimSpace(parts[1])
		loNum, loErr := strconv.ParseFloat(loStr, 64)
		hiNum, hiErr := strconv.ParseFloat(hiStr, 64)
		if loErr == nil && hiErr == nil {
			return attrCond{key: key, kind: "range", numRange: true, loNum: loNum, hiNum: hiNum}, true
		}
		return attrCond{key: key, kind: "range", strRange: true, loStr: loStr, hiStr: hiStr}, true
	}
	// bracket list
	if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
		inner := strings.TrimSpace(val[1 : len(val)-1])
		items := splitAttrValues(inner)
		return attrCond{key: key, kind: "in", values: items}, true
	}
	// comma list
	if strings.Contains(val, ",") {
		items := splitAttrValues(val)
		return attrCond{key: key, kind: "in", values: items}, true
	}
	return attrCond{key: key, kind: "eq", value: val}, true
}

func splitAttrValues(s string) []string {
	parts := strings.Split(s, ",")
	out := []string{}
	for _, p := range parts {
		v := strings.TrimSpace(p)
		v = strings.Trim(v, "\"'")
		if v != "" {
			out = append(out, v)
		}
	}
	return out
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

func attrStringExpr(key string, isPg bool) string {
	if isPg {
		return "attributes_json::json->>'" + key + "'"
	}
	return "CAST(json_extract(attributes_json, '$.\"" + key + "\"') AS TEXT)"
}

func attrNumExpr(key string, isPg bool) string {
	if isPg {
		return "(attributes_json::json->>'" + key + "')::double precision"
	}
	return "CAST(json_extract(attributes_json, '$.\"" + key + "\"') AS REAL)"
}

func (c attrCond) toSQL(isPg bool) (string, []any, error) {
	if err := validateAttrKey(c.key); err != nil {
		return "", nil, err
	}
	switch c.kind {
	case "eq":
		return attrStringExpr(c.key, isPg) + " = ?", []any{c.value}, nil
	case "cmp":
		return attrNumExpr(c.key, isPg) + " " + c.cmp + " ?", []any{c.num}, nil
	case "range":
		if c.numRange {
			return attrNumExpr(c.key, isPg) + " >= ? AND " + attrNumExpr(c.key, isPg) + " <= ?", []any{c.loNum, c.hiNum}, nil
		}
		return attrStringExpr(c.key, isPg) + " >= ? AND " + attrStringExpr(c.key, isPg) + " <= ?", []any{c.loStr, c.hiStr}, nil
	case "in":
		if len(c.values) == 0 {
			return "1 = 0", nil, nil
		}
		placeholders := strings.Repeat("?,", len(c.values))
		placeholders = strings.TrimSuffix(placeholders, ",")
		args := make([]any, len(c.values))
		for i, v := range c.values {
			args[i] = v
		}
		return attrStringExpr(c.key, isPg) + " IN (" + placeholders + ")", args, nil
	}
	return "", nil, fmt.Errorf("unknown attribute condition kind %q", c.kind)
}

func (f Filter) attrExpressions() []string {
	out := []string{}
	for _, v := range []string{
		f.Attributes, f.Attribute, f.Attr, f.Attrs,
		f.AttributeFilter, f.AttrFilter, f.AttributesFilter, f.AttrsFilter,
		f.AttributeQuery, f.AttrQuery, f.AttributesQuery, f.AttrsQuery,
		f.AttributeExpression, f.AttrExpression, f.AttributesExpression, f.AttrsExpression,
		f.AttributeFilters, f.AttrFilters, f.AttributesFilters, f.AttrsFilters,
	} {
		if strings.TrimSpace(v) != "" {
			out = append(out, v)
		}
	}
	return out
}

func (s *Store) List(projectID int64, f Filter) ([]Entry, error) {
	where := "WHERE project_id = ?"
	args := []any{projectID}
	if f.Level != "" {
		where += " AND level = ?"
		args = append(args, f.Level)
	}
	if f.Environment != "" {
		where += " AND environment = ?"
		args = append(args, f.Environment)
	}
	if f.TraceID != "" {
		where += " AND trace_id = ?"
		args = append(args, f.TraceID)
	}
	if f.Query != "" {
		where += " AND message LIKE ?"
		args = append(args, "%"+f.Query+"%")
	}

	// Parse attribute filter expressions.
	var conds []attrCond
	for _, expr := range f.attrExpressions() {
		expr = strings.TrimSpace(expr)
		if expr == "" {
			continue
		}
		tokens := strings.Fields(expr)
		parsedAll := len(tokens) > 1
		var tokenConds []attrCond
		if parsedAll {
			for _, tok := range tokens {
				c, ok := parseAttrClause(tok)
				if !ok {
					parsedAll = false
					break
				}
				tokenConds = append(tokenConds, c)
			}
		}
		if parsedAll && len(tokenConds) > 0 {
			conds = append(conds, tokenConds...)
		} else {
			c, ok := parseAttrClause(expr)
			if !ok {
				return nil, fmt.Errorf("invalid attribute filter: %s", expr)
			}
			conds = append(conds, c)
		}
	}
	for _, c := range conds {
		frag, cArgs, err := c.toSQL(s.db.IsPostgres())
		if err != nil {
			return nil, err
		}
		where += " AND " + frag
		args = append(args, cArgs...)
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
