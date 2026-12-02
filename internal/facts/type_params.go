package facts

import (
	"go/types"
	"slices"
)

// TypeParamsIn is every type parameter that appears anywhere in t, each once: t
// itself, or one in a method signature, an embedded interface, an element, a field,
// a type argument of a type or of an alias, or the underlying type of a type
// declared inside a generic function. An alias's type arguments are read before its
// right-hand side, which need not mention them.
func TypeParamsIn(t types.Type) []*types.TypeParam {
	var found []*types.TypeParam
	seen := make(map[types.Type]bool)
	stack := []types.Type{t}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if cur == nil || seen[cur] {
			continue
		}
		seen[cur] = true
		if alias, isAlias := cur.(*types.Alias); isAlias {
			stack = append(slices.AppendSeq(stack, alias.TypeArgs().Types()), alias.Rhs())
			continue
		}
		if param, isParam := cur.(*types.TypeParam); isParam {
			found = append(found, param)
			continue
		}
		stack = append(stack, typeParts(cur)...)
	}
	return found
}

// typeParts is each type one level below t that a type parameter may appear in.
func typeParts(t types.Type) []types.Type {
	var parts []types.Type
	switch u := t.(type) {
	case *types.Named:
		parts = slices.Collect(u.TypeArgs().Types())
		if obj := u.Obj(); obj.Pkg() != nil && obj.Parent() != obj.Pkg().Scope() {
			parts = append(parts, u.Underlying())
		}
	case *types.Interface:
		for m := range u.Methods() {
			parts = append(parts, m.Type())
		}
		parts = slices.AppendSeq(parts, u.EmbeddedTypes())
	case *types.Signature:
		parts = append(parts, u.Params(), u.Results())
	case *types.Tuple:
		for v := range u.Variables() {
			parts = append(parts, v.Type())
		}
	case *types.Struct:
		for field := range u.Fields() {
			parts = append(parts, field.Type())
		}
	case *types.Map:
		parts = append(parts, u.Key(), u.Elem())
	case interface{ Elem() types.Type }: // a pointer, slice, array or channel
		parts = append(parts, u.Elem())
	}
	return parts
}
