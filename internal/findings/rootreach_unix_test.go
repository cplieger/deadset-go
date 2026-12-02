//go:build unix

package findings

import (
	"testing"
	"time"

	"github.com/cplieger/deadset-go/v2/internal/testsupport/deadline"
)

// rootWalkLimit is how long a walk from the configured roots of a small fixture may
// take before its test fails as a walk that does not end; the fixtures load in
// seconds.
const rootWalkLimit = 2 * time.Minute

// A method whose result embeds its own generic type at a type built from its type
// parameter gives a deeper instance at every step, so a walk that followed each
// selection's instantiated signature would never end. The test runs in a process of
// its own, killed at its limit.
func TestRootWalkEndsOnAMethodThatGrowsItsReceiver(t *testing.T) {
	deadline.Parallel(t)
	deadline.Row(t, rootWalkLimit, "the walk from a root whose method grows its receiver never ends", func(t *testing.T) {
		const rooted = "go://example.com/app/internal/wire#E"
		a, err := newPass(rootedInput(t, "rootreach-growing-instance.txtar", rooted))
		if err != nil {
			t.Fatalf("newPass(rootreach-growing-instance) = error %v, want the pass", err)
		}
		if a.rootWalkStopped != 0 {
			t.Errorf("the walk from %s stopped on its budget, want it to end on its own", rooted)
		}
		for _, ref := range []string{rooted, rooted + ".M"} {
			if !a.rootReached[a.byRef[ref]] {
				t.Errorf("the walk from %s reached no %s, want it reached", rooted, ref)
			}
		}
	})
}

// A generic type that embeds a pointer to itself at a slice of its type parameter
// embeds a deeper instance at every level, so building its method set never ends.
// The walk reads the declared methods of each type instead and ends.
func TestRootWalkEndsOnAnEmbeddingThatGrows(t *testing.T) {
	deadline.Parallel(t)
	deadline.Row(t, rootWalkLimit, "the walk from a root whose embedding grows never ends", func(t *testing.T) {
		const rooted = "go://example.com/app/internal/wire#R"
		a, err := newPass(rootedInput(t, "rootreach-growing-embedding.txtar", rooted))
		if err != nil {
			t.Fatalf("newPass(rootreach-growing-embedding) = error %v, want the pass", err)
		}
		if a.rootWalkStopped != 0 {
			t.Errorf("the walk from %s stopped on its budget, want it to end on its own", rooted)
		}
		if field := rooted + ".N"; !a.rootReached[a.byRef[field]] {
			t.Errorf("the walk from %s reached no %s, want it reached", rooted, field)
		}
	})
}
