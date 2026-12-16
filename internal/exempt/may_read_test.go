package exempt

import (
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
)

// mayReadRefs runs the may-read walk over the may-read fixture under a production
// mode and a limit of work, and returns the references of the fields it answers and
// of every field of the fixture.
func mayReadRefs(t *testing.T, limit int) (answered, fields []string) {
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
	for _, id := range found {
		answered = append(answered, refOf[id])
	}
	for i := range in.Symbols {
		if in.Symbols[i].Kind == inventory.KindField {
			fields = append(fields, in.Symbols[i].Ref)
		}
	}
	slices.Sort(answered)
	slices.Sort(fields)
	return answered, fields
}

// A field a deep reader or the reader of an unfollowed result may read is answered:
// every field of a reflect.DeepEqual operand at any depth, and every field of a
// value boxed inside a function literal whose result holds interface values or into
// a named result that holds them. A field nothing may read, or that only a test
// compares, is not.
func TestMayReadAnswersWhatAReaderTheGraphCannotSeeMayRead(t *testing.T) {
	t.Parallel()
	got, _ := mayReadRefs(t, mayReadLimit)
	for _, test := range []struct {
		how      string
		typeName string
		want     []string
	}{
		{how: "a DeepEqual operand", typeName: "pair", want: qualify("example.com/deep", "pair", "a", "b")},
		{how: "a DeepEqual operand through an alias", typeName: "viaAlias", want: qualify("example.com/deep", "viaAlias", "d")},
		{how: "a DeepEqual called through an import name", typeName: "viaImport", want: qualify("example.com/deep", "viaImport", "e")},
		{how: "the first result of a call handed whole to DeepEqual", typeName: "left", want: qualify("example.com/deep", "left", "l")},
		{how: "the second result of a call handed whole to DeepEqual", typeName: "right", want: qualify("example.com/deep", "right", "r")},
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

// Past its limit of work the pass answers every field of the program, one nothing
// may read included.
func TestMayReadAnswersEveryFieldPastItsLimit(t *testing.T) {
	t.Parallel()
	got, fields := mayReadRefs(t, 1)
	if !slices.Equal(got, fields) || !slices.Contains(got, qualify("example.com/deep", "Unsent", "Spare")[0]) {
		t.Errorf("mayReadWithin(may-read.txtar, 1) answered\n%v\nwant every field\n%v", got, fields)
	}
}

// A limit the walk needs only part of answers exactly what no limit answers.
func TestMayReadAnswersTheSameWithinItsLimit(t *testing.T) {
	t.Parallel()
	want, _ := mayReadRefs(t, mayReadLimit)
	if got, _ := mayReadRefs(t, 1<<10); !slices.Equal(got, want) {
		t.Errorf("mayReadWithin(may-read.txtar, 1<<10) answered\n%v\nwant\n%v", got, want)
	}
}

// A type that meets itself again before a later branch reaches an interface holds
// interface values, and so does the type on the cycle asked afterwards: a false
// answer reached through the open cycle is not kept.
func TestCarrierAnswersEveryTypeOfACycleThatReachesAnInterface(t *testing.T) {
	t.Parallel()
	pkg := types.NewPackage("example.com/cycle", "cycle")
	named := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "table", nil), nil, nil)
	pointer := types.NewPointer(named)
	named.SetUnderlying(types.NewMap(pointer, types.Universe.Lookup("any").Type()))
	closed := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "list", nil), nil, nil)
	closed.SetUnderlying(types.NewSlice(types.NewPointer(closed)))

	c := carrier{memo: make(map[types.Type]bool), limit: mayReadLimit}
	for _, test := range []struct {
		t    types.Type
		want bool
	}{{named, true}, {pointer, true}, {closed, false}, {types.NewPointer(closed), false}} {
		if got := c.interfaces(test.t); got != test.want || c.over {
			t.Errorf("carrier.interfaces(%v) = %t (over %t), want %t", test.t, got, c.over, test.want)
		}
	}
}
