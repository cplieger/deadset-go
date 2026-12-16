package findings

import (
	"slices"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// A write-only finding about a field a reader the analysis cannot see may read is
// withheld at the class possible after every other decision; the finding about the
// other field stays as it was.
func TestWithholdMayRead_withholdsAWriteOnlyFieldAReaderMayRead(t *testing.T) {
	t.Parallel()
	resolved := applicationConfig()
	resolved.Analysis.MinConfidence = vocab.Possible
	emitters := map[vocab.Code]Emitter{vocab.WriteOnlySymbol: writeOnlySymbol}

	before := computed(t, inputOf(t, "readwrite-may-read.txtar", resolved, Consumers{}), emitters)
	_ = findingOf(t, before.Findings, vocab.WriteOnlySymbol, "pair.a")
	b := findingOf(t, before.Findings, vocab.WriteOnlySymbol, "pair.b")

	in := inputOf(t, "readwrite-may-read.txtar", resolved, Consumers{})
	for i := range in.Merged.Symbols {
		if in.Merged.Symbols[i].Ref == "go://example.com/mayread#pair.a" {
			in.MayRead = map[inventory.SymbolID]bool{in.Merged.Symbols[i].ID: true}
		}
	}
	if len(in.MayRead) != 1 {
		t.Fatalf("Setup: readwrite-may-read.txtar declares no field pair.a")
	}
	after := computed(t, in, emitters)

	if names := namesUnder(after.Findings, vocab.WriteOnlySymbol); slices.Contains(names, "pair.a") {
		t.Errorf("Compute reports %s %v, want pair.a withheld", vocab.WriteOnlySymbol, names)
	}
	if got := findingOf(t, after.Findings, vocab.WriteOnlySymbol, "pair.b"); got.Confidence != b.Confidence || got.Component.ID != b.Component.ID {
		t.Errorf("Compute reports pair.b at %s in component %s, want %s in %s as before", got.Confidence, got.Component.ID, b.Confidence, b.Component.ID)
	}
	if len(after.Withheld) != len(before.Withheld)+1 {
		t.Fatalf("Compute withholds %d findings, want %d: pair.a beside the %d before", len(after.Withheld), len(before.Withheld)+1, len(before.Withheld))
	}
	if a := findingOf(t, after.Withheld, vocab.WriteOnlySymbol, "pair.a"); a.Confidence != vocab.Possible {
		t.Errorf("Compute withholds pair.a at %s, want %s", a.Confidence, vocab.Possible)
	}
	if names := namesUnder(after.MayRead, vocab.WriteOnlySymbol); !slices.Equal(names, []string{"pair.a"}) || len(after.MayRead) != 1 {
		t.Errorf("Compute names %v as withheld by the may-read projection, want exactly pair.a", names)
	}
}

// mayReadOf is the input over one archive with one field a reader the analysis
// cannot see may read.
func mayReadOf(t *testing.T, in *Input, ref string) *Input {
	t.Helper()
	for i := range in.Merged.Symbols {
		if in.Merged.Symbols[i].Ref == ref {
			in.MayRead = map[inventory.SymbolID]bool{in.Merged.Symbols[i].ID: true}
			return in
		}
	}
	t.Fatalf("Setup: the archive declares no %s", ref)
	return nil
}

// A write-only finding an edge holds pending about a field a reader may read is
// withheld once, however many edges name it, and each edge's evaluation says the
// side is live, as it does of a side no finding names.
func TestWithholdMayRead_withholdsAPendingFindingOnceAndLeavesTheSideLive(t *testing.T) {
	t.Parallel()
	resolved := applicationConfig()
	resolved.Analysis.MinConfidence = vocab.Possible
	emitters := map[vocab.Code]Emitter{vocab.WriteOnlySymbol: writeOnlySymbol}

	before := computed(t, edged(t, "readwrite-may-read-edged.txtar", resolved), emitters)
	for _, one := range asNamed(before.Evaluations) {
		if one.state != string(stateDead) || one.finding != vocab.WriteOnlySymbol {
			t.Fatalf("Setup: edge %s is %s with %q pending, want dead with %s", one.edge, one.state, one.finding, vocab.WriteOnlySymbol)
		}
	}
	var copies []int
	for i := range before.Evaluations {
		if n, minted := ComponentNumber(before.Evaluations[i].Finding.Component.ID); minted {
			copies = append(copies, n)
		}
	}
	if len(copies) != 2 || copies[0] >= copies[1] {
		t.Fatalf("Setup: the edges hold pending components %v, want two, the second numbered last", copies)
	}
	after := computed(t, mayReadOf(t, edged(t, "readwrite-may-read-edged.txtar", resolved), "go://example.com/mayread#pair.a"), emitters)

	if got := asNamed(after.Evaluations); len(got) != 2 || got[0].state != string(stateLive) || got[0].finding != "" || got[1].state != string(stateLive) || got[1].finding != "" {
		t.Errorf("Compute evaluates the edges as %+v, want both live with no finding pending", got)
	}
	if names := namesUnder(after.MayRead, vocab.WriteOnlySymbol); !slices.Equal(names, []string{"pair.a"}) {
		t.Errorf("Compute names %v as withheld by the may-read projection, want pair.a once", names)
	}
	if len(after.Withheld) != len(before.Withheld)+1 {
		t.Errorf("Compute withholds %d findings, want %d: pair.a once beside the %d before", len(after.Withheld), len(before.Withheld)+1, len(before.Withheld))
	}
	_ = findingOf(t, after.Findings, vocab.WriteOnlySymbol, "pair.b")
	if after.LastReported != copies[1] {
		t.Errorf("Compute keeps %d as the last reported component, want %d, the second edge's copy of the finding the projection withholds", after.LastReported, copies[1])
	}
}
