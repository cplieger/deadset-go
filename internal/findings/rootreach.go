package findings

import (
	"go/types"

	"github.com/cplieger/deadset-go/v2/internal/inventory"
)

// readRootReach adds to in.rootReached every declaration of the target that the
// values of a configured root reach in one configuration ([rootWalk]). A configured
// root names a declaration code outside the analysis uses, so whatever that code can
// hold, select or call through it reaches outside the module as well, the type
// declaring a rooted member included.
func (in *pass) readRootReach(one *Configured) {
	if in.Merged == nil || one.Facts == nil || one.Resolve == nil {
		return
	}
	rooted := make(map[inventory.SymbolID]bool)
	for i := range in.Merged.Roots {
		if root := &in.Merged.Roots[i]; configuredRoot(root.Kind) {
			rooted[root.ID] = true
		}
	}
	if len(rooted) == 0 {
		return
	}
	w := &rootWalk{one: one, reached: in.rootReached, seen: make(map[types.Type]bool)}
	for p := range one.Facts.Typed() {
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			w.declaration(scope.Lookup(name), rooted)
		}
	}
}

// rootWalk is one configuration's walk of the type graph from its configured roots.
// It reaches, through each type once: every exported or embedded field of a struct;
// the method sets of a type and of a pointer to it, promoted methods and the methods
// of an interface included; a signature's receiver, parameters, results and type
// parameters; a type parameter's constraint and a constraint's terms; the type
// arguments, the declaration and the type parameters of an instantiated defined type
// or alias, and an alias's right-hand side; and the element, key and pointer types of
// a composite. A type declared outside the target passes on its type arguments alone.
type rootWalk struct {
	one     *Configured
	reached map[inventory.SymbolID]bool
	seen    map[types.Type]bool
}

// declaration walks from one package-level declaration where a configured root names
// it, and from each of its members a root names. Code that selects a rooted member
// holds a value of the type declaring it, so the walk starts at that type as well.
func (w *rootWalk) declaration(object types.Object, rooted map[inventory.SymbolID]bool) {
	isRooted := func(object types.Object) bool {
		id, held := w.one.Resolve.Object(object)
		return held && rooted[id]
	}
	if isRooted(object) {
		w.root(object)
	}
	declared, isType := object.(*types.TypeName)
	if !isType {
		return
	}
	membersOf(declared, func(member types.Object) {
		if isRooted(member) {
			w.root(member)
			w.root(declared)
		}
	})
}

// membersOf hands found every member one type declares that a root can name: its
// methods, the fields of its struct, nested structs with no name included, and the
// methods its interface declares.
func membersOf(declared *types.TypeName, found func(types.Object)) {
	defined, isNamed := declared.Type().(*types.Named)
	if !isNamed {
		return
	}
	for method := range defined.Methods() {
		found(method)
	}
	switch underlying := defined.Underlying().(type) {
	case *types.Struct:
		fieldsOf(underlying, found)
	case *types.Interface:
		for method := range underlying.ExplicitMethods() {
			found(method)
		}
	}
}

func fieldsOf(st *types.Struct, found func(types.Object)) {
	for field := range st.Fields() {
		found(field)
		if inner, unnamed := field.Type().(*types.Struct); unnamed {
			fieldsOf(inner, found)
		}
	}
}

// root walks from one configured root.
func (w *rootWalk) root(object types.Object) {
	w.keep(object)
	w.walk(object.Type())
}

// keep records the declaration of object as reached, where the inventory holds it,
// and reports whether it does: a type declared outside the target passes on only its
// type arguments, since nothing it declares is the target's.
func (w *rootWalk) keep(object types.Object) bool {
	id, held := w.one.Resolve.Object(object)
	if held {
		w.reached[id] = true
	}
	return held
}

// walk reaches every declaration t names, once per type. An instance passes on its
// type arguments and its generic declaration, whose own walk reaches what the
// declaration names, so a method that instantiates its own receiver anew never makes
// the walk endless.
func (w *rootWalk) walk(t types.Type) {
	if t == nil || w.seen[t] {
		return
	}
	w.seen[t] = true
	switch t := t.(type) {
	case *types.Named:
		w.named(t)
	case *types.Alias:
		w.alias(t)
	case *types.Struct:
		w.fields(t)
		w.methods(t)
	case *types.Interface:
		for embedded := range t.EmbeddedTypes() {
			w.walk(embedded)
		}
		w.methods(t)
	case *types.Signature:
		w.signature(t)
	case *types.Union:
		for term := range t.Terms() {
			w.walk(term.Type())
		}
	case *types.TypeParam:
		w.walk(t.Constraint())
	case *types.Tuple:
		for v := range t.Variables() {
			w.walk(v.Type())
		}
	default:
		w.composite(t)
	}
}

func (w *rootWalk) alias(t *types.Alias) {
	if !w.keep(t.Obj()) {
		w.list(t.TypeArgs())
		return
	}
	if origin := t.Origin(); origin != t {
		w.list(t.TypeArgs())
		w.walk(origin)
		return
	}
	w.params(t.TypeParams())
	w.walk(t.Rhs())
}

// fields reaches each exported or embedded field of a struct and its type: an
// unexported field that is no embedding is out of reach of code outside the package.
func (w *rootWalk) fields(st *types.Struct) {
	for field := range st.Fields() {
		if field.Exported() || field.Embedded() {
			w.keep(field)
			w.walk(field.Type())
		}
	}
}

func (w *rootWalk) named(t *types.Named) {
	if !w.keep(t.Obj()) {
		w.list(t.TypeArgs())
		return
	}
	if origin := t.Origin(); origin != t {
		w.list(t.TypeArgs())
		w.walk(origin)
		return
	}
	w.params(t.TypeParams())
	w.walk(t.Underlying())
	w.methods(t)
}

// methods reaches every method of the method sets of t and of a pointer to t, and
// what each one's signature, as selected on t, names.
func (w *rootWalk) methods(t types.Type) {
	for _, of := range []types.Type{t, types.NewPointer(t)} {
		for selection := range types.NewMethodSet(of).Methods() {
			if !selection.Obj().Exported() {
				continue
			}
			w.keep(selection.Obj())
			w.walk(selection.Type())
		}
	}
}

func (w *rootWalk) signature(t *types.Signature) {
	if recv := t.Recv(); recv != nil {
		w.walk(recv.Type())
	}
	w.params(t.RecvTypeParams())
	w.params(t.TypeParams())
	w.walk(t.Params())
	w.walk(t.Results())
}

func (w *rootWalk) composite(t types.Type) {
	switch t := t.(type) {
	case *types.Pointer:
		w.walk(t.Elem())
	case *types.Slice:
		w.walk(t.Elem())
	case *types.Array:
		w.walk(t.Elem())
	case *types.Chan:
		w.walk(t.Elem())
	case *types.Map:
		w.walk(t.Key())
		w.walk(t.Elem())
	}
}

func (w *rootWalk) params(list *types.TypeParamList) {
	for param := range list.TypeParams() {
		w.walk(param.Constraint())
	}
}

func (w *rootWalk) list(args *types.TypeList) {
	for arg := range args.Types() {
		w.walk(arg)
	}
}
