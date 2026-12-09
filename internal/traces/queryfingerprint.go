package traces

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"

	"github.com/philippdormann/splat/internal/strutil"
)

// Query shapes are computed once at ingestion and stored on the span, so
// ranking a window never has to read and normalize every span in it.
// Literal values (quoted strings and numbers) become placeholders, which
// makes two executions of the same statement share one fingerprint.
const maxQueryShapeLen = 500

var (
	lineCommentRe   = regexp.MustCompile(`--[^\n]*`)
	blockCommentRe  = regexp.MustCompile(`(?s)/\*.*?\*/`)
	inListRe        = regexp.MustCompile(`(?i)\bIN\s*\(\s*\?(?:\s*,\s*\?)+\s*\)`)
	operatorSpaceRe = regexp.MustCompile(`\s*([=<>+\-*/(),;])\s*`)
	validHashChars  = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

// IsDatabaseOp reports whether a span carries a database statement in its
// description. Only these spans get a fingerprint and a rollup row.
func IsDatabaseOp(op string) bool {
	op = strings.ToLower(strings.TrimSpace(op))
	return op == "db" || op == "sql" || strings.HasPrefix(op, "db.") ||
		strings.HasPrefix(op, "database") || strings.HasPrefix(op, "sql.")
}

// IsOutgoingHTTPOp reports whether a span is a call out to another service.
// Server-side transaction roots use http.server and must not count as time
// spent waiting on a dependency.
func IsOutgoingHTTPOp(op string) bool {
	op = strings.ToLower(strings.TrimSpace(op))
	return op == "http" || op == "http.client" || strings.HasPrefix(op, "http.client.") ||
		strings.HasPrefix(op, "http.request") || strings.HasPrefix(op, "grpc.client")
}

// NormalizeQueryShape returns the literal-free statement and its stable
// fingerprint. The fingerprint is derived from the full normalized statement;
// only the text kept for display is truncated.
func NormalizeQueryShape(description string) (shape, hash string) {
	s := replaceQuotedLiterals(description, '\'')
	s = blockCommentRe.ReplaceAllString(s, " ")
	s = lineCommentRe.ReplaceAllString(s, " ")
	s = replaceNumbers(s)
	s = inListRe.ReplaceAllString(s, "IN (?)")
	s = strings.ToLower(strings.Join(strings.Fields(s), " "))
	// Spacing around operators is cosmetic; drop it before hashing so
	// differently formatted copies of a statement share one shape.
	s = operatorSpaceRe.ReplaceAllString(s, "$1")
	sum := sha256.Sum256([]byte(s))
	hash = hex.EncodeToString(sum[:16])
	runes := []rune(s)
	if len(runes) > maxQueryShapeLen {
		s = string(runes[:maxQueryShapeLen]) + "…"
	}
	return s, hash
}

// replaceQuotedLiterals collapses single-quoted SQL string literals to a
// placeholder. Doubled quotes and backslash escapes stay inside the literal.
func replaceQuotedLiterals(s string, quote byte) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		if s[i] != quote {
			b.WriteByte(s[i])
			continue
		}
		b.WriteByte('?')
		i++
		for i < len(s) {
			if s[i] == '\\' && i+1 < len(s) {
				i += 2
				continue
			}
			if s[i] == quote {
				if i+1 < len(s) && s[i+1] == quote {
					i += 2
					continue
				}
				break
			}
			i++
		}
	}
	return b.String()
}

func isIdentByte(c byte) bool {
	return strutil.IsDigit(c) || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

// replaceNumbers turns numeric literals into placeholders while leaving
// digits inside identifiers (users2, t1) alone.
func replaceNumbers(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !strutil.IsDigit(c) || (i > 0 && isIdentByte(s[i-1])) {
			b.WriteByte(c)
			continue
		}
		j := i
		if c == '0' && j+1 < len(s) && (s[j+1] == 'x' || s[j+1] == 'X') {
			j += 2
			for j < len(s) && (strutil.IsDigit(s[j]) || (s[j] >= 'a' && s[j] <= 'f') || (s[j] >= 'A' && s[j] <= 'F')) {
				j++
			}
		} else {
			for j < len(s) && strutil.IsDigit(s[j]) {
				j++
			}
			if j < len(s) && s[j] == '.' {
				j++
				for j < len(s) && strutil.IsDigit(s[j]) {
					j++
				}
			}
			if j < len(s) && (s[j] == 'e' || s[j] == 'E') {
				k := j + 1
				if k < len(s) && (s[k] == '+' || s[k] == '-') {
					k++
				}
				if k < len(s) && strutil.IsDigit(s[k]) {
					j = k
					for j < len(s) && strutil.IsDigit(s[j]) {
						j++
					}
				}
			}
		}
		if j < len(s) && isIdentByte(s[j]) {
			b.WriteString(s[i:j])
			i = j - 1
			continue
		}
		b.WriteByte('?')
		i = j - 1
	}
	return b.String()
}

// validQueryHash rejects arbitrary path input before it reaches SQL. Hashes
// are always 32 lowercase hex characters from NormalizeQueryShape.
func validQueryHash(hash string) bool { return validHashChars.MatchString(hash) }
