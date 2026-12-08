package sentryprotocol

import "testing"

func frameCulpritEvent(platform string, frames ...Frame) *Event {
	return &Event{
		Platform: platform,
		Exception: &ExceptionValues{Values: []ExceptionValue{{
			Type: "Error", Stacktrace: &Stacktrace{Frames: frames},
		}}},
	}
}

func TestCulpritPrecedence(t *testing.T) {
	frame := Frame{Module: "app.views", Function: "profile_view", InApp: true}

	t.Run("SDK value wins", func(t *testing.T) {
		e := frameCulpritEvent("python", frame)
		e.Culprit = "sdk.provided"
		e.Transaction = "GET /profile/"
		if got := Culprit(e); got != "sdk.provided" {
			t.Fatalf("culprit = %q", got)
		}
	})

	t.Run("transaction wins over stack trace", func(t *testing.T) {
		e := frameCulpritEvent("python", frame)
		e.Transaction = "GET /profile/"
		if got := Culprit(e); got != "GET /profile/" {
			t.Fatalf("culprit = %q", got)
		}
	})

	t.Run("stack trace is the last resort", func(t *testing.T) {
		e := frameCulpritEvent("python", frame)
		if got := Culprit(e); got != "app.views in profile_view" {
			t.Fatalf("culprit = %q", got)
		}
	})

	t.Run("no location at all", func(t *testing.T) {
		if got := Culprit(&Event{}); got != "" {
			t.Fatalf("culprit = %q", got)
		}
	})
}

func TestCulpritFormatsByPlatform(t *testing.T) {
	frame := Frame{Module: "app.views", Filename: "app/views.py", Function: "it_failed", InApp: true}
	webFrame := Frame{Filename: "foo/baz.js", Function: "fooBar", InApp: true}
	nativeFrame := Frame{Filename: "foo/baz.c", Function: "-[CRLCrashAsyncSafeThread crash]", InApp: true}

	tests := []struct {
		name     string
		platform string
		frame    Frame
		want     string
	}{
		{"python", "python", frame, "app.views in it_failed"},
		{"python framework id", "python-django", frame, "app.views in it_failed"},
		{"java", "java", frame, "app.views in it_failed"},
		{"go", "go", frame, "app.views in it_failed"},
		{"php", "php", frame, "app.views in it_failed"},
		{"ruby", "ruby", frame, "app.views in it_failed"},
		{"dotnet", "dotnet", frame, "app.views in it_failed"},
		{"unknown platform", "other", frame, "app.views in it_failed"},
		{"javascript", "javascript", webFrame, "fooBar(foo/baz.js)"},
		{"javascript framework id", "javascript-nextjs", webFrame, "fooBar(foo/baz.js)"},
		{"node", "node", webFrame, "fooBar(foo/baz.js)"},
		{"node framework id", "node-express", webFrame, "fooBar(foo/baz.js)"},
		{"cocoa", "cocoa", nativeFrame, "-[CRLCrashAsyncSafeThread crash]"},
		{"objc", "objc", nativeFrame, "-[CRLCrashAsyncSafeThread crash]"},
		{"native", "native", nativeFrame, "-[CRLCrashAsyncSafeThread crash]"},
		{"native framework id", "native-qt", nativeFrame, "-[CRLCrashAsyncSafeThread crash]"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Culprit(frameCulpritEvent(tt.platform, tt.frame)); got != tt.want {
				t.Fatalf("culprit = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestCulpritFrameSelection(t *testing.T) {
	t.Run("innermost in-app frame wins", func(t *testing.T) {
		e := frameCulpritEvent("python",
			Frame{Module: "app.views", Function: "outer", InApp: true},
			Frame{Module: "django.core", Function: "dispatch", InApp: false},
			Frame{Module: "app.api", Function: "inner", InApp: true},
		)
		if got := Culprit(e); got != "app.api in inner" {
			t.Fatalf("culprit = %q", got)
		}
	})

	t.Run("non-app frames provide a fallback", func(t *testing.T) {
		e := frameCulpritEvent("python",
			Frame{Module: "lib.old", Function: "first", InApp: false},
			Frame{Module: "lib.http", Function: "second", InApp: false},
		)
		if got := Culprit(e); got != "lib.http in second" {
			t.Fatalf("culprit = %q", got)
		}
	})

	t.Run("empty locations are skipped", func(t *testing.T) {
		e := frameCulpritEvent("python",
			Frame{Module: "app.views", Function: "real", InApp: true},
			Frame{Function: "no_file", InApp: true},
		)
		if got := Culprit(e); got != "app.views in real" {
			t.Fatalf("culprit = %q", got)
		}
	})

	t.Run("missing function is shown explicitly", func(t *testing.T) {
		e := frameCulpritEvent("javascript", Frame{Filename: "bundle.js", InApp: true})
		if got := Culprit(e); got != "?(bundle.js)" {
			t.Fatalf("culprit = %q", got)
		}
		e = frameCulpritEvent("native", Frame{Filename: "lib.dylib", InApp: true})
		if got := Culprit(e); got != "?" {
			t.Fatalf("culprit = %q", got)
		}
	})

	t.Run("frame platform overrides event platform", func(t *testing.T) {
		e := frameCulpritEvent("python", Frame{Filename: "bundle.js", Function: "handler", Platform: "javascript", InApp: true})
		if got := Culprit(e); got != "handler(bundle.js)" {
			t.Fatalf("culprit = %q", got)
		}
	})

	t.Run("last exception with frames is used", func(t *testing.T) {
		e := frameCulpritEvent("python", Frame{Module: "app.views", Function: "outer", InApp: true})
		e.Exception.Values = append(e.Exception.Values, ExceptionValue{Type: "ValueError"})
		if got := Culprit(e); got != "app.views in outer" {
			t.Fatalf("culprit = %q", got)
		}
		e.Exception.Values = append(e.Exception.Values, ExceptionValue{
			Type: "KeyError", Stacktrace: &Stacktrace{Frames: []Frame{
				{Module: "app.auth", Function: "login", InApp: true},
			}},
		})
		if got := Culprit(e); got != "app.auth in login" {
			t.Fatalf("culprit = %q", got)
		}
	})
}

func TestParseEventCulprit(t *testing.T) {
	e, err := ParseEventPayload([]byte(`{"culprit":"app.views in profile_view","transaction":"GET /profile/"}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if e.Culprit != "app.views in profile_view" {
		t.Fatalf("culprit = %q", e.Culprit)
	}
	if got := Culprit(e); got != e.Culprit {
		t.Fatalf("derived culprit = %q", got)
	}
}
