package findings

import (
	"maps"
	"testing"
	"time"
)

// rootedInput is the input of an application fixture whose configuration roots
// patterns.
func rootedInput(t *testing.T, archive string, patterns ...string) *Input {
	t.Helper()

	resolved := applicationConfig()
	resolved.Roots.Patterns = patterns
	return inputOf(t, archive, resolved, Consumers{})
}

// A method whose result embeds its own generic type at a type built from its type
// parameter promotes itself at a deeper instance on every step, so a walk that
// followed each selection's instantiated signature would never end.
func TestRootWalkEndsOnAMethodThatGrowsItsReceiver(t *testing.T) {
	t.Parallel()
	const rooted = "go://example.com/app/internal/wire#E"
	in := rootedInput(t, "rootreach-growing-instance.txtar", rooted)

	done := make(chan *pass, 1)
	go func() { done <- mustPass(t, in) }()
	var a *pass
	select {
	case a = <-done:
	case <-time.After(30 * time.Second):
		t.Fatalf("newPass over a method that grows its receiver did not end within 30s")
	}
	if a.rootWalkStopped {
		t.Errorf("the walk from %s stopped on its budget, want it to end on its own", rooted)
	}
	for _, ref := range []string{rooted, rooted + ".M"} {
		if id := a.byRef[ref]; !a.rootReached[id] {
			t.Errorf("the walk from %s reached no %s, want it reached", rooted, ref)
		}
	}
}

// A walk that passes its budget stops and gives every exported declaration of the
// target outside reach, so the narrowing kinds report nothing rather than what an
// unfinished walk left out.
func TestRootWalkPastItsBudgetNarrowsNothing(t *testing.T) {
	const rooted = "go://example.com/app/internal/wire#Doc"
	tests := []struct {
		name   string
		budget int
		want   map[string]string
	}{
		{
			name:   "within_the_budget",
			budget: rootWalkBudget,
			want:   map[string]string{"go://example.com/app/internal/wire#Local": visibilityFile},
		},
		{
			name:   "past_the_budget",
			budget: 1,
			want:   map[string]string{},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			saved := rootWalkBudget
			rootWalkBudget = tc.budget
			t.Cleanup(func() { rootWalkBudget = saved })

			in := rootedInput(t, "rootreach-budget.txtar", rooted)
			a := mustPass(t, in)
			found, err := unnecessaryExport(a)
			if err != nil {
				t.Fatalf("UnnecessaryExport(rootreach-budget) = error %v, want the findings", err)
			}
			if got := narrowedTo(found); !maps.Equal(got, tc.want) {
				t.Errorf("UnnecessaryExport(rootreach-budget) under a budget of %d reported %v, want %v",
					tc.budget, got, tc.want)
			}
			if stopped := tc.budget == 1; a.rootWalkStopped != stopped {
				t.Errorf("the walk under a budget of %d stopped = %v, want %v", tc.budget, a.rootWalkStopped, stopped)
			}
		})
	}
}
