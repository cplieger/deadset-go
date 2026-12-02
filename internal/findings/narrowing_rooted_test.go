package findings

import (
	"slices"
	"testing"

	"github.com/cplieger/deadset-spec/v8/vocab"
)

// A configuration that roots anything of this analyzer's scheme, a pattern or an
// exact reference and whether or not it matches a declaration, opens the consumer
// set: no narrowing finding is reported, so the record naming Local's is dormant
// rather than in effect or stale, and every other kind reports as before. Without a
// root, or with an entry of another scheme only, the record is in effect. The stale
// record on Local names the narrowing finding beside it, withheld by the root where
// one is configured and by the first ignore entry otherwise.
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
		beside   string
		inEffect int
	}{
		{name: "no_configured_root", want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, beside: reportsDS1501 + ", withheld by an ignore entry", inEffect: 1},
		{name: "another_schemes_root", patterns: []string{"ts://src/a.ts#A"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, beside: reportsDS1501 + ", withheld by an ignore entry", inEffect: 1},
		{name: "a_pattern_root", patterns: []string{"go://example.com/rooted/internal/store#Re*"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, beside: reportsDS1501 + ", withheld by a configured root"},
		{name: "an_exact_root_matching_nothing", patterns: []string{"go://example.com/elsewhere#Gone"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, beside: reportsDS1501 + ", withheld by a configured root"},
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
			want := []staleAt{{path: "deadset-ignore.json", line: 10, mechanism: "ignore", message: staleLocal + tc.beside}}
			if got := staleOf(result.Stale); !slices.Equal(got, want) {
				t.Errorf("the stale suppressions under roots %v = %+v, want %+v", tc.patterns, got, want)
			}
			if result.InEffect != tc.inEffect {
				t.Errorf("the records in effect under roots %v = %d, want %d", tc.patterns, result.InEffect, tc.inEffect)
			}
		})
	}
}
