package logs

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philippdormann/splat/internal/database"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

func TestInsertAndList(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "logs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k'), ('t2', 't2', 'k2')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)

	batch, err := sentryprotocol.ParseLogBatch([]byte(`{"items": [
		{"timestamp": 1719398400, "severity_number": 9, "body": "hello", "trace_id": "t1"},
		{"timestamp": 1719398401, "severity_number": 18, "body": "boom", "trace_id": "t1"},
		{"timestamp": 1719398402, "severity_number": 9, "body": "other"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertBatch(1, "production", batch); err != nil {
		t.Fatal(err)
	}

	all, err := s.List(1, Filter{})
	if err != nil || len(all) != 3 {
		t.Fatalf("list = %v, %v", all, err)
	}
	if all[0].Message != "other" || all[0].Environment != "production" {
		t.Fatalf("newest first with default env: %+v", all[0])
	}

	errors, err := s.List(1, Filter{Level: "error"})
	if err != nil || len(errors) != 1 || errors[0].Message != "boom" {
		t.Fatalf("level filter = %v, %v", errors, err)
	}

	byTrace, err := s.List(1, Filter{TraceID: "t1"})
	if err != nil || len(byTrace) != 2 {
		t.Fatalf("trace filter = %v, %v", byTrace, err)
	}

	byQuery, err := s.List(1, Filter{Query: "hell"})
	if err != nil || len(byQuery) != 1 {
		t.Fatalf("query filter = %v, %v", byQuery, err)
	}

	// Other projects are isolated; empty batch is a no-op.
	if err := s.InsertBatch(2, "staging", &sentryprotocol.LogBatch{}); err != nil {
		t.Fatal(err)
	}
	mine, _ := s.List(2, Filter{})
	if len(mine) != 0 {
		t.Fatalf("project isolation broken: %v", mine)
	}
}

func TestInsertBatchSkipsStaleAndClampsFields(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "logs-sanitize.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)

	body := strings.Repeat("m", 5000)
	raw := fmt.Sprintf(`{"items":[
		{"timestamp":1719398400,"body":%q,"trace_id":%q,"span_id":%q,"level":"strange-level"},
		{"timestamp":-5,"body":"from before 1970"},
		{"timestamp":1719398401,"severity_number":"bad","body":"malformed"}
	]}`, body, strings.Repeat("t", 100), strings.Repeat("s", 100))
	batch, err := sentryprotocol.ParseLogBatch([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertBatch(1, "production", batch); err != nil {
		t.Fatalf("insert: %v", err)
	}

	entries, err := s.List(1, Filter{})
	if err != nil || len(entries) != 1 {
		t.Fatalf("entries = %v, %v", entries, err)
	}
	got := entries[0]
	if len(got.Message) != sentryprotocol.MaxLogMessage || len(got.TraceID) != sentryprotocol.MaxTraceID ||
		len(got.SpanID) != sentryprotocol.MaxSpanID {
		t.Fatalf("fields not clamped: msg=%d trace=%d span=%d", len(got.Message), len(got.TraceID), len(got.SpanID))
	}
	if got.Level != "info" || got.Environment != "production" {
		t.Fatalf("unknown level/env = %q/%q", got.Level, got.Environment)
	}
}

func TestInsertBatchAcceptsRFC3339Timestamps(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "logs-rfc3339.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)
	batch, err := sentryprotocol.ParseLogBatch([]byte(`{"items":[
		{"timestamp":"2024-06-26T12:00:01Z","body":"with offset"},
		{"timestamp":"2024-06-26T14:00:02+02:00","body":"with +02:00"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertBatch(1, "production", batch); err != nil {
		t.Fatalf("insert: %v", err)
	}
	entries, err := s.List(1, Filter{})
	if err != nil || len(entries) != 2 {
		t.Fatalf("entries = %v, %v", entries, err)
	}
	// 14:00:02+02:00 is 12:00:02Z and sorts newest first.
	if got := entries[0].Timestamp.Format(time.RFC3339); got != "2024-06-26T12:00:02Z" {
		t.Fatalf("offset timestamp = %v", entries[0].Timestamp)
	}
}

func TestListFilterByEnvironment(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "logs-env.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)

	// Attribute hints override the project default; missing hints inherit it.
	batch, err := sentryprotocol.ParseLogBatch([]byte(`{"items": [
		{"timestamp": 1719398400, "severity_number": 9, "body": "in prod", "attributes": {"environment": "production"}},
		{"timestamp": 1719398401, "severity_number": 18, "body": "in staging", "attributes": {"environment": "staging"}},
		{"timestamp": 1719398402, "severity_number": 9, "body": "also prod"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertBatch(1, "production", batch); err != nil {
		t.Fatal(err)
	}

	staging, err := s.List(1, Filter{Environment: "staging"})
	if err != nil || len(staging) != 1 || staging[0].Message != "in staging" {
		t.Fatalf("environment filter = %v, %v", staging, err)
	}
	prod, err := s.List(1, Filter{Environment: "production"})
	if err != nil || len(prod) != 2 {
		t.Fatalf("environment filter = %v, %v", prod, err)
	}
	// Environment composes with the existing level and text filters.
	combined, err := s.List(1, Filter{Environment: "staging", Level: "info", Query: "prod"})
	if err != nil || len(combined) != 0 {
		t.Fatalf("combined filters = %v, %v", combined, err)
	}
	combined, err = s.List(1, Filter{Environment: "staging", Level: "error", Query: "staging"})
	if err != nil || len(combined) != 1 {
		t.Fatalf("combined filters = %v, %v", combined, err)
	}
}

func TestListFilterByAttributes(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "logs-attr.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)

	batch, err := sentryprotocol.ParseLogBatch([]byte(`{"items": [
		{"timestamp": 1719398400, "severity_number": 9, "body": "a", "attributes": {"service": "api", "status": 200, "dur": 12.5}},
		{"timestamp": 1719398401, "severity_number": 9, "body": "b", "attributes": {"service": "web", "status": 404, "dur": 50}},
		{"timestamp": 1719398402, "severity_number": 9, "body": "c", "attributes": {"service": "api", "status": 500, "tags": ["x","y"]}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertBatch(1, "production", batch); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		expr string
		want int
	}{
		{"service:api", 2},
		{"status>400", 2},
		{"status>=404", 2},
		{"status<300", 1},
		{"status<=200", 1},
		{"dur:10..20", 1},
		{"status:404,500", 2},
		{"status:[404,500]", 2},
		{"service:web status:404", 1},
	}
	for _, tc := range cases {
		got, err := s.List(1, Filter{Attributes: tc.expr})
		if err != nil {
			t.Fatalf("expr %q: %v", tc.expr, err)
		}
		if len(got) != tc.want {
			t.Fatalf("expr %q: got %d want %d", tc.expr, len(got), tc.want)
		}
	}
}

func TestAttributeClauseParsing(t *testing.T) {
	valid := []struct {
		expr string
		kind string
	}{
		{"service:api", "eq"},
		{`owner:"Ann Lee"`, "eq"},
		{"status>400", "cmp"},
		{"status>=400", "cmp"},
		{"status<400", "cmp"},
		{"status<=400", "cmp"},
		{"dur:10..20", "range"},
		{"name:a..z", "range"},
		{"status:404,500", "in"},
		{"status:[404, 500]", "in"},
		{"user.name:api", "eq"},
	}
	for _, tc := range valid {
		cond, ok := parseAttrClause(tc.expr)
		if !ok || cond.kind != tc.kind {
			t.Errorf("parseAttrClause(%q) = %+v, %v; want %s", tc.expr, cond, ok, tc.kind)
		}
	}
	for _, expr := range []string{"", "service", "service:", "status>abc", "status:[]", "bad key:value", "$key:value"} {
		if cond, ok := parseAttrClause(expr); ok {
			t.Errorf("parseAttrClause(%q) = %+v; want invalid", expr, cond)
		}
	}

	clauses := splitAttrClauses(`service:[api, web] owner:"Ann Lee" status>400`)
	if len(clauses) != 3 || clauses[0] != "service:[api, web]" || clauses[1] != `owner:"Ann Lee"` {
		t.Fatalf("splitAttrClauses = %q", clauses)
	}
}

func TestAttributeSQLParity(t *testing.T) {
	cond, ok := parseAttrClause("user.name>=10.5")
	if !ok {
		t.Fatal("parse failed")
	}
	sqlite, sqliteArgs, err := cond.toSQL(false)
	if err != nil {
		t.Fatal(err)
	}
	pg, pgArgs, err := cond.toSQL(true)
	if err != nil {
		t.Fatal(err)
	}
	if want := `(json_type(attributes_json, '$."user.name"') IN ('integer','real') AND CAST(json_extract(attributes_json, '$."user.name"') AS REAL) >= ?)`; sqlite != want {
		t.Errorf("sqlite = %q; want %q", sqlite, want)
	}
	if want := `(jsonb_typeof(attributes_json::jsonb->'user.name') = 'number' AND (attributes_json::json->>'user.name')::double precision >= ?)`; pg != want {
		t.Errorf("postgres = %q; want %q", pg, want)
	}
	if len(sqliteArgs) != 1 || len(pgArgs) != 1 {
		t.Fatalf("args = %v / %v", sqliteArgs, pgArgs)
	}

	// Both dialects use the same number of rebinding placeholders for
	// every condition kind, including value lists.
	for _, expr := range []string{"service:api", "dur:10..20", "status:[404, 500]", "name:a..z"} {
		cond, ok := parseAttrClause(expr)
		if !ok {
			t.Fatalf("parse %q failed", expr)
		}
		for _, isPg := range []bool{false, true} {
			query, args, err := cond.toSQL(isPg)
			if err != nil {
				t.Fatalf("%q pg=%v: %v", expr, isPg, err)
			}
			if strings.Count(query, "?") != len(args) {
				t.Errorf("%q pg=%v: %d placeholders for %d args: %q", expr, isPg, strings.Count(query, "?"), len(args), query)
			}
			if isPg && strings.Contains(query, "json_extract") {
				t.Errorf("postgres query uses SQLite JSON: %q", query)
			}
			if !isPg && strings.Contains(query, "jsonb") {
				t.Errorf("sqlite query uses Postgres JSON: %q", query)
			}
		}
	}
}

func TestListMultipleFilterValues(t *testing.T) {
	db, err := database.Open(filepath.Join(t.TempDir(), "logs-multi.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`INSERT INTO projects (name, slug, public_key) VALUES ('t', 't', 'k')`); err != nil {
		t.Fatal(err)
	}
	s := NewStore(db)
	batch, err := sentryprotocol.ParseLogBatch([]byte(`{"items": [
		{"timestamp": 1719398400, "severity_number": 9, "body": "alpha", "trace_id": "t1", "attributes": {"environment": "production", "service": "api", "status": 200, "user.name": "Ann Lee"}},
		{"timestamp": 1719398401, "severity_number": 18, "body": "beta", "trace_id": "t2", "attributes": {"environment": "staging", "service": "web", "status": 404, "user.name": "Bob"}},
		{"timestamp": 1719398402, "severity_number": 13, "body": "gamma", "trace_id": "t3", "attributes": {"environment": "production", "service": "api", "status": 500, "user.name": "Ann Lee"}}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.InsertBatch(1, "production", batch); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		filter Filter
		want   int
	}{
		{"levels slice", Filter{Levels: []string{"error", "warn"}}, 2},
		{"levels comma", Filter{Level: "error,warn"}, 2},
		{"environments slice", Filter{Environments: []string{"staging", "production"}}, 3},
		{"environment comma", Filter{Environment: "staging,production"}, 3},
		{"trace ids slice", Filter{TraceIDs: []string{"t1", "t3"}}, 2},
		{"trace ids comma", Filter{TraceID: "t1,t2"}, 2},
		{"queries slice", Filter{Queries: []string{"alpha", "gamma"}}, 2},
		{"query keeps commas", Filter{Query: "alpha, beta"}, 0},
		{"combined filters", Filter{Levels: []string{"warn", "error"}, Attributes: "service:api"}, 1},
		{"dotted key with spaces", Filter{Attributes: `user.name:"Ann Lee"`}, 2},
		{"bracket list with spaces", Filter{Attributes: "status:[404, 500]"}, 2},
		{"multiple clauses with AND", Filter{Attributes: "service:api AND status>400"}, 1},
		{"non numeric string is not zero", Filter{Attributes: "service<300"}, 0},
	}
	for _, tc := range cases {
		got, err := s.List(1, tc.filter)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(got) != tc.want {
			t.Errorf("%s: got %d want %d", tc.name, len(got), tc.want)
		}
	}

	for _, expr := range []string{"service", "service>", "service>abc", "service:", "service:[]", "bad key:value", "$key:value"} {
		if _, err := s.List(1, Filter{Attributes: expr}); !errors.Is(err, ErrInvalidFilter) {
			t.Errorf("expr %q: got %v, want ErrInvalidFilter", expr, err)
		}
	}
}
