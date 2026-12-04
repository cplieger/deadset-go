package findings

import (
	"slices"

	"github.com/cplieger/deadset-spec/v8/vocab"
)

// classify gives one finding its reachability class and its own confidence: the
// class capped by the kind's max_class, then lowered to possible where production
// code only tests use is its subject ([pass.capTestUsed]). The component cap is
// [pass.cohere]'s, once every finding of the pass is classified.
func (in *pass) classify(found *Finding, d *draft, row *vocab.Kind) {
	found.Class = vocab.Certain
	if !found.local && shapeOf(found.Symbol.Kind) == shapeDeclaration {
		found.Class = in.classOf(found.id)
		if d.unseen {
			found.Class = lower(found.Class, vocab.Possible)
		}
	}
	in.capNameLiteral(found)
	in.capFilled(found)
	found.Confidence = lower(found.Class, row.MaxClass)
	found.shared = found.Confidence
	in.capTestUsed(found, row, d.testRead)
}

// capTestUsed lowers a finding about production code only tests use to possible: a
// declaration of [liveness.Result.TestUsed], and a declaration of a package only
// tests reach that a write-only finding finds read only by test files, which the
// sweep holds live. Its class is lowered too unless it is a test of dead code, whose
// class is its own. The lowering is the finding's own: shared keeps the confidence
// without it.
func (in *pass) capTestUsed(found *Finding, row *vocab.Kind, testRead bool) {
	if found.id == "" || found.local {
		return
	}
	symbol := in.symbol(found.id)
	dead := !row.HoldsLive && in.Sweep != nil && in.Sweep.TestUsed[found.id]
	if !dead && (!testRead || symbol == nil || !in.testReached(symbol)) {
		return
	}
	if row.Code != vocab.TestOfDeadCode {
		found.Class = lower(found.Class, vocab.Possible)
	}
	found.Confidence = lower(found.Confidence, vocab.Possible)
}

// cohere caps every finding of a dead component at the lowest shared confidence
// among the findings about the component's root members, whatever their severity
// and whether or not a record withholds them, so every finding of one component
// carries one confidence but those [pass.capTestUsed] lowers on their own. A held
// component is capped by the components beneath it as well, whose declarations
// reference its members: it is dead only as surely as they are. A component
// minted for one subject holds that finding alone.
func (in *pass) cohere(findings []Finding) {
	least := rootFloors(findings)
	in.capHeld(least)
	for i := range findings {
		if floor, seen := least[findings[i].Component.ID]; seen {
			findings[i].Confidence = lower(findings[i].Confidence, floor)
			findings[i].shared = lower(findings[i].shared, floor)
		}
	}
}

// rootFloors is, for every component, the lowest shared confidence among the
// findings about its root members.
func rootFloors(findings []Finding) map[string]vocab.Class {
	least := make(map[string]vocab.Class)
	for i := range findings {
		found := &findings[i]
		if !found.Component.Root || found.Component.ID == "" {
			continue
		}
		if floor, seen := least[found.Component.ID]; !seen || rank(found.shared) < rank(floor) {
			least[found.Component.ID] = found.shared
		}
	}
	return least
}

// capHeld lowers the floor of every held component to the floor of each
// component beneath it, until no floor moves.
func (in *pass) capHeld(least map[string]vocab.Class) {
	for changed := true; changed; {
		changed = false
		for at := range in.swept {
			id := ComponentID(at + 1)
			for _, under := range in.swept[at].Beneath {
				floor, seen := least[ComponentID(under+1)]
				if held, capped := least[id]; seen && capped && rank(floor) < rank(held) {
					least[id] = floor
					changed = true
				}
			}
		}
	}
}

// publishedCeiling is the published-API ceiling of grammar/analysis/confidence.md
// (confidence.36) for this run: where the consumer set is declared complete and
// names at least one consumer, certain when every distinct declared consumer
// loaded, probable when exactly one did not and possible otherwise; possible for an
// open or empty set, which an undeclared consumer may extend. A declared consumer
// the run does not record as loaded counts as one that did not load.
func (in *pass) publishedCeiling() vocab.Class {
	declared := slices.Clone(in.Consumers.Declared)
	slices.Sort(declared)
	declared = slices.Compact(declared)
	if !in.Consumers.Complete || len(declared) == 0 {
		return vocab.Possible
	}
	failed := 0
	for _, id := range declared {
		if !slices.Contains(in.Consumers.Loaded, id) {
			failed++
		}
	}
	switch failed {
	case 0:
		return vocab.Certain
	case 1:
		return vocab.Probable
	default:
		return vocab.Possible
	}
}

// capPublished lowers each unused-export finding about the published API
// ([pass.publishedSubject]) to [pass.publishedCeiling], before [pass.cohere]. Its
// class keeps what it had. Shared is lowered with the confidence, so the component
// cap carries the ceiling to every finding of the root's dead component and the
// minimum withholds or reports that component whole, as confidence.28 states.
func (in *pass) capPublished(findings []Finding) {
	ceiling := in.publishedCeiling()
	for i := range findings {
		found := &findings[i]
		if found.Code != vocab.UnusedExported || found.id == "" || found.local ||
			shapeOf(found.Symbol.Kind) != shapeDeclaration || !in.publishedSubject(found.id) {
			continue
		}
		found.Confidence = lower(found.Confidence, ceiling)
		found.shared = lower(found.shared, ceiling)
	}
}
