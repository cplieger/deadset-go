package findings

import (
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// withholdMayRead moves to the withheld findings, at the class possible, every
// write-only finding about a field a reader the analysis cannot see may read
// ([Input.MayRead]), and, where that finding is its component's root, every finding
// of the component, because a member is dead only through its root. It runs after
// every other decision (the dials, the ledger, the edge evaluations and the
// numbering of components), so it only takes findings away and every finding it
// leaves is the one those decisions made. A component listing no finding names any
// longer goes with them.
func (in *pass) withholdMayRead(result *Result) {
	if len(in.MayRead) == 0 {
		return
	}
	rooted := make(map[string]bool)
	for i := range result.Findings {
		if found := &result.Findings[i]; in.mayBeRead(found) && found.Component.Root && found.Component.ID != "" {
			rooted[found.Component.ID] = true
		}
	}
	kept := make([]Finding, 0, len(result.Findings))
	for i := range result.Findings {
		found := result.Findings[i]
		if !in.mayBeRead(&found) && !rooted[found.Component.ID] {
			kept = append(kept, found)
			continue
		}
		found.Confidence = lower(found.Confidence, vocab.Possible)
		result.Withheld = append(result.Withheld, found)
	}
	if len(kept) < len(result.Findings) {
		result.Findings = kept
		pruneMembers(result)
	}
}

// mayBeRead reports whether a finding is a write-only finding about a field a
// reader the analysis cannot see may read.
func (in *pass) mayBeRead(found *Finding) bool {
	return found.Code == vocab.WriteOnlySymbol && in.MayRead[found.id]
}

// pruneMembers drops the listing of every component that no finding and no
// pending finding of an edge evaluation names.
func pruneMembers(result *Result) {
	if result.Members == nil {
		return
	}
	named := make(map[string]bool, len(result.Findings))
	for i := range result.Findings {
		named[result.Findings[i].Component.ID] = true
	}
	for i := range result.Evaluations {
		if pending := result.Evaluations[i].Finding; pending != nil {
			named[pending.Component.ID] = true
		}
	}
	for id := range result.Members {
		if !named[id] {
			delete(result.Members, id)
		}
	}
}
