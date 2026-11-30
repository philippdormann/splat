package httpserver

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/philippdormann/splat/internal/events"
	"github.com/philippdormann/splat/internal/issues"
	"github.com/philippdormann/splat/internal/sentryprotocol"
)

// Sentry-style prefill for a forge issue: a backlink to the Splat issue and
// the latest occurrence's exceptions in a code block. forge.TruncateBody
// caps the finished body (footer included) at GitHub's size limit.
func issueDescription(publicURL string, issue *issues.Issue, event *events.Event) string {
	backlink := fmt.Sprintf("Tracked in Splat: %s/issues/%d", strings.TrimRight(publicURL, "/"), issue.ID)
	summary := ""
	if event != nil {
		summary = exceptionSummary(event)
	}
	if summary == "" {
		summary = exceptionLabel(issue.ExceptionType, issue.ExceptionValue)
		if summary == "" {
			summary = strings.TrimSpace(issue.Title)
		}
	}
	if summary == "" {
		return backlink
	}
	fence := "```"
	if strings.Contains(summary, "```") {
		fence = "````"
	}
	return backlink + "\n\nLatest event:\n" + fence + "text\n" + summary + "\n" + fence
}

// exceptionLabel joins an exception's type and value without leaving a
// dangling colon when only one of them was captured.
func exceptionLabel(typ, value string) string {
	parts := make([]string, 0, 2)
	if s := strings.TrimSpace(typ); s != "" {
		parts = append(parts, s)
	}
	if s := strings.TrimSpace(value); s != "" {
		parts = append(parts, s)
	}
	return strings.Join(parts, ": ")
}

// exceptionSummary renders the exception chain (type: value) followed by
// the deepest stacktrace's frames. StacktraceJSON is where ingestion stores
// the Sentry "exception" object, despite the column's historical name.
func exceptionSummary(e *events.Event) string {
	var values sentryprotocol.ExceptionValues
	if err := json.Unmarshal([]byte(e.StacktraceJSON), &values); err == nil && len(values.Values) > 0 {
		var b strings.Builder
		var frames []sentryprotocol.Frame
		for _, v := range values.Values {
			if label := exceptionLabel(v.Type, v.Value); label != "" {
				b.WriteString(label + "\n")
			}
			if v.Stacktrace != nil && len(v.Stacktrace.Frames) > len(frames) {
				frames = v.Stacktrace.Frames
			}
		}
		// Keep the frame dump bounded; truncation markers are added later
		// by forge.TruncateBody if the whole body still exceeds the limit.
		const maxFrames = 100
		if len(frames) > maxFrames {
			frames = frames[:maxFrames]
		}
		for _, f := range frames {
			name := f.Filename
			if name == "" {
				name = f.AbsPath
			}
			if name == "" {
				name = f.Module
			}
			where := ""
			if f.LineNo > 0 {
				where = fmt.Sprintf(":%d", f.LineNo)
			}
			fn := f.Function
			if fn != "" {
				fn = " in " + fn
			}
			fmt.Fprintf(&b, "  at %s%s%s\n", name, where, fn)
		}
		return strings.TrimSpace(b.String())
	}
	if label := exceptionLabel(e.ExceptionType, e.ExceptionValue); label != "" {
		return label
	}
	return strings.TrimSpace(e.Message)
}
