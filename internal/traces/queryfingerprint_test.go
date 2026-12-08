package traces

import (
	"strings"
	"testing"
	"time"
)

func atMS(ms int64) time.Time { return time.Unix(0, ms*int64(time.Millisecond)) }

func TestNormalizeQueryShapeGroupsLiterals(t *testing.T) {
	cases := []struct {
		name, first, second string
	}{
		{
			name:   "string and number literals",
			first:  "SELECT * FROM users WHERE name = 'alice' AND id = 42",
			second: "select  *  from users where name='bob' and id=99 ",
		},
		{
			name:   "in lists",
			first:  "SELECT id FROM orders WHERE status IN ('new', 'paid', 'done')",
			second: "select id from orders where status in (1, 2, 3)",
		},
		{
			name:   "comments and escaped quotes",
			first:  "SELECT * FROM t WHERE name = 'o''brien' -- by name\nAND age = 7",
			second: "SELECT * FROM t WHERE name = 'x' /* note */ AND age = 12",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			shape1, hash1 := NormalizeQueryShape(tc.first)
			shape2, hash2 := NormalizeQueryShape(tc.second)
			if hash1 != hash2 {
				t.Fatalf("hashes differ: %q (%s) vs %q (%s)", shape1, hash1, shape2, hash2)
			}
			if shape1 != shape2 {
				t.Fatalf("shapes differ: %q vs %q", shape1, shape2)
			}
			if !validQueryHash(hash1) {
				t.Fatalf("hash = %q, want 32 lowercase hex chars", hash1)
			}
		})
	}
}

func TestNormalizeQueryShapeKeepsDifferentStatementsApart(t *testing.T) {
	_, users := NormalizeQueryShape("SELECT * FROM users WHERE id = 1")
	_, orders := NormalizeQueryShape("SELECT * FROM orders WHERE id = 1")
	if users == orders {
		t.Fatal("different tables must not share a fingerprint")
	}
	if validQueryHash("not a hash") || validQueryHash("") {
		t.Fatal("malformed hashes must be rejected before SQL")
	}
}

func TestNormalizeQueryShapeKeepsIdentifierDigits(t *testing.T) {
	shape, _ := NormalizeQueryShape("SELECT t2.id FROM table2 t2 WHERE t2.flag = 2")
	want := "select t2.id from table2 t2 where t2.flag=?"
	if shape != want {
		t.Fatalf("shape = %q, want %q", shape, want)
	}
}

func TestNormalizeQueryShapeTruncatesOnlyDisplayText(t *testing.T) {
	long := "SELECT "
	for i := 0; i < 200; i++ {
		long += "column_with_a_long_name, "
	}
	long += "id FROM very_long_table WHERE id = 17"
	shape, hash := NormalizeQueryShape(long)
	if len([]rune(shape)) > maxQueryShapeLen+1 {
		t.Fatalf("shape too long: %d", len([]rune(shape)))
	}
	if !strings.HasSuffix(shape, "…") {
		t.Fatalf("shape not truncated: %q", shape)
	}
	other := long[:len(long)-2] + "18"
	hash2 := func() string {
		_, h := NormalizeQueryShape(other)
		return h
	}()
	if hash != hash2 {
		t.Fatal("truncation must not change the fingerprint")
	}
}

func TestSpanCategoryOps(t *testing.T) {
	for _, op := range []string{"db", "DB", "db.sql.query", "sql.query", "database.query"} {
		if !IsDatabaseOp(op) {
			t.Errorf("IsDatabaseOp(%q) = false", op)
		}
	}
	for _, op := range []string{"cache", "http.client", "", "dbworker"} {
		if IsDatabaseOp(op) {
			t.Errorf("IsDatabaseOp(%q) = true", op)
		}
	}
	for _, op := range []string{"http", "http.client", "http.client.request", "grpc.client"} {
		if !IsOutgoingHTTPOp(op) {
			t.Errorf("IsOutgoingHTTPOp(%q) = false", op)
		}
	}
	for _, op := range []string{"http.server", "db", "cache"} {
		if IsOutgoingHTTPOp(op) {
			t.Errorf("IsOutgoingHTTPOp(%q) = true", op)
		}
	}
}

func TestSubtractIntervals(t *testing.T) {
	base := []timeInterval{{atMS(0), atMS(10)}, {atMS(20), atMS(30)}}
	covered := mergeIntervals([]timeInterval{{atMS(2), atMS(5)}, {atMS(4), atMS(7)}, {atMS(22), atMS(25)}})
	got := mergeIntervals(subtractIntervals(base, covered))
	if len(got) != 4 {
		t.Fatalf("intervals = %v, want 4 disjoint parts", got)
	}
	if total := intervalsMS(got); total != 12 {
		t.Fatalf("remaining = %v ms, want 12", total)
	}
}
