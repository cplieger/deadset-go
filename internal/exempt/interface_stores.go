package exempt

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/resolve"
)

// storeNode is one place the analysed program stores interface values in, keyed by
// where it is written: a field, a variable or a composite literal, or one parameter
// of one function, which holds every argument the program passes for it. A variable
// holding a function stands for the function: its parameter i holds what a call
// through the variable passes, and is the parameter of each function literal the
// program assigns to the variable ([storeWalk.bindLiteral]).
type storeNode struct {
	at    token.Position
	param int // the parameter's index, or placeNode
}

// placeNode marks a node that is no parameter, and resultNode the first result of a
// function: result i is resultNode - i.
const (
	placeNode  = -1
	resultNode = -2
)

// storedTypes is, per place of the analysed program that is an interface or holds one
// as its element or map value, the concrete types the program stores in it. A place
// also holds what every place it is filled from holds, which [storedTypes.reaching]
// resolves on first use.
type storedTypes struct {
	sites    *declarationSites
	typeArgs *facts.Instantiations
	callees  *facts.Callees
	direct   map[storeNode][]types.Type
	from     map[storeNode][]storeNode
	memo     map[storeNode]storeSet

	// called is every identifier a call names as its callee, and valued every
	// function or method of the program some other identifier uses as a value.
	called map[*ast.Ident]bool
	valued map[*types.Func]bool

	// buckets is every indirect result node a call or a function literal reads or
	// fills ([indirectResult]), and walked every call through a function value the
	// walk read, whose result nodes hold what its callees return ([storeWalk.callResults]).
	buckets map[storeNode]bool
	walked  map[*ast.CallExpr]bool

	// abstract is every interface method a call takes a result of.
	abstract map[*types.Func]bool

	// literalParams is the node of each parameter of a function literal the program
	// assigns to a variable.
	literalParams map[*types.Var]storeNode

	// own is the program's package paths, described the reflect handle each call
	// of reflect.TypeFor, reflect.TypeOf and reflect.ValueOf makes, at the call's
	// node, and handleFrom the links only a handle's reading follows
	// ([storedTypes.handles]).
	own        map[string]bool
	described  map[storeNode]reflectOrigin
	handleFrom map[storeNode][]storeNode
	handled    map[storeNode]heldHandles

	// linked is whether [storedTypes.link] has run, and everyOpen whether the walk
	// met code that may write any place: a statement of a kind it does not know, or
	// a pointer made from an unsafe.Pointer to a type holding interface values.
	linked    bool
	everyOpen bool
}

// openNode stands for the writes the walk does not read: [storeWalk.source] gives it
// for an operand the walk does not model, and [storedTypes.openUnseenWriters] and
// the walk link it into each place code the walk does not read may write. A node it
// reaches may hold a value no store records, so a reflective reading of it reaches
// every type ([storeSet.open]).
var openNode = storeNode{at: token.Position{Filename: "<open>"}, param: placeNode}

// panicked is the node of every value the program panics with, which a call of
// recover returns.
var panicked = storeNode{at: token.Position{Filename: "<panic>"}, param: placeNode}

// The builtins that hand a value from a panic to a deferred call, that build an
// empty value, and that copy elements between containers.
const (
	builtinPanic   = "panic"
	builtinRecover = "recover"
	builtinMake    = "make"
	builtinNew     = "new"
	builtinCopy    = "copy"
)

// storeSet is what one node holds: the concrete types stored in it or in a node it
// is filled from, and whether [openNode] is among those nodes, so that the types are
// a part of what it may hold rather than the whole.
type storeSet struct {
	types []types.Type
	open  bool
}

// storedValue is what one expression carries into a place: a concrete type, the node
// whose values it carries, or both for a container of interface values.
type storedValue struct {
	concrete types.Type
	from     *storeNode
}

// storeWalk reads the stores of one declaration against the function that encloses
// them.
type storeWalk struct {
	*storedTypes
	info *types.Info
	fn   *types.Func
}

// newStoredTypes starts the stores of one program, which the flow graph's walk reads
// ([storeWalk.visit]): a field's value in a composite literal, the right side of an
// assignment or a declaration, an element of a composite literal of a slice, array or
// map type, an argument of append onto it, the right side of an assignment to an
// index of it, and an argument a call passes for a parameter. A stored
// interface-typed parameter stands for every argument the program's calls pass for
// it, and a parameter no call passes adds nothing.
func newStoredTypes(sites *declarationSites, typeArgs *facts.Instantiations, callees *facts.Callees, own map[string]bool) *storedTypes {
	return &storedTypes{
		sites:    sites,
		typeArgs: typeArgs,
		callees:  callees,
		direct:   make(map[storeNode][]types.Type),
		from:     make(map[storeNode][]storeNode),
		memo:     make(map[storeNode]storeSet),
		called:   make(map[*ast.Ident]bool),
		valued:   make(map[*types.Func]bool),
		abstract: make(map[*types.Func]bool),
		buckets:  make(map[storeNode]bool),
		walked:   make(map[*ast.CallExpr]bool),

		literalParams: make(map[*types.Var]storeNode),

		own:        own,
		described:  make(map[storeNode]reflectOrigin),
		handleFrom: make(map[storeNode][]storeNode),
		handled:    make(map[storeNode]heldHandles),
	}
}

// link joins the stores once every declaration is read: the results of functions
// used as values, and of the implementations of interface methods a call takes a
// result of. Every node and link is made by then, so a reading after it adds none.
func (s *storedTypes) link(in *Program) {
	s.linkIndirect()
	named, generic := programNamedTypes(in)
	s.linkImplementations(in.Facts.Readings(), named, generic)
	s.openUnseenWriters(in, slices.Concat(named, generic))
	s.linked = true
}

// openUnseenWriters leaves open every place code the walk does not read may write,
// by the closed list of ways Go lets such code reach one: a dynamic call, which may
// reach a function used as a value or a method of a type converted to an interface,
// reflection on a converted value ([storeWalk.openSettable]) and another module
// ([storeWalk.openPublished]). The walk opens the rest where it reads them: an address
// taken, a container boxed, sliced, sent or handed on, and a conversion.
func (s *storedTypes) openUnseenWriters(in *Program, named []*types.Named) {
	w := &storeWalk{storedTypes: s}
	for fn := range s.valued {
		w.openParameters(fn)
	}
	settable := make(map[string]bool)
	for i := range in.allConversions {
		from := in.allConversions[i].From
		if types.IsInterface(from) {
			continue
		}
		for _, fn := range methodsOf(from) {
			w.openParameters(fn)
		}
		w.openSettable(from, false, settable)
	}
	w.openPublished(in, named)
}

// openPublished leaves open what another module may write in a package it may
// import: each parameter of an exported function or method, and each exported
// variable and exported field of an exported struct type, holding interface values.
func (w *storeWalk) openPublished(in *Program, named []*types.Named) {
	for _, p := range in.Facts.Program() {
		if p.Types != nil && published(p.Types) {
			w.openPublishedScope(p.Types.Scope())
		}
	}
	for _, t := range named {
		if t.Obj().Pkg() != nil && published(t.Obj().Pkg()) && t.Obj().Exported() {
			w.openPublishedType(t)
		}
	}
}

// openPublishedScope is [storeWalk.openPublished] for the functions and variables
// of one package.
func (w *storeWalk) openPublishedScope(scope *types.Scope) {
	for _, name := range scope.Names() {
		switch obj := scope.Lookup(name).(type) {
		case *types.Func:
			if obj.Exported() {
				w.openParameters(obj)
			}
		case *types.Var:
			if obj.Exported() && holdsInterface(obj.Type()) {
				w.link(storeNode{at: w.sites.of(obj), param: placeNode}, openNode)
			}
		}
	}
}

// openPublishedType is [storeWalk.openPublished] for the methods and fields of one
// exported type.
func (w *storeWalk) openPublishedType(t *types.Named) {
	for fn := range t.Methods() {
		if fn.Exported() {
			w.openParameters(fn)
		}
	}
	st, isStruct := t.Underlying().(*types.Struct)
	if !isStruct {
		return
	}
	for field := range st.Fields() {
		if field.Exported() && holdsInterface(field.Type()) {
			w.link(w.field(field), openNode)
		}
	}
}

// published reports whether another module may import pkg: it is no command and
// no internal package.
func published(pkg *types.Package) bool {
	return pkg.Name() != "main" && !slices.Contains(strings.Split(pkg.Path(), "/"), "internal")
}

// methodsOf is every method a value of type t, or a pointer to it, has, promoted
// ones included.
func methodsOf(t types.Type) []*types.Func {
	if _, isPointer := types.Unalias(t).Underlying().(*types.Pointer); !isPointer {
		t = types.NewPointer(t)
	}
	set := types.NewMethodSet(t)
	found := make([]*types.Func, 0, set.Len())
	for selection := range set.Methods() {
		if fn, isFunc := selection.Obj().(*types.Func); isFunc {
			found = append(found, fn)
		}
	}
	return found
}

// openParameters leaves open each parameter of fn that holds interface values.
func (w *storeWalk) openParameters(fn *types.Func) {
	params := fn.Signature().Params()
	for i := range params.Len() {
		switch {
		case !holdsInterface(params.At(i).Type()):
			continue
		case fn.Signature().Variadic() && i == params.Len()-1:
			w.link(storeNode{at: w.sites.of(params.At(i)), param: placeNode}, openNode)
			continue
		}
		w.link(storeNode{at: w.sites.of(fn), param: i}, openNode)
		w.link(storeNode{at: w.sites.of(fn.Origin()), param: i}, openNode)
	}
}

// openSettable leaves open each field holding interface values that code handed a
// value of type t can set through reflection: every one of a struct reached through
// a pointer or a slice element, or held by value in one, and every container field,
// whose elements are settable wherever the container is reached. addressable is
// whether a struct reached is; seen holds each type and state walked.
func (w *storeWalk) openSettable(t types.Type, addressable bool, seen map[string]bool) {
	key := fmt.Sprint(addressable, w.sites.identity(t))
	if seen[key] {
		return
	}
	seen[key] = true
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Pointer:
		w.openSettable(u.Elem(), true, seen)
	case *types.Slice:
		w.openSettable(u.Elem(), true, seen)
	case *types.Array:
		w.openSettable(u.Elem(), addressable, seen)
	case *types.Map:
		w.openSettable(u.Elem(), false, seen)
	case *types.Struct:
		for field := range u.Fields() {
			if addressable && holdsInterface(field.Type()) || holdsInterfaceElements(field.Type()) {
				w.link(w.field(field), openNode)
			}
			w.openSettable(field.Type(), addressable, seen)
		}
	}
}

// declares reports whether the program declares fn, whose body the walk reads.
func (w *storeWalk) declares(fn *types.Func) bool {
	return fn.Pkg() != nil && w.own[fn.Pkg().Path()]
}

// escapes leaves open the container one expression names, whose value reaches a
// place the walk does not follow, which may write its elements.
func (w *storeWalk) escapes(value ast.Expr) {
	if t := w.info.TypeOf(value); t != nil && holdsInterfaceElements(t) {
		w.openTargets(value)
	}
}

// conversion joins the places one conversion lets a write reach under another type:
// the fields of two struct types it converts between, through pointers or not, hold
// the same values. A pointer it makes from an unsafe.Pointer may point to any place,
// so where it points to a type holding interface values every place is left open.
func (w *storeWalk) conversion(call *ast.CallExpr) {
	fun, known := w.info.Types[call.Fun]
	if !known || !fun.IsType() || len(call.Args) != 1 {
		return
	}
	from := w.info.TypeOf(call.Args[0])
	if from == nil {
		return
	}
	if basic, isBasic := types.Unalias(from).Underlying().(*types.Basic); isBasic && basic.Kind() == types.UnsafePointer {
		if holdsInterfaceWithin(fun.Type, make(map[types.Type]bool)) {
			w.everyOpen = true
		}
		return
	}
	w.joinTypes(baseOf(from), baseOf(fun.Type))
}

// baseOf is the underlying type t points to through any pointers, or t's own.
func baseOf(t types.Type) types.Type {
	for {
		pointer, isPointer := types.Unalias(t).Underlying().(*types.Pointer)
		if !isPointer {
			return types.Unalias(t).Underlying()
		}
		t = pointer.Elem()
	}
}

// joinTypes links, both ways, each pair of fields holding interface values that two
// identical types a conversion joins declare apart: the fields of two struct types,
// and of struct types with no name they hold, at any depth. A defined type is one
// declaration on both sides.
func (w *storeWalk) joinTypes(a, b types.Type) {
	switch ua := types.Unalias(a).(type) {
	case *types.Struct:
		ub, isStruct := types.Unalias(b).(*types.Struct)
		if !isStruct || ua == ub || ua.NumFields() != ub.NumFields() {
			return
		}
		for i := range ua.NumFields() {
			fa, fb := ua.Field(i), ub.Field(i)
			if holdsInterface(fa.Type()) {
				w.share(w.field(fa), w.field(fb))
			}
			w.joinTypes(fa.Type(), fb.Type())
		}
	case *types.Map:
		if ub, isMap := types.Unalias(b).(*types.Map); isMap {
			w.joinTypes(ua.Key(), ub.Key())
			w.joinTypes(ua.Elem(), ub.Elem())
		}
	case interface{ Elem() types.Type }: // a pointer, slice, array or channel
		if ub, has := types.Unalias(b).(interface{ Elem() types.Type }); has {
			w.joinTypes(ua.Elem(), ub.Elem())
		}
	}
}

// holdsInterfaceWithin reports whether a value of type t holds an interface value at
// any depth, through fields, elements and pointers; seen holds the defined types
// walked.
func holdsInterfaceWithin(t types.Type, seen map[types.Type]bool) bool {
	if named, isNamed := types.Unalias(t).(*types.Named); isNamed {
		if seen[named] {
			return false
		}
		seen[named] = true
	}
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Interface:
		return true
	case *types.Struct:
		for field := range u.Fields() {
			if holdsInterfaceWithin(field.Type(), seen) {
				return true
			}
		}
	case *types.Map:
		return holdsInterfaceWithin(u.Key(), seen) || holdsInterfaceWithin(u.Elem(), seen)
	case interface{ Elem() types.Type }:
		return holdsInterfaceWithin(u.Elem(), seen)
	}
	return false
}

func isAbstract(fn *types.Func) bool {
	recv := fn.Signature().Recv()
	return recv != nil && types.IsInterface(recv.Type())
}

// linkImplementations fills each interface-typed result of an interface method a call
// takes a result of from the same result of every method of the program's defined
// types implementing it, and of each generic type's method that may implement it
// once instantiated ([genericImplementation]), because the call stands for each of
// them, and leaves it open, because a type the program does not declare may
// implement it too.
func (s *storedTypes) linkImplementations(readings *facts.Readings, named, generic []*types.Named) {
	methods := slices.SortedFunc(maps.Keys(s.abstract), func(a, b *types.Func) int { return cmp.Compare(a.Pos(), b.Pos()) })
	w := &storeWalk{storedTypes: s}
	for _, method := range methods {
		if iface, returns := returnsInterface(method); returns {
			w.linkMethod(readings, method, iface, named, generic)
		}
	}
}

func (w *storeWalk) linkMethod(readings *facts.Readings, method *types.Func, iface *types.Interface, named, generic []*types.Named) {
	results := method.Signature().Results()
	for i := range results.Len() {
		if holdsInterface(results.At(i).Type()) {
			w.link(w.result(method, i), openNode)
		}
	}
	for _, t := range named {
		if impl, implements := implementation(readings, t, iface, method); implements {
			w.linkResults(method, impl)
		}
	}
	for _, t := range generic {
		if impl, may := genericImplementation(t, method); may {
			w.linkResults(method, impl)
		}
	}
}

// returnsInterface is the interface one interface method is declared by, where the
// method is written in a file and one of its results is an interface.
func returnsInterface(method *types.Func) (*types.Interface, bool) {
	iface, isInterface := method.Signature().Recv().Type().Underlying().(*types.Interface)
	if !method.Pos().IsValid() || !isInterface {
		return nil, false
	}
	return iface, slices.ContainsFunc(slices.Collect(method.Signature().Results().Variables()),
		func(v *types.Var) bool { return holdsInterface(v.Type()) })
}

// linkResults fills each interface-typed result of one interface method from the same
// result of one implementation.
func (w *storeWalk) linkResults(method, impl *types.Func) {
	results := method.Signature().Results()
	for i := range results.Len() {
		if holdsInterface(results.At(i).Type()) {
			w.link(w.result(method, i), w.result(impl, i))
		}
	}
}

// implementation is the method of t, or of a pointer to it, that implements one
// method of iface, where either implements iface.
func implementation(readings *facts.Readings, t *types.Named, iface *types.Interface, method *types.Func) (*types.Func, bool) {
	for _, held := range []types.Type{t, types.NewPointer(t)} {
		if !readings.Implements(held, iface) {
			continue
		}
		obj, _, _ := types.LookupFieldOrMethod(held, false, method.Pkg(), method.Name())
		impl, isFunc := obj.(*types.Func)
		return impl, isFunc
	}
	return nil, false
}

// genericImplementation is the method of generic type t, its own or promoted from an
// embedded field, of a value or a pointer, that may implement one interface method
// once t is instantiated: one of the same name, reachable from the method's
// package, with as many results. Whether an instantiation implements the
// interface is not asked, so a method that may stands for one that does.
func genericImplementation(t *types.Named, method *types.Func) (*types.Func, bool) {
	obj, _, _ := types.LookupFieldOrMethod(t, true, method.Pkg(), method.Name())
	m, isFunc := obj.(*types.Func)
	if !isFunc || m.Signature().Results().Len() != method.Signature().Results().Len() {
		return nil, false
	}
	return m, true
}

// programNamedTypes is every defined type the analysed program declares at package
// level that is not an interface, in package and then name order: the non-generic
// ones, then the generic ones.
func programNamedTypes(in *Program) (found, generic []*types.Named) {
	for _, p := range in.Facts.Program() {
		if p.Types == nil {
			continue
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			typeName, isType := scope.Lookup(name).(*types.TypeName)
			if !isType || typeName.IsAlias() {
				continue
			}
			named, isNamed := typeName.Type().(*types.Named)
			switch {
			case !isNamed || types.IsInterface(named):
			case named.TypeParams().Len() == 0:
				found = append(found, named)
			default:
				generic = append(generic, named)
			}
		}
	}
	return found, generic
}

// indirectResult is the node of result i of a call, with n results, through a
// function value: it holds what every function or method of the program used as a
// value returns there, because which one the value is the analysis does not follow,
// and it is open, since a function the program does not declare may be the value
// too.
func indirectResult(i, n int) storeNode {
	return storeNode{at: token.Position{Filename: "<indirect>", Line: n}, param: resultNode - i}
}

// literalResults is the node of result i of a call, with n results, that may call a
// function literal the analysis does not resolve: it holds what every function
// literal not called where it is written returns there. Only a call
// [facts.Callees.Of] cannot resolve reads it, so a literal reaches no call that is
// known to call something else.
func literalResults(i, n int) storeNode {
	return storeNode{at: token.Position{Filename: "<indirect literal>", Line: n}, param: resultNode - i}
}

// bucket is node, an [indirectResult] or a [literalResults], for a walk that reads
// or fills it, recorded so that the link step leaves it open.
func (w *storeWalk) bucket(node storeNode) storeNode {
	w.buckets[node] = true
	return node
}

// linkIndirect fills each indirect result node from the results of every function
// or method of the program used as a value, and leaves each open, as it does a
// handle whose making the stores do not follow ([untrackedHandle]).
func (s *storedTypes) linkIndirect() {
	w := &storeWalk{storedTypes: s}
	for fn := range s.valued {
		results := fn.Signature().Results()
		for i := range results.Len() {
			if holdsInterface(results.At(i).Type()) {
				w.link(w.bucket(indirectResult(i, results.Len())), w.result(fn, i))
			}
		}
	}
	for node := range s.buckets {
		w.link(node, openNode)
	}
	w.link(untrackedHandle, openNode)
}

// enclosingFunc is the function one declaration declares, and nil for any other.
func enclosingFunc(info *types.Info, decl ast.Decl) *types.Func {
	fd, isFunc := decl.(*ast.FuncDecl)
	if !isFunc {
		return nil
	}
	fn, _ := info.Defs[fd.Name].(*types.Func)
	return fn
}

// of is the types the program stores in one field, and nil for a field that holds
// no interface.
func (s *storedTypes) of(field *types.Var) []types.Type {
	if s == nil || !holdsInterface(field.Type()) {
		return nil
	}
	return s.reaching(storeNode{at: s.sites.of(field), param: placeNode})
}

// fieldOpen reports whether one field that holds interface values may hold a value
// the stores do not follow ([openNode]).
func (s *storedTypes) fieldOpen(field *types.Var) bool {
	if s == nil || !holdsInterface(field.Type()) {
		return false
	}
	return s.solve(storeNode{at: s.sites.of(field), param: placeNode}).open
}

// argument is the types the program stores in the value one argument expression
// carries, where that value is a slice, an array or a map holding interface values:
// a composite literal, a field, or a variable, a parameter of fn among them.
func (s *storedTypes) argument(info *types.Info, fn *types.Func, arg ast.Expr) []types.Type {
	if s == nil {
		return nil
	}
	w := &storeWalk{storedTypes: s, info: info, fn: fn}
	node, carries := w.carrier(arg)
	if !carries {
		return nil
	}
	return s.reaching(node)
}

// value is the concrete types one interface-typed argument expression carries: what
// the program stores in the variable it names, or returns from the function whose
// call it is, and nil for anything else.
func (s *storedTypes) value(info *types.Info, fn *types.Func, arg ast.Expr) []types.Type {
	return s.valueSet(info, fn, arg).types
}

// valueSet is [storedTypes.value] with whether the value may also be one the stores
// do not follow, which an operand the stores do not cover at all is.
func (s *storedTypes) valueSet(info *types.Info, fn *types.Func, arg ast.Expr) storeSet {
	if s == nil {
		return storeSet{open: true}
	}
	if t := info.TypeOf(arg); t == nil || !types.IsInterface(t) {
		return storeSet{open: true}
	}
	w := &storeWalk{storedTypes: s, info: info, fn: fn}
	if held := w.valueOf(arg); held.from != nil {
		return s.solve(*held.from)
	}
	return storeSet{open: true}
}

// held is [storedTypes.value] for an argument that names no parameter of fn: what a
// local or a call carries, which no caller's argument records at its own site.
func (s *storedTypes) held(info *types.Info, fn *types.Func, arg ast.Expr) []types.Type {
	if s == nil {
		return nil
	}
	w := &storeWalk{storedTypes: s, info: info, fn: fn}
	if _, isParam := w.declaredParameter(parameterNamed(info, arg)); isParam {
		return nil
	}
	return s.value(info, fn, arg)
}

// reaching is every concrete type stored in one node or in a node it is filled from,
// each once, a type built from type parameters followed by the type arguments the
// program instantiates them with.
func (s *storedTypes) reaching(n storeNode) []types.Type {
	return s.solve(n).types
}

// solve is what one node holds ([storeSet]), read once the link step has run.
func (s *storedTypes) solve(n storeNode) storeSet {
	if held, known := s.memo[n]; known {
		return held
	}
	found := storeSet{open: s.everyOpen}
	keys := make(map[string]bool)
	seen := map[storeNode]bool{n: true}
	queue := []storeNode{n}
	for len(queue) > 0 {
		one := queue[0]
		queue = queue[1:]
		found.open = found.open || one == openNode
		for _, t := range s.direct[one] {
			found.types = s.withBindings(found.types, keys, t)
		}
		for _, source := range s.from[one] {
			if !seen[source] {
				seen[source] = true
				queue = append(queue, source)
			}
		}
	}
	s.memo[n] = found
	return found
}

// withBindings appends t and the type arguments its type parameters are
// instantiated with to found, each type keys does not yet hold. Two types are one
// only where they are one declaration ([declarationSites.identity]): two struct types
// spelled alike and declared apart hold distinct fields.
func (s *storedTypes) withBindings(found []types.Type, keys map[string]bool, t types.Type) []types.Type {
	for _, bound := range append([]types.Type{t}, bindings(s.typeArgs, t)...) {
		if key := s.sites.identity(bound); !keys[key] {
			keys[key] = true
			found = append(found, bound)
		}
	}
	return found
}

// identity is the key of one type as a declaration: its spelling, then the site of
// each defined type its literal form names, with that type's arguments, and of each
// field of a struct type with no name it holds. Two struct types spelled alike and
// declared apart, or two defined types of one name declared in two functions, get
// two keys. The walk stops at a defined type, through which alone a type refers to
// itself, so the key is finite.
func (d *declarationSites) identity(t types.Type) string {
	var b strings.Builder
	b.WriteString(resolve.Spell(t, nil))
	d.writeIdentity(&b, t)
	return b.String()
}

// writeIdentity writes the sites [declarationSites.identity] reads of t.
func (d *declarationSites) writeIdentity(b *strings.Builder, t types.Type) {
	switch u := types.Unalias(t).(type) {
	case *types.Named:
		b.WriteString("|" + d.of(u.Obj()).String())
		for arg := range u.TypeArgs().Types() {
			d.writeIdentity(b, arg)
		}
	case *types.TypeParam:
		b.WriteString("|" + d.of(u.Obj()).String())
	case *types.Struct:
		for field := range u.Fields() {
			b.WriteString("|" + d.of(field).String())
			d.writeIdentity(b, field.Type())
		}
	case *types.Map:
		d.writeIdentity(b, u.Key())
		d.writeIdentity(b, u.Elem())
	case interface{ Elem() types.Type }: // a pointer, slice, array or channel
		d.writeIdentity(b, u.Elem())
	}
}

// holdsInterface reports whether a place of type t stores interface values: t is an
// interface, or a slice, an array or a map whose element is one.
func holdsInterface(t types.Type) bool {
	if types.IsInterface(t) {
		return true
	}
	return holdsInterfaceElements(t)
}

// holdsInterfaceElements reports whether t is a slice, an array or a map whose
// element is an interface.
func holdsInterfaceElements(t types.Type) bool {
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Slice:
		return types.IsInterface(u.Elem())
	case *types.Array:
		return types.IsInterface(u.Elem())
	case *types.Map:
		return types.IsInterface(u.Elem())
	}
	return false
}

// visit reads the stores one node makes, stack holding the nodes above it: a return
// returns from the innermost function literal holding it, or else from the declared
// function.
func (w *storeWalk) visit(n ast.Node, stack []ast.Node) {
	switch n := n.(type) {
	case ast.Stmt:
		w.statement(n, stack)
	case ast.Expr:
		w.expression(n, stack)
	case *ast.ValueSpec:
		w.valueSpec(n)
	}
}

// statement reads the stores one statement makes, decided for every kind of
// statement: a kind that stores nothing of its own leaves the walk to its parts,
// and a kind the walk does not know leaves every place open
// ([TestStoreWalkDecidesEveryKind] holds the cases to the kinds go/ast declares).
func (w *storeWalk) statement(n ast.Stmt, stack []ast.Node) {
	switch n := n.(type) {
	case *ast.AssignStmt:
		w.assign(n)
	case *ast.ReturnStmt:
		w.returned(n, innermostLiteral(stack))
	case *ast.RangeStmt:
		w.rangedHandles(n)
		w.openTargets(n.Key, n.Value)
	case *ast.CaseClause:
		w.openImplicit(n)
	case *ast.SendStmt:
		w.escapes(n.Value)
	case *ast.DeclStmt, *ast.EmptyStmt, *ast.LabeledStmt, *ast.ExprStmt, *ast.IncDecStmt,
		*ast.GoStmt, *ast.DeferStmt, *ast.BranchStmt, *ast.BlockStmt, *ast.IfStmt,
		*ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.CommClause, *ast.SelectStmt, *ast.ForStmt:
	case *ast.BadStmt:
		w.everyOpen = true
	default:
		w.everyOpen = true
	}
}

// expression reads the stores one expression makes and the places it lets code the
// walk does not read write to: the address of a place taken, by the operator or by a
// call of a method with a pointer receiver, and a slice of a container, which shares
// its backing array.
func (w *storeWalk) expression(n ast.Expr, stack []ast.Node) {
	switch n := n.(type) {
	case *ast.CompositeLit:
		w.compositeLit(n)
	case *ast.CallExpr:
		w.call(n)
		w.callResults(n)
		w.conversion(n)
		if name := calleeIdent(n.Fun); name != nil {
			w.called[name] = true
		}
	case *ast.FuncLit:
		w.funcLiteral(n, stack)
	case *ast.Ident:
		if fn, isFunc := w.info.Uses[n].(*types.Func); isFunc && !w.called[n] {
			w.valued[fn] = true
		}
	case *ast.UnaryExpr:
		if n.Op == token.AND {
			w.openTargets(n.X)
		}
	case *ast.SelectorExpr:
		if selection := w.info.Selections[n]; selection != nil && addressesOperand(selection, w.info.TypeOf(n.X)) {
			w.openTargets(n.X)
		}
	case *ast.SliceExpr:
		w.openTargets(n.X)
	}
}

// addressesOperand reports whether a method selection on an operand of type t takes
// the operand's address: a method with a pointer receiver selected on a value.
func addressesOperand(selection *types.Selection, t types.Type) bool {
	fn, isFunc := selection.Obj().(*types.Func)
	if !isFunc || selection.Kind() == types.FieldVal || t == nil {
		return false
	}
	_, pointerReceiver := fn.Signature().Recv().Type().(*types.Pointer)
	_, pointerOperand := types.Unalias(t).Underlying().(*types.Pointer)
	return pointerReceiver && !pointerOperand
}

// innermostLiteral is the function literal nearest above a node, nil where none is.
func innermostLiteral(stack []ast.Node) *ast.FuncLit {
	for _, n := range slices.Backward(stack) {
		if lit, isLiteral := n.(*ast.FuncLit); isLiteral {
			return lit
		}
	}
	return nil
}

// calledInPlace reports whether lit, whose ancestors are stack, is the function a
// call calls where the literal is written, through any parentheses around it.
func calledInPlace(lit *ast.FuncLit, stack []ast.Node) bool {
	for _, n := range slices.Backward(stack) {
		if _, isParen := n.(*ast.ParenExpr); isParen {
			continue
		}
		call, isCall := n.(*ast.CallExpr)
		return isCall && ast.Unparen(call.Fun) == lit
	}
	return false
}

// openTargets leaves each place among exprs that holds interface values open: the
// target of a range clause, whose element the stores do not follow, and a variable,
// a field or an element of a container whose address is taken, which a write through
// the pointer may fill.
func (w *storeWalk) openTargets(exprs ...ast.Expr) {
	for _, expr := range exprs {
		if expr == nil {
			continue
		}
		if node, _, holds := w.target(expr); holds {
			w.link(node, openNode)
		}
	}
}

// openImplicit leaves open the interface-typed variable a type switch case declares,
// which holds the switched value.
func (w *storeWalk) openImplicit(clause *ast.CaseClause) {
	v, isVar := w.info.Implicits[clause].(*types.Var)
	if isVar && types.IsInterface(v.Type()) {
		w.link(storeNode{at: w.sites.of(v), param: placeNode}, openNode)
	}
}

// returned reads the values one return statement stores in the interface-typed
// results of the function it returns from, the declared function or lit: each operand,
// and each named result, which a return without operands returns.
func (w *storeWalk) returned(ret *ast.ReturnStmt, lit *ast.FuncLit) {
	results, node, returns := w.returnSlots(lit)
	if !returns {
		return
	}
	for i := range results.Len() {
		if v := results.At(i); v.Name() != "" && holdsInterface(v.Type()) {
			w.link(node(i), storeNode{at: w.sites.of(v), param: placeNode})
		}
	}
	if len(ret.Results) == 1 && results.Len() > 1 {
		w.returnedCall(results, node, ret.Results[0])
		return
	}
	if len(ret.Results) != results.Len() {
		return
	}
	for i, value := range ret.Results {
		if t := results.At(i).Type(); holdsInterface(t) {
			w.storeInto(node(i), t, value)
		}
	}
}

// returnSlots is the results of the function a return statement returns from, with
// the node of each: lit's where a function literal holds the statement, and else the
// declared function's.
func (w *storeWalk) returnSlots(lit *ast.FuncLit) (*types.Tuple, func(int) storeNode, bool) {
	if lit != nil {
		sig, typed := w.info.TypeOf(lit).(*types.Signature)
		if !typed {
			return nil, nil, false
		}
		return sig.Results(), func(i int) storeNode { return w.literalResult(lit, i) }, true
	}
	if w.fn == nil {
		return nil, nil, false
	}
	return w.fn.Signature().Results(), func(i int) storeNode { return w.result(w.fn, i) }, true
}

// returnedCall reads the values a return statement whose one operand is a call of
// several results stores in the results that hold interface values: each result of
// the call at the same position.
func (w *storeWalk) returnedCall(results *types.Tuple, node func(int) storeNode, value ast.Expr) {
	held, nodes, resolved := w.tupleOf(value, results.Len())
	if !resolved {
		return
	}
	for i := range results.Len() {
		if t := results.At(i).Type(); holdsInterface(t) {
			w.storeResult(node(i), t, held.At(i).Type(), nodes[i])
		}
	}
}

// tupleOf is the result types and the result nodes of a call of n results that
// expr is.
func (w *storeWalk) tupleOf(expr ast.Expr, n int) (*types.Tuple, []storeNode, bool) {
	call, isCall := ast.Unparen(expr).(*ast.CallExpr)
	if !isCall {
		return nil, nil, false
	}
	held, isTuple := w.info.TypeOf(call).(*types.Tuple)
	nodes, resolved := w.resultsOf(call)
	if !isTuple || !resolved || held.Len() != n || len(nodes) != n {
		return nil, nil, false
	}
	return held, nodes, true
}

// storeResult reads what one result of a call, of type result at node, stores in a
// node of type t: a node holding interface elements holds the result's elements, and
// an interface the result's concrete type, with the elements of a container.
func (w *storeWalk) storeResult(node storeNode, t, result types.Type, from storeNode) {
	switch {
	case holdsInterfaceElements(t):
		w.share(node, from)
	case types.IsInterface(result):
		w.link(node, from)
	case holdsInterfaceElements(result):
		w.store(node, storedValue{concrete: result, from: &from})
	default:
		w.store(node, storedValue{concrete: result})
	}
}

// result is the node of one result of one function.
func (w *storeWalk) result(fn *types.Func, i int) storeNode {
	return storeNode{at: w.sites.of(fn), param: resultNode - i}
}

// local is the node of an interface-typed variable one name declares or assigns,
// a parameter and a field excepted.
func (w *storeWalk) local(expr ast.Expr) (storeNode, bool) {
	id, isIdent := ast.Unparen(expr).(*ast.Ident)
	if !isIdent {
		return storeNode{}, false
	}
	v, isVar := w.info.ObjectOf(id).(*types.Var)
	if !isVar || v.IsField() || !types.IsInterface(v.Type()) {
		return storeNode{}, false
	}
	if _, isParam := w.parameter(v); isParam {
		return storeNode{}, false
	}
	return storeNode{at: w.sites.of(v), param: placeNode}, true
}

// fromCall reads the stores one assignment of a single call of several results
// makes: each result, into the interface-typed variable, the place or the index of a
// container at the same position; an assignment of several values from anything
// else leaves each interface-typed target open.
func (w *storeWalk) fromCall(lhs []ast.Expr, rhs ast.Expr) {
	held, results, resolved := w.tupleOf(rhs, len(lhs))
	if !resolved {
		// A comma-ok read, a receive or an assertion, which the stores do not follow.
		for _, target := range lhs {
			if node, t, holds := w.target(target); holds && holdsInterface(t) {
				w.link(node, openNode)
			}
		}
		return
	}
	for i, target := range lhs {
		if node, t, holds := w.target(target); holds {
			w.storeResult(node, t, held.At(i).Type(), results[i])
		}
	}
}

// target is the node one assignment's left side stores into, with its type, where it
// holds interface values: an interface-typed variable or parameter, whose node the
// reads of the parameter read too, a package's variable it qualifies, a place, or an
// index of a container of interface values, whose element the type is. A write to
// any other place, through a pointer or into a container no place names, reaches
// what only an expression [storeWalk.source] reads as open names.
func (w *storeWalk) target(lhs ast.Expr) (storeNode, types.Type, bool) {
	if node, isLocal := w.local(lhs); isLocal {
		return node, w.info.TypeOf(lhs), true
	}
	if v := parameterNamed(w.info, lhs); v != nil && types.IsInterface(v.Type()) {
		if node, isParam := w.parameter(v); isParam {
			return node, v.Type(), true
		}
	}
	if sel, isSelector := ast.Unparen(lhs).(*ast.SelectorExpr); isSelector && w.info.Selections[sel] == nil {
		if v, isVar := w.info.Uses[sel.Sel].(*types.Var); isVar && holdsInterface(v.Type()) {
			return storeNode{at: w.sites.of(v), param: placeNode}, v.Type(), true
		}
	}
	if index, indexed := ast.Unparen(lhs).(*ast.IndexExpr); indexed {
		node, holds := w.container(index.X)
		return node, w.info.TypeOf(lhs), holds
	}
	node, t, isPlace := w.place(lhs)
	return node, t, isPlace && holdsInterface(t)
}

// resultsOf is the result nodes of one call: of the function it names, of the
// function literal it calls where the literal is written, or of the call itself,
// which [storeWalk.callResults] fills from the function values it may call through.
// A result of a function the program does not declare is [openNode].
func (w *storeWalk) resultsOf(call *ast.CallExpr) ([]storeNode, bool) {
	if callee, isFunc := resolveObject(w.info, call.Fun).(*types.Func); isFunc {
		nodes := make([]storeNode, callee.Signature().Results().Len())
		for i := range nodes {
			nodes[i] = w.calleeResult(callee, i)
		}
		return nodes, true
	}
	sig, isSignature := w.signatureOf(call)
	if !isSignature {
		return nil, false
	}
	nodes := make([]storeNode, sig.Results().Len())
	lit, inPlace := ast.Unparen(call.Fun).(*ast.FuncLit)
	for i := range nodes {
		switch {
		case inPlace:
			nodes[i] = w.literalResult(lit, i)
		case w.linked && !w.walked[call]:
			// A call no declaration the walk read holds: what any function value
			// returns there.
			nodes[i] = indirectResult(i, len(nodes))
		default:
			nodes[i] = storeNode{at: w.sites.position(call.Lparen), param: resultNode - i}
		}
	}
	return nodes, true
}

// signatureOf is the signature of the function value one call calls.
func (w *storeWalk) signatureOf(call *ast.CallExpr) (*types.Signature, bool) {
	t := w.info.TypeOf(call.Fun)
	if t == nil {
		return nil, false
	}
	sig, isSignature := t.Underlying().(*types.Signature)
	return sig, isSignature
}

// calleeResult is the node of result i of one function a call names: its own where
// the program declares it or it is an interface method, which holds what the
// program's implementations return and is open ([storedTypes.linkImplementations]),
// and [openNode] for a function of another package, whose returns the walk does not
// read.
func (w *storeWalk) calleeResult(callee *types.Func, i int) storeNode {
	if !isAbstract(callee) && (callee.Pkg() == nil || !w.own[callee.Pkg().Path()]) {
		return openNode
	}
	return w.result(callee, i)
}

// callResults fills the result nodes of one call through a function value: from the
// indirect results ([indirectResult]), from each function [facts.Callees.Of] says
// it calls, and, where the call may reach a function value the analysis does not
// know, from what the function literals return ([literalResults]). A call that names
// its function is read by [storeWalk.resultsOf] alone; one that calls a function
// literal where the literal is written holds the indirect results too
// ([storeWalk.funcLiteral]). It registers the interface method a call names, whose
// implementations the link step joins.
func (w *storeWalk) callResults(call *ast.CallExpr) {
	if callee, isFunc := resolveObject(w.info, call.Fun).(*types.Func); isFunc {
		if isAbstract(callee) {
			w.abstract[callee] = true
		}
		return
	}
	if _, inPlace := ast.Unparen(call.Fun).(*ast.FuncLit); inPlace {
		return
	}
	sig, isSignature := w.signatureOf(call)
	if !isSignature {
		return
	}
	w.walked[call] = true
	nodes, _ := w.resultsOf(call)
	callees, dynamic := w.callees.Of(w.info, call)
	for _, callee := range callees {
		if isAbstract(callee.Fn) {
			w.abstract[callee.Fn] = true
		}
	}
	w.fillResults(nodes, sig.Results(), callees, dynamic)
	if callsBuiltin(w.info, call, builtinRecover) && len(nodes) == 1 {
		w.link(nodes[0], panicked)
	}
}

// fillResults is [storeWalk.callResults] for the result nodes of one call of results,
// which may call callees and, where dynamic, a function value the analysis does not
// know.
func (w *storeWalk) fillResults(nodes []storeNode, results *types.Tuple, callees []facts.Callee, dynamic bool) {
	for i := range results.Len() {
		if !holdsInterface(results.At(i).Type()) {
			continue
		}
		w.link(nodes[i], w.bucket(indirectResult(i, results.Len())))
		for _, callee := range callees {
			w.link(nodes[i], w.calleeResult(callee.Fn, i))
		}
		if dynamic {
			w.link(nodes[i], w.bucket(literalResults(i, results.Len())))
		}
	}
}

// funcLiteral reads one function literal: its parameters, which hold what a call
// passes ([storeWalk.call]) and, but for a literal called where it is written, are
// open, since a call the analysis does not resolve may call it, and its
// interface-typed results. A literal called where it is written returns there what
// it returns and, as any call through a function value, the indirect results; any
// other literal is a function value, so its results join [literalResults]. A
// literal's results are open, so a reflective reading of them reaches every type
// rather than only the ones the walk sees returned.
func (w *storeWalk) funcLiteral(lit *ast.FuncLit, stack []ast.Node) {
	sig, typed := w.info.TypeOf(lit).(*types.Signature)
	if !typed {
		return
	}
	inPlace := calledInPlace(lit, stack)
	for param := range sig.Params().Variables() {
		if inPlace || !holdsInterface(param.Type()) {
			continue
		}
		node, bound := w.literalParams[param]
		if !bound {
			node = storeNode{at: w.sites.of(param), param: placeNode}
			w.literalParams[param] = node
		}
		w.link(node, openNode)
	}
	results := sig.Results()
	for i := range results.Len() {
		if !holdsInterface(results.At(i).Type()) {
			continue
		}
		w.link(w.literalResult(lit, i), openNode)
		if inPlace {
			w.link(w.literalResult(lit, i), w.bucket(indirectResult(i, results.Len())))
			continue
		}
		w.link(w.bucket(literalResults(i, results.Len())), w.literalResult(lit, i))
	}
}

// literalResult is the node of result i of one function literal.
func (w *storeWalk) literalResult(lit *ast.FuncLit, i int) storeNode {
	return storeNode{at: w.sites.position(lit.Type.Func), param: resultNode - i}
}

// compositeLit reads the fields one struct literal sets, and the elements one
// literal of a type holding interface elements holds.
func (w *storeWalk) compositeLit(lit *ast.CompositeLit) {
	t := w.info.TypeOf(lit)
	if t == nil {
		return
	}
	if holdsInterfaceElements(t) {
		node := w.literal(lit)
		for _, elt := range lit.Elts {
			if kv, keyed := elt.(*ast.KeyValueExpr); keyed {
				elt = kv.Value
			}
			w.store(node, w.valueOf(elt))
		}
		return
	}
	if st, isStruct := types.Unalias(t).Underlying().(*types.Struct); isStruct {
		w.structLit(st, lit)
	}
}

// structLit reads the fields one literal of a struct type sets.
func (w *storeWalk) structLit(st *types.Struct, lit *ast.CompositeLit) {
	for i, elt := range lit.Elts {
		if kv, keyed := elt.(*ast.KeyValueExpr); keyed {
			if key, isIdent := kv.Key.(*ast.Ident); isIdent {
				if field, isVar := w.info.Uses[key].(*types.Var); isVar && field.IsField() {
					w.storeInto(w.field(field), field.Type(), kv.Value)
				}
			}
			continue
		}
		if i < st.NumFields() {
			w.storeInto(w.field(st.Field(i)), st.Field(i).Type(), elt)
		}
	}
}

// assign reads the stores one assignment makes into a place, or into an index of
// one, and the function literals it gives variables.
func (w *storeWalk) assign(s *ast.AssignStmt) {
	if s.Tok != token.ASSIGN && s.Tok != token.DEFINE {
		return
	}
	if len(s.Rhs) == 1 && len(s.Lhs) > 1 {
		w.fromCall(s.Lhs, s.Rhs[0])
		w.unreadHandles(s.Lhs, s.Rhs[0])
	}
	if len(s.Lhs) != len(s.Rhs) {
		return
	}
	for i, lhs := range s.Lhs {
		w.bindLiteral(lhs, s.Rhs[i])
		if node, t, holds := w.target(lhs); holds {
			w.storeInto(node, t, s.Rhs[i])
		}
	}
}

// valueSpec reads the stores one variable declaration makes, and the function
// literals it gives variables.
func (w *storeWalk) valueSpec(spec *ast.ValueSpec) {
	if len(spec.Values) == 1 && len(spec.Names) > 1 {
		names := make([]ast.Expr, 0, len(spec.Names))
		for _, name := range spec.Names {
			names = append(names, name)
		}
		w.fromCall(names, spec.Values[0])
		w.unreadHandles(names, spec.Values[0])
	}
	if len(spec.Names) != len(spec.Values) {
		return
	}
	for i, name := range spec.Names {
		w.bindLiteral(name, spec.Values[i])
		if node, t, holds := w.target(name); holds {
			w.storeInto(node, t, spec.Values[i])
		}
	}
}

// storeInto reads what one value stored in a place of type t puts there: the value
// itself in an interface-typed place, and in a place holding interface elements what
// the container stored there holds.
func (w *storeWalk) storeInto(node storeNode, t types.Type, value ast.Expr) {
	if types.IsInterface(t) {
		w.store(node, w.valueOf(value))
		return
	}
	if holdsInterfaceElements(t) {
		w.fill(node, value)
	}
}

// fill reads one container value stored in a place holding interface elements: a
// literal, a field or a variable it copies, and the operands of append onto one. The
// two places then share the container's elements, so each holds what is written
// through the other.
func (w *storeWalk) fill(node storeNode, value ast.Expr) {
	call, isCall := ast.Unparen(value).(*ast.CallExpr)
	if !isCall || !isAppend(w.info, call) {
		if source, carries := w.carrier(value); carries {
			w.share(node, source)
		}
		return
	}
	w.fill(node, call.Args[0])
	if call.Ellipsis.IsValid() {
		if len(call.Args) == 2 {
			w.fill(node, call.Args[1])
		}
		return
	}
	for _, arg := range call.Args[1:] {
		w.store(node, w.valueOf(arg))
	}
}

// carrier is [storeWalk.source] for an expression of a type holding interface
// elements.
func (w *storeWalk) carrier(expr ast.Expr) (storeNode, bool) {
	if t := w.info.TypeOf(expr); t == nil || !holdsInterfaceElements(t) {
		return storeNode{}, false
	}
	return w.source(expr)
}

// source is the node whose values one expression carries into a place, decided for
// every kind of expression: a variable, a field, a composite literal holding
// interface elements and a call's one result are followed, an expression that holds
// no stored value carries none, and any other carries [openNode], which a kind the
// walk does not know carries too ([TestStoreWalkDecidesEveryKind] holds the cases to
// the kinds go/ast declares).
func (w *storeWalk) source(expr ast.Expr) (storeNode, bool) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return w.named(e)
	case *ast.SelectorExpr:
		if node, isField := w.fieldRead(e); isField {
			return node, true
		}
		if _, isVar := w.info.Uses[e.Sel].(*types.Var); isVar {
			return openNode, true
		}
		return storeNode{}, false
	case *ast.CompositeLit:
		if t := w.info.TypeOf(e); t != nil && holdsInterfaceElements(t) {
			return w.literal(e), true
		}
		return storeNode{}, false
	case *ast.CallExpr:
		return w.callSource(e)
	case *ast.BasicLit, *ast.FuncLit, *ast.BinaryExpr:
		return storeNode{}, false
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return storeNode{}, false
		}
		return openNode, true
	case *ast.IndexExpr, *ast.IndexListExpr, *ast.SliceExpr, *ast.StarExpr, *ast.TypeAssertExpr,
		*ast.KeyValueExpr, *ast.ParenExpr, *ast.Ellipsis, *ast.BadExpr, *ast.ArrayType,
		*ast.StructType, *ast.FuncType, *ast.InterfaceType, *ast.MapType, *ast.ChanType:
		return openNode, true
	}
	return openNode, true
}

// named is [storeWalk.source] for a name: the node of the variable or parameter it
// names, the variadic parameter of the enclosing function included, [openNode] for a
// parameter the walk binds no node to (a receiver, a variadic one of a literal) and
// for a variable of another module, and none for a constant, a function, a type or
// nil.
func (w *storeWalk) named(id *ast.Ident) (storeNode, bool) {
	v, isVar := w.info.ObjectOf(id).(*types.Var)
	if !isVar {
		return storeNode{}, false
	}
	if node, isParam := w.parameter(v); isParam {
		return node, true
	}
	if w.variadic(v) {
		return storeNode{at: w.sites.of(v), param: placeNode}, true
	}
	switch v.Kind() {
	case types.LocalVar, types.ResultVar:
		return storeNode{at: w.sites.of(v), param: placeNode}, true
	case types.PackageVar:
		if v.Pkg() != nil && w.own[v.Pkg().Path()] {
			return storeNode{at: w.sites.of(v), param: placeNode}, true
		}
	}
	return openNode, true
}

// callSource is [storeWalk.source] for a call: what a conversion converts, a node
// append fills, none for make and new, which build an empty value, and the one
// result of any other call.
func (w *storeWalk) callSource(call *ast.CallExpr) (storeNode, bool) {
	if fun, known := w.info.Types[call.Fun]; known && fun.IsType() && len(call.Args) == 1 {
		return w.source(call.Args[0])
	}
	switch {
	case isAppend(w.info, call):
		node := storeNode{at: w.sites.position(call.Lparen), param: placeNode}
		w.fill(node, call)
		return node, true
	case callsBuiltin(w.info, call, builtinMake), callsBuiltin(w.info, call, builtinNew):
		return storeNode{}, false
	}
	if results, held := w.resultsOf(call); held && len(results) == 1 {
		return results[0], true
	}
	return openNode, true
}

// container is the node of one place holding interface elements an expression names.
func (w *storeWalk) container(expr ast.Expr) (storeNode, bool) {
	node, t, isPlace := w.place(expr)
	if !isPlace || !holdsInterfaceElements(t) {
		return storeNode{}, false
	}
	return node, true
}

// place is the node of the field one selector selects, or of the variable holding
// interface elements one name names, with its type. An interface-typed variable is
// no place: what flows out of one is read only where it is a parameter
// ([storeWalk.valueOf]).
func (w *storeWalk) place(expr ast.Expr) (storeNode, types.Type, bool) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.SelectorExpr:
		if field := selectedField(w.info, e); field != nil {
			return w.field(field), field.Type(), true
		}
	case *ast.Ident:
		v, isVar := w.info.ObjectOf(e).(*types.Var)
		if !isVar || v.IsField() || !holdsInterfaceElements(v.Type()) {
			break
		}
		if node, isParam := w.parameter(v); isParam {
			return node, v.Type(), true
		}
		return storeNode{at: w.sites.of(v), param: placeNode}, v.Type(), true
	}
	return storeNode{}, nil, false
}

// field is the node of one field.
func (w *storeWalk) field(field *types.Var) storeNode {
	return storeNode{at: w.sites.of(field), param: placeNode}
}

// literal is the node of one composite literal.
func (w *storeWalk) literal(lit *ast.CompositeLit) storeNode {
	return storeNode{at: w.sites.position(lit.Lbrace), param: placeNode}
}

// bindLiteral records the parameters of the function literal an assignment or a
// declaration gives a variable, at the variable's nodes.
func (w *storeWalk) bindLiteral(target, value ast.Expr) {
	lit, isLiteral := ast.Unparen(value).(*ast.FuncLit)
	id, isIdent := ast.Unparen(target).(*ast.Ident)
	if !isLiteral || !isIdent {
		return
	}
	v, isVar := w.info.ObjectOf(id).(*types.Var)
	sig, typed := w.info.TypeOf(lit).(*types.Signature)
	if !isVar || !typed {
		return
	}
	for i := range sig.Params().Len() {
		if !sig.Variadic() || i < sig.Params().Len()-1 {
			w.literalParams[sig.Params().At(i)] = storeNode{at: w.sites.of(v), param: i}
		}
	}
}

// parameter is the node of v where v is a parameter, other than a variadic one, of
// the enclosing function or of a function literal a variable holds.
func (w *storeWalk) parameter(v *types.Var) (storeNode, bool) {
	if node, declared := w.declaredParameter(v); declared {
		return node, true
	}
	node, bound := w.literalParams[v]
	return node, bound
}

// variadic reports whether v is the variadic parameter of the enclosing function,
// whose node every call fills with what it passes for it ([storeWalk.arguments]).
func (w *storeWalk) variadic(v *types.Var) bool {
	if w.fn == nil || v == nil || !w.fn.Signature().Variadic() {
		return false
	}
	params := w.fn.Signature().Params()
	return params.At(params.Len()-1) == v
}

// declaredParameter is [storeWalk.parameter] for the enclosing function alone.
func (w *storeWalk) declaredParameter(v *types.Var) (storeNode, bool) {
	if w.fn == nil || v == nil {
		return storeNode{}, false
	}
	sig := w.fn.Signature()
	for i := range sig.Params().Len() {
		if sig.Params().At(i) == v && (!sig.Variadic() || i < sig.Params().Len()-1) {
			return storeNode{at: w.sites.of(w.fn), param: i}, true
		}
	}
	return storeNode{}, false
}

// selectedField is the field one selector selects, and nil where it selects none.
func selectedField(info *types.Info, sel *ast.SelectorExpr) *types.Var {
	selection := info.Selections[sel]
	if selection == nil || selection.Kind() != types.FieldVal {
		return nil
	}
	field, _ := selection.Obj().(*types.Var)
	return field
}

// isAppend reports whether one call is to the append built-in.
func isAppend(info *types.Info, call *ast.CallExpr) bool {
	return callsBuiltin(info, call, builtinAppend) && len(call.Args) > 0
}

// callsBuiltin reports whether one call is to the built-in function name.
func callsBuiltin(info *types.Info, call *ast.CallExpr, name string) bool {
	id, isIdent := ast.Unparen(call.Fun).(*ast.Ident)
	if !isIdent {
		return false
	}
	builtin, isBuiltin := info.Uses[id].(*types.Builtin)
	return isBuiltin && builtin.Name() == name
}

// valueOf is what one expression carries into an interface-typed place: its concrete
// type, with what it holds where it is a container of interface values
// ([storeWalk.carrier]), the interface-typed parameter of the enclosing function or the
// interface-typed variable it names, or the one result of the call it is. A value of a
// type parameter's type is stored as that type, which stands for its type arguments
// ([storedTypes.reaching]), and, where it names a parameter, for every argument the
// program passes for that parameter. A reflect handle carries [storeWalk.handle]'s
// node, or [untrackedHandle] where the stores do not follow it.
func (w *storeWalk) valueOf(expr ast.Expr) storedValue {
	expr = w.unconverted(expr)
	t := w.info.TypeOf(expr)
	if t == nil {
		return storedValue{}
	}
	if node, made := w.handle(expr); made {
		held := storedValue{from: &node}
		if !types.IsInterface(t) {
			held.concrete = t
		}
		return held
	}
	held := w.storedValueOf(expr, t)
	if (held.from == nil || *held.from == openNode) && holdsHandles(t) {
		untracked := untrackedHandle
		held.from = &untracked
	}
	return held
}

// storedValueOf is [storeWalk.valueOf] for an expression of type t no call of reflect
// makes.
func (w *storeWalk) storedValueOf(expr ast.Expr, t types.Type) storedValue {
	var held storedValue
	if _, isParam := types.Unalias(t).(*types.TypeParam); isParam || !types.IsInterface(t) {
		held.concrete = t
		if !isParam && !holdsInterfaceElements(t) {
			return held
		}
	}
	if node, carries := w.source(expr); carries {
		held.from = &node
	}
	return held
}

// unconverted is expr without the conversions to an interface type around it, which
// store the value they convert as it is. A conversion to a type parameter stores a
// value of the type argument, so it stays.
func (w *storeWalk) unconverted(expr ast.Expr) ast.Expr {
	for {
		call, isCall := ast.Unparen(expr).(*ast.CallExpr)
		if !isCall || len(call.Args) != 1 {
			return expr
		}
		fun, known := w.info.Types[call.Fun]
		if _, isParam := types.Unalias(fun.Type).(*types.TypeParam); !known || !fun.IsType() || isParam || !types.IsInterface(fun.Type) {
			return expr
		}
		expr = call.Args[0]
	}
}

// fieldRead is the node of the field one selector expression reads.
func (w *storeWalk) fieldRead(expr ast.Expr) (storeNode, bool) {
	sel, isSelector := ast.Unparen(expr).(*ast.SelectorExpr)
	if !isSelector {
		return storeNode{}, false
	}
	selection := w.info.Selections[sel]
	if selection == nil || selection.Kind() != types.FieldVal {
		return storeNode{}, false
	}
	field, isField := selection.Obj().(*types.Var)
	if !isField {
		return storeNode{}, false
	}
	return storeNode{at: w.sites.of(field), param: placeNode}, true
}

// store records one value stored in a node. A value of an unnamed basic type carries
// no member, so it is not kept. A container stored in an interface is left open: an
// assertion on the interface, or reflection on it, can write its elements where the
// walk does not follow.
func (w *storeWalk) store(node storeNode, value storedValue) {
	if value.concrete != nil {
		if _, basic := types.Unalias(value.concrete).(*types.Basic); !basic {
			w.direct[node] = append(w.direct[node], value.concrete)
		}
	}
	if value.from != nil {
		w.link(node, *value.from)
		if value.concrete != nil && holdsInterfaceElements(value.concrete) {
			w.link(*value.from, openNode)
		}
	}
}

// share records that two places hold one container, so each holds what is written
// through the other; [openNode] holds what it holds already.
func (w *storeWalk) share(node, source storeNode) {
	w.link(node, source)
	if source != openNode {
		w.link(source, node)
	}
}

// link records that one node holds what another holds.
func (w *storeWalk) link(node, source storeNode) {
	if node != source {
		w.from[node] = append(w.from[node], source)
	}
}

// call records what one call passes for every parameter of its callee that is an
// interface or holds interface elements: of each function the call reaches
// ([facts.Callees.Of]), and of a variable it calls through, whose nodes hold the
// parameters of a function literal the variable is given ([storeWalk.bindLiteral]).
// A call of copy fills its destination from its source, and a container handed to a
// function the program does not declare is left open.
func (w *storeWalk) call(call *ast.CallExpr) {
	switch {
	case callsBuiltin(w.info, call, builtinPanic) && len(call.Args) == 1:
		w.panics(call)
		return
	case callsBuiltin(w.info, call, builtinCopy) && len(call.Args) == 2:
		if dst, holds := w.carrier(call.Args[0]); holds {
			w.fill(dst, call.Args[1])
		}
		return
	}
	if lit, inPlace := ast.Unparen(call.Fun).(*ast.FuncLit); inPlace {
		w.literalArguments(call, lit)
		return
	}
	callees, dynamic := w.callees.Of(w.info, call)
	for _, callee := range callees {
		w.arguments(call, callee.Fn.Signature(), callee.Fn, callee.Shift)
	}
	if dynamic || slices.ContainsFunc(callees, func(c facts.Callee) bool { return !w.declares(c.Fn) }) {
		// Code the walk does not read may write the elements of a container it is handed.
		for _, arg := range call.Args {
			w.escapes(arg)
		}
	}
	if v, isVar := resolveObject(w.info, call.Fun).(*types.Var); isVar && !v.IsField() {
		if sig, isFunc := types.Unalias(v.Type()).Underlying().(*types.Signature); isFunc {
			w.arguments(call, sig, v, 0)
		}
	}
}

// panics reads the value one call of panic stores in [panicked]: the value itself
// and, for a container of interface values append builds, the elements it holds.
func (w *storeWalk) panics(call *ast.CallExpr) {
	arg := call.Args[0]
	value := w.valueOf(arg)
	if inner, isCall := ast.Unparen(w.unconverted(arg)).(*ast.CallExpr); isCall && isAppend(w.info, inner) && value.from == nil {
		if t := w.info.TypeOf(inner); t != nil && holdsInterfaceElements(t) {
			elements := storeNode{at: w.sites.position(inner.Lparen), param: placeNode}
			w.fill(elements, inner)
			value = storedValue{concrete: t, from: &elements}
		}
	}
	w.store(panicked, value)
}

// literalArguments records what one call of a function literal written in place
// passes for each of the literal's parameters that is an interface or holds
// interface elements, other than a variadic one, result by result where its only
// argument is a call of several results ([storeWalk.spread]): the call is the
// literal's only one, so its parameter holds those arguments. The parameter is left open as well, so a
// reflective reading of it reaches every type, as it did before the walk read the
// call.
func (w *storeWalk) literalArguments(call *ast.CallExpr, lit *ast.FuncLit) {
	sig, typed := w.info.TypeOf(lit).(*types.Signature)
	if !typed {
		return
	}
	bind := func(at int) storeNode {
		param := sig.Params().At(at)
		node := storeNode{at: w.sites.of(param), param: placeNode}
		w.literalParams[param] = node
		w.link(node, openNode)
		return node
	}
	w.spread(call, sig, 0, bind)
	last := sig.Params().Len() - 1
	for i, arg := range call.Args {
		at, supplies := parameterAt(sig, i)
		if !supplies || (sig.Variadic() && at == last) {
			continue
		}
		if t := sig.Params().At(at).Type(); holdsInterface(t) {
			w.storeInto(bind(at), t, arg)
		}
	}
}

// spread records what one call whose only argument is a call of several results
// passes, result by result, for each parameter of sig past the first shift
// arguments that is an interface or holds interface elements, into the node of that
// parameter node gives, other than a variadic one, left to the reading of the
// argument as one value.
func (w *storeWalk) spread(call *ast.CallExpr, sig *types.Signature, shift int, node func(at int) storeNode) {
	if len(call.Args) != 1 {
		return
	}
	tuple, isTuple := w.info.TypeOf(call.Args[0]).(*types.Tuple)
	if !isTuple {
		return
	}
	held, results, resolved := w.tupleOf(call.Args[0], tuple.Len())
	if !resolved {
		return
	}
	last := sig.Params().Len() - 1
	for i := range held.Len() {
		at, supplies := parameterAt(sig, i-shift)
		if i < shift || !supplies || (sig.Variadic() && at == last) {
			continue
		}
		if t := sig.Params().At(at).Type(); holdsInterface(t) {
			w.storeResult(node(at), t, held.At(i).Type(), results[i])
		}
	}
}

// arguments records what one call passes for the parameters of callee's signature
// sig, its first shift arguments supplying none, result by result where its only
// argument is a call of several results ([storeWalk.spread]).
func (w *storeWalk) arguments(call *ast.CallExpr, sig *types.Signature, callee types.Object, shift int) {
	w.spread(call, sig, shift, func(at int) storeNode { return storeNode{at: w.sites.of(callee), param: at} })
	last := sig.Params().Len() - 1
	if sig.Variadic() && len(call.Args) == 1 && isTuple(w.info.TypeOf(call.Args[0])) {
		w.variadicArgument(call, sig.Params().At(last), call.Args[0])
	}
	for i, arg := range call.Args {
		if i < shift {
			continue
		}
		at, supplies := parameterAt(sig, i-shift)
		if supplies && sig.Variadic() && at == last {
			w.variadicHandles(sig.Params().At(last), arg)
			w.variadicArgument(call, sig.Params().At(last), arg)
		}
		if !supplies || (sig.Variadic() && at == last) {
			continue
		}
		t := sig.Params().At(at).Type()
		if holdsInterface(t) {
			w.storeInto(storeNode{at: w.sites.of(callee), param: at}, t, arg)
		}
	}
}

// variadicArgument records what one argument for a variadic parameter passes into
// the parameter's node, which holds the elements of the slice the callee is given:
// the slice itself where the call spreads one, and the element otherwise. A call of
// several results the call is given whole leaves the parameter open.
func (w *storeWalk) variadicArgument(call *ast.CallExpr, param *types.Var, arg ast.Expr) {
	if !holdsInterface(param.Type()) {
		return
	}
	node := storeNode{at: w.sites.of(param), param: placeNode}
	switch {
	case len(call.Args) == 1 && isTuple(w.info.TypeOf(arg)):
		w.link(node, openNode)
	case call.Ellipsis.IsValid():
		w.fill(node, arg)
	default:
		w.store(node, w.valueOf(arg))
	}
}

// isTuple reports whether t is the type of a call of several results.
func isTuple(t types.Type) bool {
	_, is := t.(*types.Tuple)
	return is
}

// calleeIdent is the identifier one call's callee expression names it by: the name
// itself, or the selector of a qualified or selected one, through an instantiation.
func calleeIdent(fun ast.Expr) *ast.Ident {
	switch f := ast.Unparen(fun).(type) {
	case *ast.IndexExpr:
		return calleeIdent(f.X)
	case *ast.IndexListExpr:
		return calleeIdent(f.X)
	case *ast.SelectorExpr:
		return f.Sel
	case *ast.Ident:
		return f
	default:
		return nil
	}
}
