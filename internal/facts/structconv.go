package facts

import (
	"go/ast"
	"go/token"
	"go/types"

	"github.com/cplieger/deadset-go/v2/internal/inventory"
)

// readStructConversion records the field reads of one conversion between two struct
// types, or between two pointer types that are not named types and whose bases are
// struct types. The conversion compiles only while the fields type identity compares
// stay identical, so no field of either side can be deleted alone
// (https://go.dev/ref/spec#Conversions). A type parameter operand stands for each type
// argument an instantiation gives it, and a type parameter destination for the struct
// type its constraint's core type is.
func (p *referencePass) readStructConversion(call *ast.CallExpr, encl inventory.SymbolID) {
	if len(call.Args) != 1 {
		return
	}
	target, held := p.info.Types[call.Fun]
	if !held || !target.IsType() {
		return
	}
	from := p.info.TypeOf(call.Args[0])
	if from == nil {
		return
	}
	site := &identityRead{read: make(map[inventory.SymbolID]bool), encl: encl, pos: call.Pos()}
	to := CoreOf(target.Type)
	for _, operand := range p.operandTypes(from, make(map[inventory.Offset]bool)) {
		a, b, convertible := convertedStructs(operand, to)
		if convertible {
			p.readIdentity(a, b, site)
		}
	}
}

// identityRead is one conversion's walk: where it is recorded, and the fields it has
// read, so each field is read once per conversion.
type identityRead struct {
	read map[inventory.SymbolID]bool
	encl inventory.SymbolID
	pos  token.Pos
}

// operandTypes is the types one conversion operand stands for: itself, or for a type
// parameter every type argument the program's instantiations give it, through the
// type parameters of other generic declarations.
func (p *referencePass) operandTypes(t types.Type, seen map[inventory.Offset]bool) []types.Type {
	param, isParam := types.Unalias(t).(*types.TypeParam)
	if !isParam {
		return []types.Type{t}
	}
	key := p.instances.Declared(param)
	if seen[key] {
		return nil
	}
	seen[key] = true
	var held []types.Type
	for _, arg := range p.instances.Args(key) {
		held = append(held, p.operandTypes(arg, seen)...)
	}
	return held
}

// CoreOf is the type a type parameter converts to, ranges as and calls as: the one
// underlying type of every type its constraint's terms hold, through constraints it
// embeds at any depth, and the type itself for anything else. A constraint whose
// terms hold several underlying types, or that holds no term, has none: nil.
func CoreOf(t types.Type) types.Type {
	param, isParam := types.Unalias(t).(*types.TypeParam)
	if !isParam {
		return t
	}
	core, _ := termsCore(param.Constraint())
	return core
}

// termsCore is the one underlying type of the types a constraint or one of its terms
// holds, nil where they hold several, and whether it restricts the types at all: a
// constraint of methods only, or that embeds only such constraints, restricts none,
// so it counts for nothing in the constraint that embeds it.
func termsCore(t types.Type) (core types.Type, restricts bool) {
	switch u := t.Underlying().(type) {
	case *types.Union:
		return unionCore(u), true
	case *types.Interface:
		return embeddedCore(u)
	default:
		return u, true
	}
}

// unionCore is the one underlying type of every term of a union, nil where they
// hold several or a term restricts no type.
func unionCore(u *types.Union) types.Type {
	var core types.Type
	for term := range u.Terms() {
		one, limits := termsCore(term.Type())
		if !limits || one == nil || (core != nil && !types.Identical(core, one)) {
			return nil
		}
		core = one
	}
	return core
}

// embeddedCore is the one underlying type every constraint an interface embeds that
// restricts the types agrees on, and whether one restricts them.
func embeddedCore(iface *types.Interface) (core types.Type, restricts bool) {
	for embedded := range iface.EmbeddedTypes() {
		one, limits := termsCore(embedded)
		if !limits {
			continue
		}
		if one == nil || (restricts && !types.Identical(core, one)) {
			return nil, true
		}
		core, restricts = one, true
	}
	return core, restricts
}

// convertedStructs is the two struct types one conversion pairs: the underlying
// structs of two struct types, or the bases' structs of two unnamed pointers.
func convertedStructs(from, to types.Type) (a, b *types.Struct, convertible bool) {
	if from == nil || to == nil {
		return nil, nil, false
	}
	from, to = types.Unalias(from), types.Unalias(to)
	fromPointer, fromIsPointer := from.(*types.Pointer)
	toPointer, toIsPointer := to.(*types.Pointer)
	if fromIsPointer && toIsPointer {
		from, to = fromPointer.Elem(), toPointer.Elem()
	}
	a, aIsStruct := from.Underlying().(*types.Struct)
	b, bIsStruct := to.Underlying().(*types.Struct)
	return a, b, aIsStruct && bIsStruct
}

// readIdentity records a read of every field of each pair of distinct struct type
// literals the identity of a and b compares in turn, through the field, element, key
// and base types of the literals it reaches. It stops at a defined type, which is
// identical to itself whatever fields it declares, and at one type met on both sides,
// whose fields no pairing constrains. The inventory holds no field of a struct
// literal under a type argument, a signature or an interface, so the walk does not
// enter those either; a change that enumerates them must extend it.
func (p *referencePass) readIdentity(a, b types.Type, site *identityRead) {
	a, b = types.Unalias(a), types.Unalias(b)
	if a == b {
		return
	}
	x, xIsStruct := a.(*types.Struct)
	y, yIsStruct := b.(*types.Struct)
	if xIsStruct && yIsStruct && x.NumFields() == y.NumFields() {
		for i := range x.NumFields() {
			p.readIdentityField(x.Field(i), site)
			p.readIdentityField(y.Field(i), site)
			p.readIdentity(x.Field(i).Type(), y.Field(i).Type(), site)
		}
		return
	}
	for _, pair := range componentPairs(a, b) {
		p.readIdentity(pair[0], pair[1], site)
	}
}

// componentPairs is the component types identity compares between two type literals
// of one constructor: the elements of two pointers, slices, arrays or channels, and
// the keys and the elements of two maps.
func componentPairs(a, b types.Type) [][2]types.Type {
	switch x := a.(type) {
	case *types.Pointer:
		if y, ok := b.(*types.Pointer); ok {
			return [][2]types.Type{{x.Elem(), y.Elem()}}
		}
	case *types.Slice:
		if y, ok := b.(*types.Slice); ok {
			return [][2]types.Type{{x.Elem(), y.Elem()}}
		}
	case *types.Array:
		if y, ok := b.(*types.Array); ok {
			return [][2]types.Type{{x.Elem(), y.Elem()}}
		}
	case *types.Chan:
		if y, ok := b.(*types.Chan); ok {
			return [][2]types.Type{{x.Elem(), y.Elem()}}
		}
	case *types.Map:
		if y, ok := b.(*types.Map); ok {
			return [][2]types.Type{{x.Key(), y.Key()}, {x.Elem(), y.Elem()}}
		}
	}
	return nil
}

// readIdentityField records one read of a field at the conversion.
func (p *referencePass) readIdentityField(field *types.Var, site *identityRead) {
	if to, ok := p.resolve.Object(field.Origin()); ok && !site.read[to] {
		site.read[to] = true
		p.add(site.encl, to, site.pos, RefRead, viaStructIdentity)
	}
}
