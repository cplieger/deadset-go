package findings

import (
	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// withholdMayRead moves to the withheld findings, at the class possible, every
// write-only finding about a field a reader the analysis cannot see may read
// ([Input.MayRead]), reported or pending in an edge's evaluation, and, where that
// finding is its component's root, every finding of the component, because a
// member is dead only through its root. An evaluation whose finding it withholds
// says the side is live, as one no finding names does. Each finding it withholds is
// in [Result.MayRead] too, once however many evaluations carried it. A component
// listing no finding names any longer goes with them. [Result.LastReported] keeps the
// highest component number the findings carried before it.
func (in *pass) withholdMayRead(result *Result) {
	result.LastReported = lastComponent(result.Reported())
	if len(in.MayRead) == 0 {
		return
	}
	rooted := in.mayReadRoots(result)
	withheld := func(found *Finding) bool { return in.mayBeRead(found) || rooted[found.Component.ID] }
	rows := mayReadRows{result: result, once: make(map[mayReadKey]bool)}

	kept := make([]Finding, 0, len(result.Findings))
	for i := range result.Findings {
		if found := &result.Findings[i]; !withheld(found) {
			kept = append(kept, *found)
		} else {
			rows.withhold(found)
		}
	}
	result.Findings = kept
	for i := range result.Evaluations {
		if e := &result.Evaluations[i]; e.Finding != nil && withheld(e.Finding) {
			rows.withhold(e.Finding)
			e.Finding, e.State = nil, stateLive
		}
	}
	if len(result.MayRead) > 0 {
		pruneMembers(result)
	}
}

// lastComponent is the highest component number the identifiers of the findings
// carry that [ComponentID] minted, and 0 where none does.
func lastComponent(found []*Finding) int {
	last := 0
	for _, one := range found {
		if n, minted := ComponentNumber(one.Component.ID); minted {
			last = max(last, n)
		}
	}
	return last
}

// mayReadRoots is every component whose root is a finding the projection
// withholds.
func (in *pass) mayReadRoots(result *Result) map[string]bool {
	rooted := make(map[string]bool)
	for _, found := range result.Reported() {
		if in.mayBeRead(found) && found.Component.Root && found.Component.ID != "" {
			rooted[found.Component.ID] = true
		}
	}
	return rooted
}

// mayReadKey is one finding as the projection withholds it: by symbol and code,
// which is what two edges' copies of one pending finding share.
type mayReadKey struct {
	id   inventory.SymbolID
	code vocab.Code
}

// mayReadRows withholds the projection's findings into one result, each once.
type mayReadRows struct {
	result *Result
	once   map[mayReadKey]bool
}

// withhold moves a copy of one finding to the result's withheld findings and its
// MayRead, at the class possible, unless it is there already.
func (m *mayReadRows) withhold(found *Finding) {
	if k := (mayReadKey{id: found.id, code: found.Code}); !m.once[k] {
		m.once[k] = true
		row := *found
		row.Confidence = lower(row.Confidence, vocab.Possible)
		m.result.Withheld = append(m.result.Withheld, row)
		m.result.MayRead = append(m.result.MayRead, row)
	}
}

// mayBeRead reports whether a finding is a write-only finding about a field a
// reader the analysis cannot see may read.
func (in *pass) mayBeRead(found *Finding) bool {
	return found.Code == vocab.WriteOnlySymbol && in.MayRead[found.id]
}

// Reported points at every finding the result names, before any cap a reporter
// applies: each of its findings and each edge evaluation's pending finding, one per
// evaluation, so a finding two edges hold pending is there twice.
func (r *Result) Reported() []*Finding {
	all := make([]*Finding, 0, len(r.Findings)+len(r.Evaluations))
	for i := range r.Findings {
		all = append(all, &r.Findings[i])
	}
	for i := range r.Evaluations {
		if pending := r.Evaluations[i].Finding; pending != nil {
			all = append(all, pending)
		}
	}
	return all
}

// pruneMembers drops the listing of every component that no finding and no
// pending finding of an edge evaluation names.
func pruneMembers(result *Result) {
	if result.Members == nil {
		return
	}
	named := make(map[string]bool, len(result.Findings))
	for _, found := range result.Reported() {
		named[found.Component.ID] = true
	}
	for id := range result.Members {
		if !named[id] {
			delete(result.Members, id)
		}
	}
}
