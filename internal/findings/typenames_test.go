package findings

import (
	"go/token"
	"go/types"
	"strconv"
	"testing"
)

// aliasLadder is a package whose alias Ln is a struct with no name holding two
// exported fields of type Ln-1, down to L0, a struct with one field of type Leaf:
// each level names the one below twice.
func aliasLadder(levels int) (*types.Package, types.Type) {
	pkg := types.NewPackage("example.com/ladder", "ladder")
	leaf := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "Leaf", nil), types.NewStruct(nil, nil), nil)
	var below types.Type = types.NewStruct([]*types.Var{types.NewField(token.NoPos, pkg, "V", leaf, false)}, nil)
	for i := range levels {
		st := types.NewStruct([]*types.Var{
			types.NewField(token.NoPos, pkg, "A", below, false),
			types.NewField(token.NoPos, pkg, "B", below, false),
		}, nil)
		below = types.NewAlias(types.NewTypeName(token.NoPos, pkg, "L"+strconv.Itoa(i), nil), st)
	}
	return pkg, below
}

// The walk of what a type spells visits each type once, so a ladder of aliases each
// naming the one below twice costs a visit per alias, not a visit per path.
func TestTypeNamesInVisitsEachTypeOnce(t *testing.T) {
	t.Parallel()
	const levels = 20
	pkg, top := aliasLadder(levels)
	w := &typeNameWalk{held: make(map[*types.TypeName]bool), path: pkg.Path(), seen: make(map[types.Type]bool)}
	w.walk(top)
	if most := 4*levels + 8; w.visits > most {
		t.Errorf("the walk of a ladder of %d aliases visited %d types, want at most %d", levels, w.visits, most)
	}
	if len(w.held) != levels+1 {
		t.Errorf("the walk of a ladder of %d aliases held %d type names, want %d: every alias and Leaf", levels, len(w.held), levels+1)
	}
}
