package exempt

import (
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
)

// mayReadRefs runs the may-read walk over the may-read fixture under a production
// mode and a limit of work, and returns the references of the fields it answers.
func mayReadRefs(t *testing.T, limit int) []string {
	t.Helper()
	in := inputOf(t, "may-read.txtar", Options{})
	in.Mode = facts.Mode{Production: true}
	found, err := mayReadWithin(in, limit)
	if err != nil {
		t.Fatalf("mayReadWithin(may-read.txtar, %d) error: %v", limit, err)
	}
	refOf := make(map[inventory.SymbolID]string, len(in.Symbols))
	for i := range in.Symbols {
		refOf[in.Symbols[i].ID] = in.Symbols[i].Ref
	}
	refs := make([]string, 0, len(found))
	for _, id := range found {
		refs = append(refs, refOf[id])
	}
	slices.Sort(refs)
	return refs
}

// A field a deep reader or the reader of an unfollowed result may read is answered:
// every field of a reflect.DeepEqual operand at any depth, and every field of a
// value boxed inside a function literal whose result holds interface values or into
// a named result that holds them. A field nothing may read, or that only a test
// compares, is not.
func TestMayReadAnswersWhatAReaderTheGraphCannotSeeMayRead(t *testing.T) {
	t.Parallel()
	got := mayReadRefs(t, mayReadLimit)
	for _, test := range []struct {
		how      string
		typeName string
		want     []string
	}{
		{how: "a DeepEqual operand through an alias", typeName: "pair", want: qualify("example.com/deep", "pair", "a", "b")},
		{how: "a field of a DeepEqual operand's field", typeName: "inner", want: qualify("example.com/deep", "inner", "c")},
		{how: "a DeepEqual operand converted to any", typeName: "boxedPair", want: qualify("example.com/deep", "boxedPair", "x", "x.v", "y", "y.v")},
		{how: "a recursive DeepEqual operand", typeName: "self", want: qualify("example.com/deep", "self", "next", "seen")},
		{how: "a call of two results a handler literal returns", typeName: "answer", want: qualify("example.com/deep", "answer", "ID")},
		{how: "a literal a variable holds", typeName: "bound", want: qualify("example.com/deep", "bound", "Name")},
		{how: "a local a literal boxes before it returns it", typeName: "held", want: qualify("example.com/deep", "held", "Size")},
		{how: "a slice of any a literal returns", typeName: "listed", want: qualify("example.com/deep", "listed", "Row")},
		{how: "a named result a deferred literal assigns", typeName: "late", want: qualify("example.com/deep", "late", "Note")},
		{how: "a named result a bare return returns", typeName: "bare", want: qualify("example.com/deep", "bare", "Kind")},
		{how: "a named result a call of two results assigns", typeName: "pairResult", want: qualify("example.com/deep", "pairResult", "Code")},
		{how: "nothing", typeName: "Unsent"},
		{how: "a DeepEqual only a test makes", typeName: "testOnly"},
	} {
		t.Run(strings.ReplaceAll(test.how, " ", "_"), func(t *testing.T) {
			t.Parallel()
			if members := membersOf(got, test.typeName); !slices.Equal(members, test.want) {
				t.Errorf("mayRead(may-read.txtar) answered, for %s reached by %s,\ngot  %v\nwant %v",
					test.typeName, test.how, members, test.want)
			}
		})
	}
}

// Past its limit of work the walk answers every field of the program, one nothing
// may read included.
func TestMayReadAnswersEveryFieldPastItsLimit(t *testing.T) {
	t.Parallel()
	got := mayReadRefs(t, 1)
	if want := qualify("example.com/deep", "Unsent", "Spare"); !slices.Equal(membersOf(got, "Unsent"), want) {
		t.Errorf("mayReadWithin(may-read.txtar, 1) answered %v, want every field, %v among them", got, want)
	}
}
