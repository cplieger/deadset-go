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
// root, or with an entry of another scheme only, the record is in effect.
func TestAConfiguredRootWithholdsEveryNarrowingFinding(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		patterns []string
		want     []string
		inEffect int
	}{
		{name: "no_configured_root", want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, inEffect: 1},
		{name: "another_schemes_root", patterns: []string{"ts://src/a.ts#A"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, inEffect: 1},
		{name: "a_pattern_root", patterns: []string{"go://example.com/rooted/internal/store#Re*"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}},
		{name: "an_exact_root_matching_nothing", patterns: []string{"go://example.com/elsewhere#Gone"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}},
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
			if len(result.Stale) != 0 {
				t.Errorf("the stale suppressions under roots %v = %v, want none", tc.patterns, staleOf(result.Stale))
			}
			if result.InEffect != tc.inEffect {
				t.Errorf("the records in effect under roots %v = %d, want %d", tc.patterns, result.InEffect, tc.inEffect)
			}
		})
	}
}
