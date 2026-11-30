package httpserver

import (
	"strings"
	"testing"

	"github.com/philippdormann/splat/internal/events"
	"github.com/philippdormann/splat/internal/issues"
)

func TestIssueDescription(t *testing.T) {
	issue := &issues.Issue{ID: 42, ExceptionType: "ValueError", ExceptionValue: "bad input"}
	got := issueDescription("https://splat.example/", issue, nil)
	for _, want := range []string{
		"Tracked in Splat: https://splat.example/issues/42",
		"```text", "ValueError: bad input", "```",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("description %q missing %q", got, want)
		}
	}

	event := &events.Event{StacktraceJSON: `{"values":[
		{"type":"Outer","value":"wrapped"},
		{"type":"ValueError","value":"bad input","stacktrace":{"frames":[
			{"filename":"app/views.py","function":"buy","lineno":17}
		]}}
	]}`}
	got = issueDescription("http://localhost:8080", issue, event)
	for _, want := range []string{"Outer: wrapped", "ValueError: bad input", "at app/views.py:17 in buy"} {
		if !strings.Contains(got, want) {
			t.Fatalf("description %q missing %q", got, want)
		}
	}
	if strings.Count(got, "```") != 2 {
		t.Fatalf("expected one balanced code fence, got %q", got)
	}
}

func TestIssueDescriptionEscapesBackticks(t *testing.T) {
	issue := &issues.Issue{ID: 1}
	event := &events.Event{StacktraceJSON: "{\"values\":[{\"type\":\"X\",\"value\":\"a ``` fence\"}]}"}
	got := issueDescription("u", issue, event)
	if !strings.Contains(got, "````text") || strings.Count(got, "````") != 2 {
		t.Fatalf("fence not widened: %q", got)
	}
}

func TestIssueDescriptionBacklinkOnly(t *testing.T) {
	issue := &issues.Issue{ID: 7}
	if got := issueDescription("u", issue, nil); got != "Tracked in Splat: u/issues/7" {
		t.Fatalf("got %q", got)
	}
}
