package facts

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"

	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"golang.org/x/tools/go/packages"
)

// literalStructs indexes every struct type literal the walked files write outside a
// type declaration, by its type string, so a field selected through one is found in
// each identical literal: identical unnamed struct types are one type
// (https://go.dev/ref/spec#Type_identity), and the checker gives each spelling its
// own field objects.
type literalStructs struct {
	byKey    map[string][]literalStruct
	fields   map[inventory.Offset]fieldAt // by where a field is written, which every reading of its file shares
	at       *inventory.Positions
	readings *Readings
}

// literalStruct is one struct type literal and the type the variant that indexed it
// gives it.
type literalStruct struct {
	node *ast.StructType
	st   *types.Struct
}

// fieldAt is the struct literal one field belongs to and its index there.
type fieldAt struct {
	lit   literalStruct
	index int
}

// add indexes the struct type literals of every source file of the packages, under
// the variant [inventory.Sources] reads each with.
func (l *literalStructs) add(pkgs []*packages.Package, at *inventory.Positions) {
	if l.byKey == nil {
		l.byKey = make(map[string][]literalStruct)
		l.fields = make(map[inventory.Offset]fieldAt)
		l.at = at
		l.readings = readingsOver(at.Fset)
	}
	for pkg, f := range inventory.Sources(pkgs, at.Fset) {
		l.addFile(pkg.TypesInfo, f)
	}
}

// addFile indexes the struct type literals of one file, a type declaration's own
// struct type excepted, because a defined type is identical only to itself.
func (l *literalStructs) addFile(info *types.Info, f *ast.File) {
	named := make(map[*ast.StructType]bool)
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.TypeSpec:
			if st, isStruct := n.Type.(*ast.StructType); isStruct && !n.Assign.IsValid() {
				named[st] = true
			}
		case *ast.StructType:
			if st, isStruct := info.TypeOf(n).(*types.Struct); isStruct && !named[n] && st.NumFields() > 0 {
				lit := literalStruct{node: n, st: st}
				key := types.TypeString(st, nil)
				l.byKey[key] = append(l.byKey[key], lit)
				for i := range st.NumFields() {
					l.fields[l.at.Offset(st.Field(i).Pos())] = fieldAt{lit: lit, index: i}
				}
			}
		}
		return true
	})
}

// twins is every field at the same index of each other struct literal identical to
// the one that declares field, each literal typed as info's variant types it where
// that variant compiles it, and otherwise stated as field's package sees it
// ([Readings.In]): a variant's types are identical only to its own.
func (l *literalStructs) twins(info *types.Info, field *types.Var) []*types.Var {
	at, held := l.fields[l.at.Offset(field.Pos())]
	if !held {
		return nil
	}
	st := typedIn(info, at.lit)
	var found []*types.Var
	for _, other := range l.byKey[types.TypeString(at.lit.st, nil)] {
		if other.node == at.lit.node {
			continue
		}
		twin := typedIn(info, other)
		if stated, ok := l.readings.In(twin, field.Pkg()); ok && types.Identical(stated, st) {
			found = append(found, twin.Field(at.index))
		}
	}
	return found
}

// typedIn is the type info gives one literal, and the indexing variant's where
// info's variant does not compile it.
func typedIn(info *types.Info, lit literalStruct) *types.Struct {
	if st, isStruct := info.TypeOf(lit.node).(*types.Struct); isStruct {
		return st
	}
	return lit.st
}

// shaped is every struct type literal the walked files write whose fields carry the
// names, the package of an unexported name, the tags, the embedding and the types of
// st's in order, a field type built from a type parameter matching any: an assertion
// to st, a type parameter's substitution included, succeeds on a value of each.
func (l *literalStructs) shaped(st *types.Struct) []*types.Struct {
	keys := slices.Sorted(maps.Keys(l.byKey))
	var found []*types.Struct
	for _, key := range keys {
		for _, lit := range l.byKey[key] {
			if sameShape(lit.st, st) {
				found = append(found, lit.st)
			}
		}
	}
	return found
}

// sameShape reports whether two struct types can be identical: fields of the same
// names, each unexported one of the same package, tags, embedding and types in the
// same order, a field type built from a type parameter matching any type, since an
// instantiation may make it the other's.
func sameShape(a, b *types.Struct) bool {
	if a.NumFields() != b.NumFields() {
		return false
	}
	for i := range a.NumFields() {
		x, y := a.Field(i), b.Field(i)
		if x.Id() != y.Id() || x.Embedded() != y.Embedded() || a.Tag(i) != b.Tag(i) || !sameFieldType(x.Type(), y.Type()) {
			return false
		}
	}
	return true
}

// sameFieldType reports whether two field types can be identical: either is built
// from a type parameter, or both spell the same type with every package named by
// its path, which identifies a type across the readings of one load.
func sameFieldType(x, y types.Type) bool {
	if holdsTypeParam(x) || holdsTypeParam(y) {
		return true
	}
	return types.Identical(x, y) || types.TypeString(x, nil) == types.TypeString(y, nil)
}

// structsIn is every struct type literal one type is built of, through its pointer,
// slice, array, channel and map element types and the fields of each struct.
func structsIn(t types.Type) []*types.Struct {
	var found []*types.Struct
	seen := make(map[types.Type]bool)
	stack := []types.Type{t}
	for len(stack) > 0 {
		cur := types.Unalias(stack[len(stack)-1])
		stack = stack[:len(stack)-1]
		if cur == nil || seen[cur] {
			continue
		}
		seen[cur] = true
		if st, isStruct := cur.(*types.Struct); isStruct {
			found = append(found, st)
			for field := range st.Fields() {
				stack = append(stack, field.Type())
			}
			continue
		}
		for _, pair := range componentPairs(cur, cur) {
			stack = append(stack, pair[0], pair[1])
		}
	}
	return found
}
