package exempt

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
)

// The interface stores never call a value unknown when a place they do not follow
// may hold it: a value received from a channel, recovered, written through a
// pointer or returned by a function literal another call reaches stays open, and
// reflection on an open value reads every type. Each row is one program shape and
// the members the class must hold at full confidence; a row's unheld members are
// ones the class must not hold, each a field nothing reads.
func TestEncodingReflectionHoldsWhatAnUnfollowedPlaceMayStore(t *testing.T) {
	t.Parallel()
	const module = "example.com/sg"
	for _, test := range []struct {
		shape  string
		held   []string
		unheld []string
	}{
		{shape: "open-receive-literal", held: []string{"live.mark"}},
		{shape: "open-receive-local", held: []string{"live.mark"}},
		{shape: "open-receive-declared", held: []string{"live.mark"}},
		{shape: "open-select-receive", held: []string{"live.mark"}},
		{shape: "open-receive-ok", held: []string{"live.mark"}},
		{shape: "open-address", held: []string{"live.mark"}},
		{shape: "open-field-alias", held: []string{"live.mark"}},
		{shape: "spelled-alike", held: []string{"alternate.Body.ID", "wire.Body.ID"}},
		{shape: "interface-method-result", held: []string{"row.ID"}},
		{shape: "literal-argument", held: []string{"row.ID"}},
		{shape: "literal-table", held: []string{"credential.Bearer", "credential.Cookie", "object.Code", "object.ID"}},
		{shape: "compared-fields", held: []string{"holdings.keys", "holdings.sessions"}},
		{shape: "receive-through-literal", held: []string{"row.ID"}},
		{shape: "recovered", held: []string{"row.ID"}},
		{shape: "exact-callee-open-argument", held: []string{"row.ID"}},
		{shape: "ranged-function", held: []string{"row.ID"}},
		{shape: "captured-function", held: []string{"row.ID"}},
		{shape: "discarded-literal", held: []string{"row.ID"}},
		{shape: "tuple-container", held: []string{"row.ID"}},
		{shape: "pointer-receiver-write", held: []string{"row.ID"}},
		{shape: "struct-transfer", held: []string{"row.ID"}},
		{shape: "abstract-method-value", held: []string{"row.ID"}},
		{shape: "parenthesized-literal", held: []string{"row.ID"}},
		{shape: "literal-parameter-assigned", held: []string{"row.ID"}},
		{shape: "imported-interface-method", held: []string{"row.ID"}},
		{shape: "spelled-alike-addressing", held: []string{"row.ID"}},
		{shape: "ranged-parameter", held: []string{"live.mark"}},
		{shape: "literal-tuple-argument", held: []string{"row.ID"}},
		{shape: "generic-implementation", held: []string{"row.ID"}},
		{shape: "recovered-panic", held: []string{"row.ID"}},
		{shape: "ranged-handle-parameter", held: []string{"row.Mark"}},
		{shape: "assigned-parameter", held: []string{"live.mark"}},
		{shape: "instances-spelled-alike", held: []string{"/p#row.ID"}},
		{shape: "variadic-tuple-argument", held: []string{"row.ID"}},
		{shape: "generic-promoted-method", held: []string{"row.ID"}},
		{shape: "panic-append", held: []string{"row.ID"}},
		{shape: "unrelated-literal", unheld: []string{"row.ID"}},
		// A zero check anywhere keeps the layout of every type a handle describes,
		// so the field nothing reads is held too: the price of a program-wide row.
		{shape: "zero-check", held: []string{"row.ID", "row.spare"}},
		{shape: "received-handle", held: []string{"row.Mark"}},
	} {
		t.Run(test.shape, func(t *testing.T) {
			t.Parallel()
			archive := "encoding-reflection-store-" + test.shape + ".txtar"
			in := inputOf(t, archive, Options{})
			in.Mode = facts.Mode{Production: true}
			found, err := EncodingReflectionDetector(in)
			if err != nil {
				t.Fatalf("EncodingReflectionDetector(%s) error: %v", archive, err)
			}
			refOf := make(map[inventory.SymbolID]string, len(in.Symbols))
			for i := range in.Symbols {
				refOf[in.Symbols[i].ID] = in.Symbols[i].Ref
			}
			held, possible := splitByConfidence(found, refOf)
			for _, member := range test.held {
				if ref := refIn(module, member); !slices.Contains(held, ref) {
					t.Errorf("EncodingReflectionDetector(%s) did not hold %s at full confidence; held %v, possible %v",
						archive, ref, held, possible)
				}
			}
			for _, member := range test.unheld {
				if ref := refIn(module, member); slices.Contains(held, ref) || slices.Contains(possible, ref) {
					t.Errorf("EncodingReflectionDetector(%s) held %s, which nothing reads; held %v, possible %v",
						archive, ref, held, possible)
				}
			}
		})
	}
}

// refIn spells the reference of one member of the fixture module: a type's member
// in the root package, or, written "/path#type.member", one in a package below it.
func refIn(module, member string) string {
	if strings.HasPrefix(member, "/") {
		return "go://" + module + member
	}
	return "go://" + module + "#" + member
}
