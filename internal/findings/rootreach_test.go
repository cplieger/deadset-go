package findings

import (
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/liveness"
	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-go/v2/internal/suppress"
	core "github.com/cplieger/deadset-spec/v8/suppress"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// rootedInput is the input of an application fixture whose configuration roots
// patterns.
func rootedInput(t *testing.T, archive string, patterns ...string) *Input {
	t.Helper()

	resolved := applicationConfig()
	resolved.Roots.Patterns = patterns
	return inputOf(t, archive, resolved, Consumers{})
}

// withBudget runs the rest of t with rootWalkBudget at budget. A test that sets it
// runs alone: the budget is the package's.
func withBudget(t *testing.T, budget int) {
	t.Helper()

	saved := rootWalkBudget
	rootWalkBudget = budget
	t.Cleanup(func() { rootWalkBudget = saved })
}

// A walk that passes its budget stops at once: the methods of a type it reaches
// after the budget trips are not reached, though the type was the root's.
func TestRootWalkPastItsBudgetReachesNothingMore(t *testing.T) {
	const (
		rooted = "go://example.com/app/internal/wire#Outer"
		probe  = "go://example.com/app/internal/wire#Inner.Probe"
	)
	tests := []struct {
		name    string
		budget  int
		stopped bool
		reached bool
	}{
		{name: "within_the_budget", budget: rootWalkBudget, reached: true},
		{name: "past_the_budget", budget: 1, stopped: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			withBudget(t, tc.budget)
			a := mustPass(t, rootedInput(t, "rootreach-probe.txtar", rooted))
			if stopped := a.rootWalkStopped.Has(0); stopped != tc.stopped {
				t.Errorf("the walk from %s under a budget of %d stopped = %v, want %v", rooted, tc.budget, stopped, tc.stopped)
			}
			if reached := a.rootReached[a.byRef[probe]]; reached != tc.reached {
				t.Errorf("the walk from %s under a budget of %d reached %s = %v, want %v",
					rooted, tc.budget, probe, reached, tc.reached)
			}
		})
	}
}

// A type a dependency declares leads back into the target where the dependency
// imports a package of the target: code holding a root's value of that type can
// select the target type the dependency's field or alias names, and call its
// methods. A type the roots do not reach stays unreached.
func TestRootWalkFollowsAnOutsideTypeBackIntoTheTarget(t *testing.T) {
	t.Parallel()
	const (
		api   = "go://example.com/target/api#"
		model = "go://example.com/target/model#"
	)
	resolved := applicationConfig()
	resolved.Roots.Patterns = []string{api + "Open", api + "Peek"}
	in := inputOfDir(t, filepath.Join(extract(t, "rootreach-outside.txtar"), "target"), resolved, Consumers{})
	a := mustPass(t, in)
	for ref, want := range map[string]bool{
		model + "Payload.WireTag": true,
		model + "Mirror.WireTag":  true,
		model + "Extra.WireTag":   false,
	} {
		if got := a.rootReached[a.byRef[ref]]; got != want {
			t.Errorf("the walk from Open and Peek reached %s = %v, want %v", ref, got, want)
		}
	}
}

// rootedSuppressed is the input of a library fixture whose consumer set is complete,
// analyzed under configurations, whose configuration roots patterns and whose
// ignore file the run reads.
func rootedSuppressed(t *testing.T, archive string, configurations []load.Configuration, patterns ...string) *Input {
	t.Helper()

	resolved := libraryConfig()
	resolved.Roots.Patterns = patterns
	dir := extract(t, archive)
	in := inputOfDir(t, dir, resolved, Consumers{Complete: true}, configurations...)
	entries, refused, err := suppress.IgnoreFile(filepath.Join(dir, core.IgnoreFileName), in.Per.(configs)[0].Symbols)
	if err != nil || len(refused) > 0 {
		t.Fatalf("Setup: suppress.IgnoreFile(%s) = %v, %v", archive, refused, err)
	}
	in.Marks = entries
	swept, unmarked := liveness.Of(in.Merged).Sweeps(&liveness.SweepPolicy{
		Exempt: in.Exempt,
		Marked: suppress.Marked(in.Marks),
		Mode:   facts.Mode{Production: true},
	})
	in.Sweep, in.Unmarked = &swept, unmarked
	return in
}

// A walk that passes its budget in one configuration withholds every narrowing
// finding, of both kinds, about a declaration that configuration declares, and
// leaves a record naming one of them dormant rather than stale. A declaration only
// another configuration declares is reported as before.
func TestRootWalkPastItsBudgetWithholdsTheNarrowingFindingsOfItsConfiguration(t *testing.T) {
	const (
		api      = "go://example.com/budget/api#"
		rooted   = api + "Rooted"
		shared   = api + "Shared"
		winLocal = api + "WinLocal"
	)
	configurations := []load.Configuration{
		{ID: "linux-amd64", OS: "linux", Arch: "amd64"},
		{ID: "windows-amd64", OS: "windows", Arch: "amd64"},
	}
	tests := []struct {
		name       string
		budget     int
		want       []string
		inEffect   int
		unfinished []int
	}{
		{
			name:     "within_the_budget",
			budget:   rootWalkBudget,
			want:     []string{string(vocab.UnnecessaryExport) + " " + winLocal, string(vocab.UnnecessaryExposure) + " " + shared},
			inEffect: 1,
		},
		{
			name:       "past_the_budget_in_the_linux_configuration",
			budget:     1,
			want:       []string{string(vocab.UnnecessaryExport) + " " + winLocal},
			unfinished: []int{0},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			withBudget(t, tc.budget)
			in := rootedSuppressed(t, "rootreach-budget.txtar", configurations, rooted)
			result := computed(t, in, packageEmitters())

			var got []string
			for i := range result.Findings {
				if f := &result.Findings[i]; f.Code == vocab.UnnecessaryExport || f.Code == vocab.UnnecessaryExposure {
					got = append(got, string(f.Code)+" "+f.Symbol.Ref)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("the narrowing findings under a budget of %d = %v, want %v", tc.budget, got, tc.want)
			}
			if len(result.Stale) != 0 {
				t.Errorf("the stale suppressions under a budget of %d = %v, want none: the record is %s",
					tc.budget, staleOf(result.Stale), map[bool]string{true: "dormant", false: "in effect"}[tc.budget == 1])
			}
			if result.InEffect != tc.inEffect {
				t.Errorf("the records in effect under a budget of %d = %d, want %d", tc.budget, result.InEffect, tc.inEffect)
			}
			if !slices.Equal(result.Unfinished, tc.unfinished) {
				t.Errorf("the unfinished configurations under a budget of %d = %v, want %v",
					tc.budget, result.Unfinished, tc.unfinished)
			}
		})
	}
}
