package issues

import (
	"sort"
	"strconv"
	"strings"
	"time"
)

// releaseVersion is a semver-like package@version identifier. Releases in
// this form can be ordered by their version numbers instead of by when they
// were first seen.
type releaseVersion struct {
	pkg                 string
	major, minor, patch int
}

// parseReleaseVersion accepts "package@1", "package@1.2" and
// "package@1.2.3" (an optional "v" prefix and a prerelease/build suffix are
// ignored). It rejects anything else so opaque operator strings keep their
// registration order.
func parseReleaseVersion(release string) (releaseVersion, bool) {
	pkg, version, ok := strings.Cut(release, "@")
	if !ok || pkg == "" || version == "" {
		return releaseVersion{}, false
	}
	version = strings.TrimPrefix(version, "v")
	if i := strings.IndexAny(version, "-+"); i >= 0 {
		version = version[:i]
	}
	parts := strings.Split(version, ".")
	if len(parts) == 0 || len(parts) > 3 {
		return releaseVersion{}, false
	}
	var nums [3]int
	for i, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 {
			return releaseVersion{}, false
		}
		nums[i] = n
	}
	return releaseVersion{pkg: pkg, major: nums[0], minor: nums[1], patch: nums[2]}, true
}

// compareReleaseVersions orders two package@version identifiers of the same
// package. ok is false when either is opaque or the package names differ,
// which leaves ordering to registration order.
func compareReleaseVersions(a, b string) (cmp int, ok bool) {
	av, aok := parseReleaseVersion(a)
	bv, bok := parseReleaseVersion(b)
	if !aok || !bok || av.pkg != bv.pkg {
		return 0, false
	}
	for _, pair := range [][2]int{{av.major, bv.major}, {av.minor, bv.minor}, {av.patch, bv.patch}} {
		if pair[0] < pair[1] {
			return -1, true
		}
		if pair[0] > pair[1] {
			return 1, true
		}
	}
	return 0, true
}

// releaseOrder knows when a project's releases were first seen and whether
// its recent releases use package@version identifiers.
type releaseOrder struct {
	firstSeen map[string]time.Time
	semver    bool
}

// loadReleaseOrder builds the ordering for a project from the releases
// registry, which records when each release was first ingested.
func (s *Store) loadReleaseOrder(projectID int64) (releaseOrder, error) {
	rows, err := s.db.Query(`SELECT release, first_seen FROM releases WHERE project_id = ?`, projectID)
	if err != nil {
		return releaseOrder{}, err
	}
	defer rows.Close()

	type entry struct {
		release string
		first   time.Time
	}
	var entries []entry
	for rows.Next() {
		var release, first string
		if err := rows.Scan(&release, &first); err != nil {
			return releaseOrder{}, err
		}
		ts, err := time.Parse(time.RFC3339Nano, first)
		if err != nil {
			continue
		}
		entries = append(entries, entry{release: release, first: ts})
	}
	if err := rows.Err(); err != nil {
		return releaseOrder{}, err
	}

	order := releaseOrder{firstSeen: make(map[string]time.Time, len(entries))}
	for _, e := range entries {
		order.firstSeen[e.release] = e.first
	}
	// Recent releases decide the comparison mode: once a majority of the
	// last few use package@version, semantic versions take precedence over
	// first-seen order (a staggered rollout can register releases late).
	sort.Slice(entries, func(i, j int) bool { return entries[i].first.After(entries[j].first) })
	n := len(entries)
	if n > 5 {
		n = 5
	}
	versioned := 0
	for _, e := range entries[:n] {
		if _, ok := parseReleaseVersion(e.release); ok {
			versioned++
		}
	}
	order.semver = versioned > n/2
	return order, nil
}

// after reports whether incoming is later than pinned. A release with no
// recorded first-seen time is treated as occurring at seenAt (the current
// event), so a newly registered release counts as newer. An unrecognised
// pin stays unknown and never reopens: the safe direction for a staggered
// rollout is to keep a fixed issue resolved.
func (o releaseOrder) after(pinned, incoming string, seenAt time.Time) bool {
	if pinned == "" || incoming == "" || pinned == incoming {
		return false
	}
	if o.semver {
		if cmp, ok := compareReleaseVersions(pinned, incoming); ok {
			return cmp < 0
		}
	}
	pinFirst, pinKnown := o.firstSeen[pinned]
	inFirst, inKnown := o.firstSeen[incoming]
	if !pinKnown {
		return false
	}
	if !inKnown {
		inFirst = seenAt
	}
	return inFirst.After(pinFirst)
}
