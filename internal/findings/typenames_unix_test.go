//go:build unix

package findings

import (
	"testing"
	"time"

	"github.com/cplieger/deadset-go/v2/internal/testsupport/deadline"
)

// carrierLimit is how long the passes over a 24-level alias ladder may take: they
// take well under a second each, and a walk that followed every path takes a minute
// or more per pass.
const carrierLimit = time.Minute

// The carriers of a package whose aliases each name the one below twice, by value
// or through pointers, are read in time linear in the ladder, with a configured
// root and without one: the carrier pass runs before the narrowing gate. The test
// runs in a process of its own, killed at its limit.
func TestTheCarrierPassEndsOnAnAliasLadder(t *testing.T) {
	deadline.Parallel(t)
	deadline.Row(t, carrierLimit, "the carrier pass over an alias ladder never ends", func(t *testing.T) {
		for _, archive := range []string{"carrier-ladder-value.txtar", "carrier-ladder-pointer.txtar"} {
			for _, patterns := range [][]string{nil, {"go://example.com/ladder/ladder#Top"}} {
				resolved := applicationConfig()
				resolved.Roots.Patterns = patterns
				if _, err := newPass(inputOf(t, archive, resolved, Consumers{})); err != nil {
					t.Fatalf("newPass(%s, roots %v) = error %v, want the pass", archive, patterns, err)
				}
			}
		}
	})
}
