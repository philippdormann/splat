package issues

import (
	"testing"
	"time"
)

func TestParseReleaseVersion(t *testing.T) {
	cases := []struct {
		release string
		want    releaseVersion
		ok      bool
	}{
		{"app@1.2.3", releaseVersion{pkg: "app", major: 1, minor: 2, patch: 3}, true},
		{"app@v2", releaseVersion{pkg: "app", major: 2}, true},
		{"app@1.4-beta.1", releaseVersion{pkg: "app", major: 1, minor: 4}, true},
		{"other@1.2.3", releaseVersion{pkg: "other", major: 1, minor: 2, patch: 3}, true},
		{"1.2.3", releaseVersion{}, false},
		{"app@", releaseVersion{}, false},
		{"app@1.2.3.4", releaseVersion{}, false},
		{"app@x.y", releaseVersion{}, false},
		{"app@-1", releaseVersion{}, false},
	}
	for _, tc := range cases {
		got, ok := parseReleaseVersion(tc.release)
		if ok != tc.ok || got != tc.want {
			t.Errorf("parseReleaseVersion(%q) = %+v, %v; want %+v, %v", tc.release, got, ok, tc.want, tc.ok)
		}
	}
}

func TestCompareReleaseVersions(t *testing.T) {
	cases := []struct {
		a, b string
		cmp  int
		ok   bool
	}{
		{"app@1.2.3", "app@1.2.4", -1, true},
		{"app@2.0.0", "app@1.99.99", 1, true},
		{"app@1.2", "app@1.2.0", 0, true},
		{"app@10.0.0", "app@9.9.9", 1, true},
		{"app@1.2.3", "other@1.2.3", 0, false},
		{"app@1.2.3", "1.2.4", 0, false},
	}
	for _, tc := range cases {
		cmp, ok := compareReleaseVersions(tc.a, tc.b)
		if cmp != tc.cmp || ok != tc.ok {
			t.Errorf("compareReleaseVersions(%q, %q) = %d, %v; want %d, %v", tc.a, tc.b, cmp, ok, tc.cmp, tc.ok)
		}
	}
}

func TestReleaseOrderAfterSemver(t *testing.T) {
	order := releaseOrder{semver: true}
	now := time.Now()
	cases := []struct {
		pinned, incoming string
		want             bool
	}{
		{"app@2.0.0", "app@1.9.9", false}, // staggered rollout: older build
		{"app@2.0.0", "app@2.0.0", false}, // same release
		{"app@2.0.0", "app@2.0.1", true},  // regression in the fix release line
		{"app@2.0.0", "app@3.0.0", true},
		{"app@2.0.0", "", false}, // no release never reopens
		{"", "app@3.0.0", false}, // no pin
	}
	for _, tc := range cases {
		if got := order.after(tc.pinned, tc.incoming, now); got != tc.want {
			t.Errorf("after(%q, %q) = %v; want %v", tc.pinned, tc.incoming, got, tc.want)
		}
	}
}

func TestReleaseOrderAfterRegistration(t *testing.T) {
	base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	order := releaseOrder{firstSeen: map[string]time.Time{
		"build-a": base,
		"build-b": base.Add(time.Hour),
		"build-c": base.Add(2 * time.Hour),
	}}
	cases := []struct {
		pinned, incoming string
		seenAt           time.Time
		want             bool
	}{
		{"build-b", "build-a", base.Add(3 * time.Hour), false},
		{"build-b", "build-c", base.Add(3 * time.Hour), true},
		{"build-b", "brand-new", base.Add(3 * time.Hour), true},
		{"build-b", "brand-new", base.Add(30 * time.Minute), false}, // backdated event
		{"unknown", "build-c", base.Add(3 * time.Hour), false},
		{"build-b", "", base.Add(3 * time.Hour), false},
	}
	for _, tc := range cases {
		if got := order.after(tc.pinned, tc.incoming, tc.seenAt); got != tc.want {
			t.Errorf("after(%q, %q, %v) = %v; want %v", tc.pinned, tc.incoming, tc.seenAt, got, tc.want)
		}
	}
}
