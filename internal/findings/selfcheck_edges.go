package findings

import (
	"slices"

	"github.com/cplieger/deadset-go/v2/internal/edges"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-spec/v8/report"
)

// state is one edge side's verdict, in the spelling a report carries.
type state string

// The three states. A side this analyzer evaluated has one of them; a side of
// another language has no record at all and is not absent, because nothing looked.
const (
	stateLive   state = "live"   // the symbol is enumerated and no finding is held for it
	stateDead   state = "dead"   // the symbol is enumerated and a finding is held for it
	stateAbsent state = "absent" // no symbol is enumerated under the reference
)

// evaluation is one record of a report's edge_evaluations array: which declared
// edge, which side of it, the symbol that side names, and this analyzer's verdict.
//
// Finding is the pending finding, present exactly where the state is dead. It is
// the finding this analyzer would otherwise have reported, and it appears nowhere
// else in the report: the report says the symbol is dead on this side and says
// nothing about whether it should be deleted, because that answer is on the side
// this analyzer never reads.
type evaluation struct {
	Finding *Finding
	Edge    string
	Symbol  string
	Side    edges.Side
	State   state
}

// evaluate publishes one record per declared edge side this analyzer enumerated, by
// edge and then by side, and returns the findings that stay reported, in their order.
// A declared edge stands for a consumer this analysis cannot see, so a finding about
// a symbol an edge names, dead or narrowable, is pending: it moves into the record,
// where the merge resolves it against the paired side. Two edges naming one symbol
// each get a record carrying the finding, which leaves the list once. A side whose
// reference several declarations share holds them all ([pass.alternatives]).
//
// rooted is every narrowing finding a configured root withholds from the report
// ([pass.rootPending]). A side naming a symbol that holds no reported finding and
// one of those is dead and carries it as its pending finding: the withholding is no
// evidence the symbol is live, so the paired side resolves as it would without the
// root, and the merge withholds the narrowing finding itself, as merge.md states.
func (in *pass) evaluate(findings, rooted []Finding) ([]Finding, []evaluation) {
	if in.Edges == nil {
		return findings, nil
	}
	own := in.Edges.Own(string(language))
	if len(own) == 0 {
		return findings, nil
	}

	alternatives := in.alternatives(own, findings)
	held := make(map[inventory.SymbolID]int, len(findings))
	for i := range findings {
		if !alternatives[i] {
			held[findings[i].id] = i
		}
	}

	pending := make(map[int]bool, len(own))
	evaluations := make([]evaluation, 0, len(own))
	for _, side := range own {
		record := evaluation{Edge: side.Edge, Side: side.Side, Symbol: side.Symbol, State: stateAbsent}
		id := in.byRef[side.Symbol]
		withheld := rootedOf(rooted, id)
		switch at, reported := held[id]; {
		case id == "":
			// The reference names no declaration this run enumerated, so nothing
			// here can say whether the symbol is live: the merge reports the edge.
		case !reported && withheld != nil:
			record.State = stateDead
			record.Finding = withheld
		case !reported:
			record.State = stateLive
		default:
			record.State = stateDead
			found := findings[at]
			record.Finding = &found
			pending[at] = true
		}
		evaluations = append(evaluations, record)
	}

	kept := make([]Finding, 0, len(findings))
	for i := range findings {
		if !pending[i] && !alternatives[i] {
			kept = append(kept, findings[i])
		}
	}
	slices.SortStableFunc(evaluations, func(a, b evaluation) int {
		keyA := report.EdgeEvaluation{Edge: a.Edge, Side: report.Side(a.Side)}
		keyB := report.EdgeEvaluation{Edge: b.Edge, Side: report.Side(b.Side)}
		return report.CompareEvaluations(&keyA, &keyB)
	})
	return kept, evaluations
}

// rootedOf is the first finding of rooted about the declaration id, nil where none is.
func rootedOf(rooted []Finding, id inventory.SymbolID) *Finding {
	for i := range rooted {
		if id != "" && rooted[i].id == id {
			found := rooted[i]
			return &found
		}
	}
	return nil
}

// alternatives is, by place in findings, every finding an own side withdraws by
// naming a reference more than one declaration shares, one per platform: the
// finding about each of them and every finding of a dead component one of them is
// a member of. Which platform compiles the other language's use is not something
// this analysis sees, so the side holds every alternative live rather than judging
// the first; a finding about a part of one stays reported.
func (in *pass) alternatives(own []edges.Reference, findings []Finding) map[int]bool {
	declarations := make(map[inventory.SymbolID]bool)
	for _, side := range own {
		for _, id := range in.shared[side.Symbol] {
			declarations[id] = true
		}
	}
	if len(declarations) == 0 {
		return nil
	}
	components := make(map[string]bool)
	for i := range findings {
		if found := &findings[i]; !found.local && declarations[found.id] && found.Component.ID != "" {
			components[found.Component.ID] = true
		}
	}
	withdrawn := make(map[int]bool)
	for i := range findings {
		found := &findings[i]
		if !found.local && (declarations[found.id] || components[found.Component.ID]) {
			withdrawn[i] = true
		}
	}
	return withdrawn
}
