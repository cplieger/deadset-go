package facts

import (
	"go/types"

	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-go/v2/internal/resolve"
	"golang.org/x/tools/go/packages"
)

// Instantiations is every type argument each type parameter takes in an
// instantiation the packages it was built from hold. A parameter is keyed by where
// it is written, so a consumer's reading of a target file instantiates the target's
// own parameter, and a generic method's receiver type parameter answers for its
// type's own.
type Instantiations struct {
	pos      *inventory.Positions
	args     map[inventory.Offset][]types.Type
	spelled  map[inventory.Offset]map[string]bool
	receiver map[inventory.Offset]inventory.Offset
	outside  map[inventory.Offset]bool // a parameter an outside program can instantiate
}

// instantiationsOf collects the instantiations of every package of pkgs, whatever
// reading of the file set pos renders each belongs to.
func instantiationsOf(pkgs []*packages.Package, pos *inventory.Positions) *Instantiations {
	in := &Instantiations{
		pos:      pos,
		args:     make(map[inventory.Offset][]types.Type),
		spelled:  make(map[inventory.Offset]map[string]bool),
		receiver: make(map[inventory.Offset]inventory.Offset),
		outside:  make(map[inventory.Offset]bool),
	}
	for _, pkg := range pkgs {
		if pkg.TypesInfo == nil {
			continue
		}
		for ident, instance := range pkg.TypesInfo.Instances {
			params := typeParamsOf(pkg.TypesInfo.Uses[ident])
			for i := range min(params.Len(), instance.TypeArgs.Len()) {
				in.keepArg(pos.Offset(params.At(i).Obj().Pos()), instance.TypeArgs.At(i))
			}
		}
		published := pkg.Module != nil && pkg.Module.Main && pkg.ForTest == "" && load.Published(pkg.PkgPath, pkg.Name == mainPackage)
		for _, object := range pkg.TypesInfo.Defs {
			in.keepReceiver(object)
			if published {
				in.keepOutside(object)
			}
		}
	}
	return in
}

// keepArg records one type argument of the parameter held under key, once per
// spelling, since the variants that type-check one file instantiate it alike.
func (in *Instantiations) keepArg(key inventory.Offset, arg types.Type) {
	if in.spelled[key] == nil {
		in.spelled[key] = make(map[string]bool)
	}
	if spelling := resolve.Spell(arg, nil); !in.spelled[key][spelling] {
		in.spelled[key][spelling] = true
		in.args[key] = append(in.args[key], arg)
	}
}

// keepReceiver keys the receiver type parameters of one generic method to the type
// parameters of the type it is declared on.
func (in *Instantiations) keepReceiver(object types.Object) {
	method, isFunc := object.(*types.Func)
	if !isFunc {
		return
	}
	signature := method.Signature()
	declared := signature.RecvTypeParams()
	if declared.Len() == 0 {
		return
	}
	recv := types.Unalias(signature.Recv().Type())
	if pointer, isPointer := recv.(*types.Pointer); isPointer {
		recv = types.Unalias(pointer.Elem())
	}
	named, isNamed := recv.(*types.Named)
	if !isNamed {
		return
	}
	own := named.Origin().TypeParams()
	for i := range min(declared.Len(), own.Len()) {
		in.receiver[in.pos.Offset(declared.At(i).Obj().Pos())] = in.pos.Offset(own.At(i).Obj().Pos())
	}
}

// keepOutside marks the type parameters of one exported generic function, method or
// type of a published package, which an outside program instantiates with types the
// program's own instantiations do not name.
func (in *Instantiations) keepOutside(object types.Object) {
	if object == nil || object.Pkg() == nil || !object.Exported() || !declaredForOutside(object) {
		return
	}
	for param := range typeParamsOf(object).TypeParams() {
		in.outside[in.pos.Offset(param.Obj().Pos())] = true
	}
}

// declaredForOutside reports whether an outside program can name one exported
// object: a package-level declaration, or a method of an exported type.
func declaredForOutside(object types.Object) bool {
	fn, isFunc := object.(*types.Func)
	if !isFunc || fn.Signature().Recv() == nil {
		return object.Parent() == object.Pkg().Scope()
	}
	recv := types.Unalias(fn.Signature().Recv().Type())
	if pointer, isPointer := recv.(*types.Pointer); isPointer {
		recv = types.Unalias(pointer.Elem())
	}
	named, isNamed := recv.(*types.Named)
	return isNamed && named.Obj().Exported()
}

// typeParamsOf is the type parameters of the generic declaration one instantiated
// identifier names.
func typeParamsOf(object types.Object) *types.TypeParamList {
	switch t := object.(type) {
	case *types.Func:
		return t.Signature().TypeParams()
	case *types.TypeName:
		switch declared := t.Type().(type) {
		case *types.Named:
			return declared.TypeParams()
		case *types.Alias:
			return declared.TypeParams()
		}
	}
	return nil
}

// Declared is the key one type parameter's instantiations are held under.
func (in *Instantiations) Declared(param *types.TypeParam) inventory.Offset {
	key := in.pos.Offset(param.Obj().Pos())
	if own, isReceiver := in.receiver[key]; isReceiver {
		return own
	}
	return key
}

// Args is every type argument the parameter held under key takes, once per spelling.
func (in *Instantiations) Args(key inventory.Offset) []types.Type { return in.args[key] }

// Bound is every type with no type parameter in it that param stands for in an
// instantiation the packages hold, through the type parameters it is passed on to
// as a type argument, and false where it takes none, where one of its type arguments
// is built from a type parameter without being one, or, in a library (published),
// where an outside program can instantiate one of them: a binding the analysis does
// not know.
func (in *Instantiations) Bound(param *types.TypeParam, published bool) ([]types.Type, bool) {
	var found []types.Type
	seen := make(map[inventory.Offset]bool)
	stack := []*types.TypeParam{param}
	for len(stack) > 0 {
		key := in.Declared(stack[len(stack)-1])
		stack = stack[:len(stack)-1]
		if seen[key] {
			continue
		}
		if published && in.outside[key] {
			return nil, false
		}
		seen[key] = true
		if len(in.args[key]) == 0 {
			return nil, false
		}
		for _, arg := range in.args[key] {
			passed, isParam := types.Unalias(arg).(*types.TypeParam)
			switch {
			case len(TypeParamsIn(arg)) == 0:
				found = append(found, arg)
			case isParam:
				stack = append(stack, passed)
			default:
				return nil, false
			}
		}
	}
	return found, true
}
