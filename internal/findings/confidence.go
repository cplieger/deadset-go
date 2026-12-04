package findings

import (
	"github.com/cplieger/deadset-go/v2/internal/inventory"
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
// findings about its root members and the findings [pass.capPublished] capped.
func rootFloors(findings []Finding) map[string]vocab.Class {
	least := make(map[string]vocab.Class)
	for i := range findings {
		found := &findings[i]
		if (!found.Component.Root && !found.ceiled) || found.Component.ID == "" {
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
// the run does not record as loaded counts as one that did not load. It is read
// once per run: the withdrawn-marks pass shares it.
func (in *pass) publishedCeiling() vocab.Class {
	if in.ceiling == "" {
		in.ceiling = ceilingOf(&in.Consumers)
	}
	return in.ceiling
}

// ceilingOf is [pass.publishedCeiling] over one consumer set.
func ceilingOf(consumers *Consumers) vocab.Class {
	if !consumers.Complete || len(consumers.Declared) == 0 {
		return vocab.Possible
	}
	loaded := make(map[string]bool, len(consumers.Loaded))
	for _, id := range consumers.Loaded {
		loaded[id] = true
	}
	missed := make(map[string]bool, 2)
	for _, id := range consumers.Declared {
		if !loaded[id] {
			if missed[id] = true; len(missed) == 2 {
				return vocab.Possible
			}
		}
	}
	if len(missed) == 1 {
		return vocab.Probable
	}
	return vocab.Certain
}

// capPublished lowers each unused-export finding about the published API
// ([pass.publishedSubject]) to [pass.publishedCeiling], before [pass.cohere]. Its
// class keeps what it had. Where the ceiling lowers it, shared is lowered with the
// confidence and the finding seeds its component's cap, root or not, so the
// component cap carries the ceiling to every finding of its dead component and the
// minimum withholds or reports that component whole, as confidence.28 states. A
// finite report, one the run keeps to a positive maximum or that deadset marks
// finite, takes no ceiling, and neither does a finding of a dead component holding
// an edge endpoint ([pass.edgeBearing]): both keep the confidence the run gives
// without it (confidence.36).
func (in *pass) capPublished(findings []Finding) {
	if in.Config.Reporters.MaxFindings > 0 || in.Config.Reporters.Finite {
		return
	}
	ceiling := in.publishedCeiling()
	var bearing *edgeBearing
	for i := range findings {
		found := &findings[i]
		if found.Code != vocab.UnusedExported || found.id == "" || found.local ||
			shapeOf(found.Symbol.Kind) != shapeDeclaration || !in.publishedSubject(found.id) {
			continue
		}
		if bearing == nil {
			bearing = in.edgeBearing()
		}
		if bearing.ids[found.id] || bearing.components[found.Component.ID] {
			continue
		}
		found.Confidence = lower(found.Confidence, ceiling)
		if rank(ceiling) < rank(found.shared) {
			found.shared = ceiling
			found.ceiled = true
		}
	}
}

// edgeBearing is what the published-API ceiling leaves as the run gives it without
// the ceiling: every declaration an own side of a declared cross-language edge
// names, and every dead component one of them is a member of, with every component
// whose floor reaches such a component through [pass.capHeld]. The merge resolves
// those findings against the other language's side.
type edgeBearing struct {
	ids        map[inventory.SymbolID]bool
	components map[string]bool
}

// edgeBearing is the run's [edgeBearing].
func (in *pass) edgeBearing() *edgeBearing {
	bearing := &edgeBearing{ids: map[inventory.SymbolID]bool{}, components: map[string]bool{}}
	if in.Edges == nil {
		return bearing
	}
	var held []int
	mark := func(id inventory.SymbolID) {
		bearing.ids[id] = true
		if _, at := in.component(id); at >= 0 && !bearing.components[ComponentID(at+1)] {
			bearing.components[ComponentID(at+1)] = true
			held = append(held, at)
		}
	}
	for _, side := range in.Edges.Own(string(language)) {
		if id := in.byRef[side.Symbol]; id != "" {
			mark(id)
		}
		for _, id := range in.shared[side.Symbol] {
			mark(id)
		}
	}
	for len(held) > 0 {
		at := held[len(held)-1]
		held = held[:len(held)-1]
		for _, under := range in.swept[at].Beneath {
			if id := ComponentID(under + 1); !bearing.components[id] {
				bearing.components[id] = true
				held = append(held, under)
			}
		}
	}
	return bearing
}
