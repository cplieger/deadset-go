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
}
