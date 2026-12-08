package sentryprotocol

import "strings"

// Culprit returns the short location label for an error event. An SDK can
// supply one explicitly; otherwise the transaction name is used, and if that
// is absent too, the location is derived from the in-app stack frame in the
// format customary for the event's platform.
func Culprit(e *Event) string {
	if e.Culprit != "" {
		return e.Culprit
	}
	if e.Transaction != "" {
		return e.Transaction
	}
	return generateCulprit(e)
}

// generateCulprit picks the deepest exception that carries a stack trace,
// then the innermost in-app frame. Frames that are not in-app still provide a
// fallback when nothing is marked as application code (some platforms never
// set the flag).
func generateCulprit(e *Event) string {
	var frames []Frame
	if e.Exception != nil {
		for _, exc := range e.Exception.Values {
			if exc.Stacktrace != nil && len(exc.Stacktrace.Frames) > 0 {
				frames = exc.Stacktrace.Frames
			}
		}
	}

	var fallback string
	for i := len(frames) - 1; i >= 0; i-- {
		f := frames[i]
		culprit := frameCulprit(f, e.Platform)
		if culprit == "" {
			continue
		}
		if f.InApp {
			return culprit
		}
		if fallback == "" {
			fallback = culprit
		}
	}
	return fallback
}

func frameCulprit(f Frame, platform string) string {
	// A frame may carry its own platform when an event mixes runtimes.
	if f.Platform != "" {
		platform = f.Platform
	}
	platform = strings.ToLower(platform)

	function := f.Function
	if function == "" {
		function = "?"
	}

	// Native and Apple frames are already fully qualified symbol names.
	if platform == "objc" || platform == "cocoa" || platform == "native" || strings.HasPrefix(platform, "native-") {
		return function
	}

	fileloc := f.Module
	if fileloc == "" {
		fileloc = f.Filename
	}
	if fileloc == "" {
		return ""
	}

	// Web runtimes put the function first and the file in parentheses.
	if platform == "javascript" || platform == "node" || strings.HasPrefix(platform, "javascript-") || strings.HasPrefix(platform, "node-") {
		return function + "(" + fileloc + ")"
	}
	return fileloc + " in " + function
}
