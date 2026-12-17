package exempt

import (
	"fmt"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// mayReadRefs runs the may-read walk over one fixture under a production mode, with
// the fixture's test-support package classified so, and a limit of work, and
// returns the references of the fields it answers and of every field of the
// fixture.
func mayReadRefs(t *testing.T, archive string, limit int) (answered, fields []string) {
	t.Helper()
	in := inputOf(t, archive, Options{})
	in.Mode = facts.Mode{Production: true}
	return fieldRefsOf(in, mayReadWithin(in, testSupport(in), limit))
}

// testSupport classifies the fixture's internal/testutil package as test-support
// code, as the run's test classes do.
func testSupport(in *Program) map[load.PackageID]bool {
	support := make(map[load.PackageID]bool)
	for _, p := range in.Result.Packages {
		if strings.HasSuffix(p.PkgPath, "/internal/testutil") {
			support[in.Result.ID(p)] = true
		}
	}
	return support
}

// fieldRefsOf is the references of the fields found names and of every field of the
// program, each sorted.
func fieldRefsOf(in *Program, found []inventory.SymbolID) (answered, fields []string) {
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
// value boxed or handed on inside a function literal whose result holds interface
// values or into a named result that holds them, whatever site boxes it. A field
// nothing may read, or that only a test compares, is not.
func TestMayReadAnswersWhatAReaderTheGraphCannotSeeMayRead(t *testing.T) {
	t.Parallel()
	got, _ := mayReadRefs(t, "may-read.txtar", mayReadLimit)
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
		{how: "a DeepEqual called through a function value", typeName: "viaValue", want: qualify("example.com/deep", "viaValue", "w")},
		{how: "a named result a range clause assigns", typeName: "ranged", want: qualify("example.com/deep", "ranged", "Step")},
		{how: "a local a short declaration in a literal assigns again", typeName: "redeclaredLocal", want: qualify("example.com/deep", "redeclaredLocal", "Count")},
		{how: "a named result of a two-valued assignment", typeName: "tupled", want: qualify("example.com/deep", "tupled", "T")},
		{how: "an assertion's derived value a handler literal returns", typeName: "asserted", want: qualify("example.com/deep", "asserted", "Tag")},
		{how: "a generic helper's boxed type argument", typeName: "generic", want: qualify("example.com/deep", "generic", "G")},
		{how: "a boxed type argument of a helper whose constraint requires no method", typeName: "plain", want: qualify("example.com/deep", "plain", "P")},
		{how: "a named result a range clause over a type parameter's slice assigns", typeName: "rangedGeneric", want: qualify("example.com/deep", "rangedGeneric", "Lap")},
		{how: "a DeepEqual called through a function value of a type parameter", typeName: "viaConstraint", want: qualify("example.com/deep", "viaConstraint", "k")},
		{how: "a named result a range clause over a type parameter of an embedded constraint assigns", typeName: "rangedEmbedded", want: qualify("example.com/deep", "rangedEmbedded", "Turn")},
		{how: "a local a range clause over a type parameter's slice assigns in a literal", typeName: "rangedLocal", want: qualify("example.com/deep", "rangedLocal", "Pace")},
		{how: "a DeepEqual called through a type parameter of an embedded constraint", typeName: "viaEmbedded", want: qualify("example.com/deep", "viaEmbedded", "j")},
		{how: "a DeepEqual operand of a type parameter's slice type", typeName: "coreOperand", want: qualify("example.com/deep", "coreOperand", "o")},
		{how: "a DeepEqual called through a type parameter of no single underlying type", typeName: "viaNarrowed", want: qualify("example.com/deep", "viaNarrowed", "m")},
		{how: "a range of no single underlying type into a local no selected range holds", typeName: "drained"},
		{how: "a type argument inside a handler literal", typeName: "constrained", want: qualify("example.com/deep", "constrained", "q")},
		{how: "the other slot of a named result's two-valued assignment", typeName: "siblingErr", want: qualify("example.com/deep", "siblingErr", "why")},
		{how: "nothing", typeName: "Unsent"},
		{how: "a DeepEqual only a test makes", typeName: "testOnly"},
		{how: "a DeepEqual only test-support code makes", typeName: "Supported"},
		{how: "a function value of DeepEqual's signature holding another function", typeName: "notDeep"},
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

// Test-support code is read where the run counts test code, and where a production
// run counts a consumer's test as production, since such a test may be the
// production caller of a support package.
func TestMayReadReadsTestSupportCodeOnlyWhereTestsCount(t *testing.T) {
	t.Parallel()
	for _, mode := range []facts.Mode{{}, {Production: true, ConsumerTestsProduction: true}} {
		in := inputOf(t, "may-read.txtar", Options{})
		in.Mode = mode
		got, _ := fieldRefsOf(in, mayReadWithin(in, testSupport(in), mayReadLimit))
		if want := qualify("example.com/deep", "Supported", "Mark"); !slices.Equal(membersOf(got, "Supported"), want) {
			t.Errorf("mayRead(may-read.txtar) under %+v answered %v for Supported, want %v", mode, membersOf(got, "Supported"), want)
		}
	}
}

// Past its limit of work the pass answers every field of the program, one nothing
// may read included, whether the question of which types hold interface values or
// the walk from the seeds passes it.
func TestMayReadAnswersEveryFieldPastItsLimit(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		archive string
		limit   int
		spare   string
	}{
		{archive: "may-read.txtar", limit: 1, spare: qualify("example.com/deep", "Unsent", "Spare")[0]},
		{archive: "may-read-walk.txtar", limit: 4, spare: qualify("example.com/walk", "unrelated", "u")[0]},
	} {
		got, fields := mayReadRefs(t, test.archive, test.limit)
		if !slices.Equal(got, fields) || !slices.Contains(got, test.spare) {
			t.Errorf("mayReadWithin(%s, %d) answered\n%v\nwant every field\n%v", test.archive, test.limit, got, fields)
		}
	}
}

// Where a range clause over a type parameter of no single underlying type gives a
// named result, or a local inside a selected range, a value of a type the pass
// cannot tell, it answers every field of the program, one nothing may read included.
func TestMayReadAnswersEveryFieldWhereAValueTypeIsLost(t *testing.T) {
	t.Parallel()
	for _, archive := range []string{"may-read-lost.txtar", "may-read-lost-local.txtar", "may-read-lost-operand.txtar", "may-read-lost-yield.txtar"} {
		got, fields := mayReadRefs(t, archive, mayReadLimit)
		if spare := qualify("example.com/lost", "unrelated", "u")[0]; !slices.Equal(got, fields) || !slices.Contains(got, spare) {
			t.Errorf("mayRead(%s) answered\n%v\nwant every field\n%v", archive, got, fields)
		}
	}
}

// A limit the walk needs only part of answers exactly what no limit answers.
func TestMayReadAnswersTheSameWithinItsLimit(t *testing.T) {
	t.Parallel()
	for _, archive := range []string{"may-read.txtar", "may-read-walk.txtar"} {
		want, _ := mayReadRefs(t, archive, mayReadLimit)
		if got, _ := mayReadRefs(t, archive, 1<<10); !slices.Equal(got, want) {
			t.Errorf("mayReadWithin(%s, 1<<10) answered\n%v\nwant\n%v", archive, got, want)
		}
	}
}

// The walk-limit fixture's DeepEqual reaches a chain of structs and no literal,
// so the walk alone spends the work.
func TestMayReadWalksTheWalkFixtureWithoutAnInterfaceQuestion(t *testing.T) {
	t.Parallel()
	got, _ := mayReadRefs(t, "may-read-walk.txtar", mayReadLimit)
	want := slices.Concat(qualify("example.com/walk", "a", "next"), qualify("example.com/walk", "b", "next"), qualify("example.com/walk", "c", "end"))
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("mayRead(may-read-walk.txtar) answered\n%v\nwant\n%v", got, want)
	}
}

// A MayRead under options that disable the encoding-reflection class answers
// nothing.
func TestMayReadAnswersNothingWhereItsClassIsDisabled(t *testing.T) {
	t.Parallel()
	in := inputOf(t, "may-read.txtar", Options{Disabled: []vocab.Exemption{vocab.EncodingReflection}})
	if got := MayRead(in, nil); len(got) != 0 {
		t.Errorf("MayRead(may-read.txtar) with encoding-reflection disabled = %d fields, want none", len(got))
	}
}

// A constraint reached again through the constraints that embed it is read once:
// over a chain where each constraint embeds the two before it, the core type is
// answered after one reading of each constraint, its union and its term.
func TestCoreOfReadsEachConstraintOnce(t *testing.T) {
	t.Parallel()
	pkg := types.NewPackage("example.com/chain", "chain")
	rows := types.NewSlice(types.Typ[types.Int])
	first := types.NewInterfaceType(nil, []types.Type{types.NewUnion([]*types.Term{types.NewTerm(true, rows)})})
	first.Complete()
	chain := []types.Type{first}
	for i := 1; i <= 64; i++ {
		embeds := []types.Type{chain[i-1]}
		if i > 1 {
			embeds = append(embeds, chain[i-2])
		}
		iface := types.NewInterfaceType(nil, embeds)
		iface.Complete()
		chain = append(chain, types.NewNamed(types.NewTypeName(token.NoPos, pkg, fmt.Sprint("c", i), nil), iface, nil))
	}
	param := types.NewTypeParam(types.NewTypeName(token.NoPos, pkg, "S", nil), chain[len(chain)-1])
	s := &mayReadSeeds{cores: make(map[types.Type]termsAnswer)}
	if got := s.coreOf(param); got == nil || !types.Identical(got, rows) || len(s.cores) != len(chain)+2 {
		t.Errorf("coreOf(S) over %d chained constraints = %v after %d readings, want %v after %d", len(chain), got, len(s.cores), rows, len(chain)+2)
	}
}

// Two terms of defined types whose underlying types are equal but not the same type
// give no core type, however large the types are, in a union and across embedded
// constraints: a comparison of structure over two chains that each double at every
// level would not end.
func TestCoreOfGivesNoneForEqualTermsWithoutComparingThem(t *testing.T) {
	t.Parallel()
	pkg := types.NewPackage("example.com/twins", "twins")
	chain := func() types.Type {
		f := types.NewSignatureType(nil, nil, nil, nil, nil, false)
		for range 64 {
			f = types.NewSignatureType(nil, nil, nil, types.NewTuple(types.NewParam(token.NoPos, pkg, "a", f), types.NewParam(token.NoPos, pkg, "b", f)), nil, false)
		}
		return f
	}
	a := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "A", nil), chain(), nil)
	b := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "B", nil), chain(), nil)
	constraint := func(embedded ...types.Type) *types.Interface {
		iface := types.NewInterfaceType(nil, embedded)
		iface.Complete()
		return iface
	}
	union := func(terms ...types.Type) *types.Union {
		list := make([]*types.Term, 0, len(terms))
		for _, term := range terms {
			list = append(list, types.NewTerm(false, term))
		}
		return types.NewUnion(list)
	}
	for name, iface := range map[string]*types.Interface{
		"union":    constraint(union(a, b)),
		"embedded": constraint(constraint(union(a)), constraint(union(b))),
	} {
		param := types.NewTypeParam(types.NewTypeName(token.NoPos, pkg, "F", nil), iface)
		s := &mayReadSeeds{cores: make(map[types.Type]termsAnswer)}
		if got := s.coreOf(param); got != nil {
			t.Errorf("coreOf(F) under the %s constraint = a %T, want none: A and B are two types", name, got)
		}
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
