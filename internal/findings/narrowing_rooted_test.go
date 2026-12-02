package findings

import (
	"slices"
	"testing"

	"github.com/cplieger/deadset-spec/v8/vocab"
)

// A configuration that roots anything of this analyzer's scheme, a pattern or an
// exact reference and whether or not it matches a declaration, opens the consumer
// set: no narrowing finding is reported, every narrowing record is dormant whatever
// it matches (staleRooted), and every other kind reports as before. Without a root,
// or with an entry of another scheme only, one record is in effect and the others
// are stale (staleUnrooted). An entry with no scheme or a wildcard scheme is one the
// Go analysis reads, so it roots the run too.
// The stale records of narrowing-rooted.txtar. Without a root, every narrowing
// record but the one in effect is stale: a duplicate, one on a declaration that is
// gone, and one on each declaration that produces no narrowing finding. Under a
// root each is dormant, and only the DS1002 record on the live Local is stale.
var (
	staleUnrooted = []staleAt{
		{path: "internal/store/store.go", line: 6, mechanism: "inline", message: "inline directive for DS1501 on <symbol> matches no current finding"},
		{path: "deadset-ignore.json", line: 10, mechanism: "ignore", message: "ignore entry for DS1501 on <symbol> matches no current finding"},
		{path: "deadset-ignore.json", line: 16, mechanism: "ignore", message: "ignore entry for DS1501 on <symbol> matches no current finding"},
		{path: "deadset-ignore.json", line: 22, mechanism: "ignore", message: staleLocal + reportsDS1501 + ", withheld by an ignore entry"},
		{path: "deadset-baseline.json", line: 4, mechanism: "baseline", message: "baseline row for DS1501 on <symbol> matches no current finding"},
	}
	staleRooted = []staleAt{
		{path: "deadset-ignore.json", line: 22, mechanism: "ignore", message: staleLocal + reportsDS1501 + ", withheld by a configured root"},
	}
)

// The stale record on Local and the narrowing finding its message names beside it.
const (
	staleLocal    = "ignore entry for DS1002 on <symbol> matches no current finding"
	reportsDS1501 = ", and its declaration reports DS1501 at certain"
)

func TestAConfiguredRootWithholdsEveryNarrowingFinding(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		patterns []string
		want     []string
		stale    []staleAt
		inEffect int
	}{
		{name: "no_configured_root", want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleUnrooted, inEffect: 1},
		{name: "another_schemes_root", patterns: []string{"ts://src/a.ts#A"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleUnrooted, inEffect: 1},
		{name: "a_pattern_root", patterns: []string{"go://example.com/rooted/internal/store#Re*"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleRooted},
		{name: "a_root_with_no_scheme", patterns: []string{"example.com/elsewhere#Gone"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleRooted},
		{name: "a_root_with_a_wildcard_scheme", patterns: []string{"g?://example.com/elsewhere#Gone"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleRooted},
		{name: "an_exact_root_matching_nothing", patterns: []string{"go://example.com/elsewhere#Gone"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleRooted},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolved := applicationConfig()
			resolved.Roots.Patterns = tc.patterns
			result := computed(t, suppressed(t, "narrowing-rooted.txtar", resolved), packageEmitters())

			var got []string
			for i := range result.Findings {
				if f := &result.Findings[i]; f.Code != vocab.StaleSuppression && f.Code.Subject() == vocab.SubjectDeclaration {
					got = append(got, string(f.Code)+" "+f.Symbol.Ref)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("the findings under roots %v = %v, want %v", tc.patterns, got, tc.want)
			}
			if got := staleOf(result.Stale); !slices.Equal(got, tc.stale) {
				t.Errorf("the stale suppressions under roots %v = %+v, want %+v", tc.patterns, got, tc.stale)
			}
			if result.InEffect != tc.inEffect {
				t.Errorf("the records in effect under roots %v = %d, want %d", tc.patterns, result.InEffect, tc.inEffect)
			}
		})
	}
}

// A narrowing record a configured root holds dormant keeps nothing live: the dead
// function it names, and the helper only that function calls, are reported as with
// no record. Without a root the same record keeps both live and is stale. A record
// of another code keeps its declaration live and is in effect either way.
func TestARootHeldNarrowingRecordKeepsNothingLive(t *testing.T) {
	t.Parallel()
	const marks = "go://example.com/marks#"
	for _, tc := range []struct {
		name     string
		patterns []string
		want     []string
		stale    int
	}{
		{name: "no_configured_root", stale: 1},
		{name: "a_configured_root", patterns: []string{"go://example.com/elsewhere#Gone"}, want: []string{"DS1002 " + marks + "helper", "DS1002 " + marks + "unused"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolved := applicationConfig()
			resolved.Roots.Patterns = tc.patterns
			result := computed(t, suppressed(t, "narrowing-rooted-marks.txtar", resolved), packageEmitters())
			var got []string
			for i := range result.Findings {
				if f := &result.Findings[i]; f.Code != vocab.StaleSuppression && f.Code.Subject() == vocab.SubjectDeclaration {
					got = append(got, string(f.Code)+" "+f.Symbol.Ref)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("the findings under roots %v = %v, want %v", tc.patterns, got, tc.want)
			}
			if len(result.Stale) != tc.stale || result.InEffect != 1 {
				t.Errorf("under roots %v: %d stale and %d in effect, want %d stale and 1 in effect (the record on kept)",
					tc.patterns, len(result.Stale), result.InEffect, tc.stale)
			}
		})
	}
}
