package exempt

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"
)

// untrackedHandle is the node of every reflect handle whose making the stores do not
// follow: one a function outside the program returns, which may be any handle it was
// ever given, or one read where no store is recorded. A handle reading it may hold
// any handle the program makes.
var untrackedHandle = storeNode{at: token.Position{Filename: "<untracked reflect handle>"}, param: placeNode}

// carriesHandle reports whether t is reflect.Type or reflect.Value, or
// reflect.StructField or reflect.Method, whose fields hold one.
func carriesHandle(t types.Type) bool {
	return isReflectHandle(t) || isReflectNamed(t, reflectStructField) || isReflectNamed(t, "Method")
}

// holdsHandles reports whether t carries a reflect handle ([carriesHandle]) or is a
// slice, an array or a map whose element does.
func holdsHandles(t types.Type) bool {
	if carriesHandle(t) {
		return true
	}
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Slice:
		return carriesHandle(u.Elem())
	case *types.Array:
		return carriesHandle(u.Elem())
	case *types.Map:
		return carriesHandle(u.Elem())
	}
	return false
}

// heldHandles is what one node holds of reflect handles: each origin, and whether it
// also holds one whose origin the stores do not follow.
type heldHandles struct {
	origins   []reflectOrigin
	untracked bool
}

// handles is what one node holds of reflect handles, through every node it is filled
// from, by a store or by a link only a handle's reading follows. It is read once every
// store is.
func (s *storedTypes) handles(n storeNode) heldHandles {
	if held, known := s.handled[n]; known {
		return held
	}
	var held heldHandles
	seen := map[storeNode]bool{n: true}
	queue := []storeNode{n}
	for len(queue) > 0 {
		one := queue[0]
		queue = queue[1:]
		held.untracked = held.untracked || one == untrackedHandle
		if origin, made := s.described[one]; made {
			held.origins = append(held.origins, origin)
		}
		for _, source := range slices.Concat(s.from[one], s.handleFrom[one]) {
			if !seen[source] {
				seen[source] = true
				queue = append(queue, source)
			}
		}
	}
	s.handled[n] = held
	return held
}

// handle is the node of the reflect handle one expression makes: for a call of
// reflect.TypeFor, reflect.TypeOf or reflect.ValueOf, the call's own, which describes
// what the call is given; for any other call of reflect giving a handle, and a field
// of a StructField or a Method that holds a handle, a node filled from each handle it
// derives from; and for a call of a function outside the program giving one,
// [untrackedHandle]. A field's node also holds what the program stores in the field,
// which may be a value of its own type that is no handle the program made.
func (w *storeWalk) handle(expr ast.Expr) (storeNode, bool) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.CallExpr:
		return w.handleCall(e)
	case *ast.SelectorExpr:
		field := selectedField(w.info, e)
		if field == nil || !carriesHandle(w.info.TypeOf(e.X)) || !carriesHandle(field.Type()) {
			return storeNode{}, false
		}
		node := storeNode{at: w.sites.position(e.Sel.Pos()), param: placeNode}
		w.deriveHandle(node, e.X)
		w.store(node, w.storedValueOf(e, field.Type()))
		return node, true
	}
	return storeNode{}, false
}

// handleCall is [storeWalk.handle] for a call.
func (w *storeWalk) handleCall(call *ast.CallExpr) (storeNode, bool) {
	fn, isFunc := resolveObject(w.info, call.Fun).(*types.Func)
	if !isFunc || fn.Pkg() == nil {
		return storeNode{}, false
	}
	node := storeNode{at: w.sites.position(call.Lparen), param: placeNode}
	switch {
	case isReflectFunction(fn, reflectTypeFor):
		t, is := reflectInstance(w.info, call.Fun, reflectTypeFor)
		if !is {
			return storeNode{}, false
		}
		w.described[node] = reflectOrigin{t: t, expr: call, info: w.info, fn: w.fn, exact: true}
		return node, true
	case (isReflectFunction(fn, reflectTypeOf) || isReflectFunction(fn, reflectValueOf)) && len(call.Args) == 1:
		if t := w.info.TypeOf(call.Args[0]); t != nil {
			w.described[node] = reflectOrigin{t: t, expr: call.Args[0], info: w.info, fn: w.fn}
		}
		return node, true
	case !carriesHandle(w.info.TypeOf(call)):
		return storeNode{}, false
	case fn.Pkg().Path() == reflectPackage:
		w.deriveCall(node, call)
		return node, true
	case !w.own[fn.Pkg().Path()]:
		return untrackedHandle, true
	}
	return storeNode{}, false
}

// deriveCall links the node of a handle one call of reflect gives to what its
// receiver and its arguments hold.
func (w *storeWalk) deriveCall(node storeNode, call *ast.CallExpr) {
	if sel, isSelector := ast.Unparen(call.Fun).(*ast.SelectorExpr); isSelector {
		if selection := w.info.Selections[sel]; selection != nil && selection.Kind() == types.MethodVal {
			w.deriveHandle(node, sel.X)
		}
	}
	for _, arg := range call.Args {
		w.deriveHandle(node, arg)
	}
}

// deriveHandle links a derived handle's node to what one operand it derives from
// holds, where the operand holds handles.
func (w *storeWalk) deriveHandle(node storeNode, operand ast.Expr) {
	if source, holds := w.handleSource(operand); holds {
		w.handleFrom[node] = append(w.handleFrom[node], source)
	}
}

// handleSource is the node whose handles one expression holding them carries, and
// [untrackedHandle] where the stores do not follow it.
func (w *storeWalk) handleSource(expr ast.Expr) (storeNode, bool) {
	t := w.info.TypeOf(expr)
	if t == nil {
		return storeNode{}, false
	}
	held := w.valueOf(expr)
	switch {
	case held.from != nil:
		return *held.from, true
	case holdsHandles(t):
		return untrackedHandle, true
	}
	return storeNode{}, false
}

// variadicHandles links, for a handle's reading, the variadic parameter of a callee,
// which the stores leave unfilled, to what one argument for it carries: an element,
// or the slice a call spreads.
func (w *storeWalk) variadicHandles(param *types.Var, arg ast.Expr) {
	if source, holds := w.handleSource(arg); holds {
		node := storeNode{at: w.sites.of(param), param: placeNode}
		w.handleFrom[node] = append(w.handleFrom[node], source)
	}
}

// rangedHandles links, for a handle's reading, each interface-typed local or
// parameter one range clause assigns, which the stores leave unfilled: the element of a slice, an array
// or a map of interface values to the container, and any other handle it assigns, a
// map key, a value received or yielded among them, to [untrackedHandle].
func (w *storeWalk) rangedHandles(n *ast.RangeStmt) {
	container, holds := w.carrier(n.X)
	for i, assigned := range []ast.Expr{n.Key, n.Value} {
		node, isLocal := w.rangedTarget(assigned)
		switch {
		case !isLocal:
		case i == 1 && holds:
			w.handleFrom[node] = append(w.handleFrom[node], container)
		case carriesHandle(w.info.TypeOf(assigned)):
			w.handleFrom[node] = append(w.handleFrom[node], untrackedHandle)
		}
	}
}

// rangedTarget is the node of the interface-typed local or parameter one range
// clause assigns ([storeWalk.target]).
func (w *storeWalk) rangedTarget(assigned ast.Expr) (storeNode, bool) {
	if assigned == nil {
		return storeNode{}, false
	}
	if node, isLocal := w.local(assigned); isLocal {
		return node, true
	}
	v := parameterNamed(w.info, assigned)
	if v == nil || !types.IsInterface(v.Type()) {
		return storeNode{}, false
	}
	return w.parameter(v)
}

// unreadHandles links, for a handle's reading, each handle-typed local one assignment
// of several values from one operand gives, where the stores read no result for it: a
// comma-ok form, or a call of a function outside the program.
func (w *storeWalk) unreadHandles(lhs []ast.Expr, rhs ast.Expr) {
	if call, isCall := ast.Unparen(rhs).(*ast.CallExpr); isCall {
		if fn, isFunc := resolveObject(w.info, call.Fun).(*types.Func); !isFunc || fn.Pkg() == nil || w.own[fn.Pkg().Path()] {
			return
		}
	}
	for _, assigned := range lhs {
		if node, isLocal := w.local(assigned); isLocal && carriesHandle(w.info.TypeOf(assigned)) {
			w.handleFrom[node] = append(w.handleFrom[node], untrackedHandle)
		}
	}
}

// handoff is one value the program hands a package outside it: an argument or the
// receiver of a call of one of its functions, or a value a method answering one of
// its interfaces returns. Each type a reflect handle the value holds describes, and
// each type reachable from one, can have its methods read there through reflection.
type handoff struct {
	decl   ast.Decl
	expr   ast.Expr
	info   *types.Info
	fn     *types.Func
	detail string
	pkgs   []*types.Package
}

// handOff records the arguments and the receiver one call hands each function it
// reaches outside the program, other than reflect's, which read no interface of a
// package of their caller.
func (r *declarationReader) handOff(call *ast.CallExpr) {
	callees, _ := r.flow.kept.in.callees(r.info, call)
	for _, callee := range callees {
		pkg := callee.Fn.Pkg()
		if pkg == nil || r.flow.own[pkg.Path()] || pkg.Path() == reflectPackage {
			continue
		}
		handed := call.Args
		if callee.Recv != nil {
			handed = append(slices.Clone(handed), callee.Recv)
		}
		for _, expr := range handed {
			r.handTo(expr, []*types.Package{pkg}, "passed in a reflect handle to "+callee.Fn.FullName())
		}
	}
}

// handReturned records the values one return statement of a method answering an
// outside interface hands the interface's package.
func (r *declarationReader) handReturned(ret *ast.ReturnStmt) {
	for _, value := range ret.Results {
		r.handTo(value, r.returns.reach.outside, "returned in a reflect handle "+strings.TrimPrefix(r.returns.detail, "returned "))
	}
}

// handTo records one value handed over, unless its type is basic and so holds no
// handle.
func (r *declarationReader) handTo(expr ast.Expr, pkgs []*types.Package, detail string) {
	t := r.info.TypeOf(expr)
	if t == nil {
		return
	}
	if _, basic := t.Underlying().(*types.Basic); basic {
		return
	}
	r.flow.graph.handoffs = append(r.flow.graph.handoffs,
		handoff{info: r.info, decl: r.decl, fn: r.enclosing, expr: expr, pkgs: pkgs, detail: detail})
}

// keepHanded records, for every handoff, the methods by which each type reachable
// from what the handles the value holds describe ([encodingFlow.reflectReach])
// satisfies an interface the receiving package can name ([encodingFlow.outsideMethods]).
// A handle whose origin the analysis does not follow may be any the program makes.
func (f *encodingFlow) keepHanded() error {
	g := &f.graph
	if len(g.reflected) == 0 && len(g.described) == 0 {
		return nil
	}
	var every []*types.Named
	everyRead := false
	for i := range g.handoffs {
		h := &g.handoffs[i]
		held := f.handedHandles(h)
		var reached []*types.Named
		switch {
		case held.untracked:
			if !everyRead {
				every, everyRead = f.reflectReach(slices.Concat(g.reflected, g.described)), true
			}
			reached = every
		case len(held.origins) == 0:
			continue
		default:
			reached = f.reflectReach(held.origins)
		}
		if err := f.keepSatisfying(h, reached); err != nil {
			return err
		}
	}
	return nil
}

// keepSatisfying records the methods by which each reached type satisfies an
// interface a package one handoff reaches can name.
func (f *encodingFlow) keepSatisfying(h *handoff, reached []*types.Named) error {
	site, err := f.kept.site(h.expr.Pos())
	if err != nil {
		return err
	}
	r := reach{outside: h.pkgs}
	for _, named := range reached {
		all, ids := f.outsideMethods(named, r)
		for m := range named.Origin().Methods() {
			if (all && m.Exported()) || ids[m.Id()] {
				f.kept.record(m, &site, h.detail)
			}
		}
	}
	return nil
}

// handedHandles is what one handed value holds of reflect handles ([handleScan]).
func (f *encodingFlow) handedHandles(h *handoff) heldHandles {
	s := &handleScan{
		f:       f,
		w:       &storeWalk{storedTypes: f.graph.stored, info: h.info, fn: h.fn},
		seen:    make(map[types.Type]bool),
		visited: make(map[storeNode]bool),
	}
	if fd, isFunc := h.decl.(*ast.FuncDecl); isFunc && fd.Body != nil && h.fn != nil &&
		fd.Body.Pos() <= h.expr.Pos() && h.expr.End() <= fd.Body.End() {
		s.walk = f.reflectWalkOf(h.info, fd)
	}
	s.value(h.expr)
	s.drain()
	return s.held
}

// handleScan reads what one handed value holds of reflect handles: what its composite
// literals write at any depth, what a handle-typed operand is followed back to in its
// body ([reflectWalk.held]), and otherwise what the stores hold in the value's node
// and in every interface-typed field reachable from its type or from a type stored in
// one of them. A handle in a position no store records is untracked.
type handleScan struct {
	f       *encodingFlow
	w       *storeWalk
	walk    *reflectWalk // the walk of the body the value is written in, nil outside one
	seen    map[types.Type]bool
	visited map[storeNode]bool
	queue   []storeNode
	held    heldHandles
}

// value reads one expression of the handed value.
func (s *handleScan) value(expr ast.Expr) {
	info := s.w.info
	if lit, isLiteral := literalOf(info, expr).(*ast.CompositeLit); isLiteral {
		s.literal(lit)
		return
	}
	t := info.TypeOf(expr)
	if t == nil || s.followed(expr, t) {
		return
	}
	if sig, isFunc := types.Unalias(t).Underlying().(*types.Signature); isFunc {
		s.function(expr, sig)
		return
	}
	held := s.w.valueOf(expr)
	switch {
	case held.from != nil && (carriesHandle(t) || holdsInterface(t)):
		s.queue = append(s.queue, *held.from)
	case holdsInterface(t):
		s.held.untracked = s.held.untracked || holdsHandles(t)
	default:
		s.part(t)
		return
	}
	if m, isMap := types.Unalias(t).Underlying().(*types.Map); isMap {
		s.part(m.Key())
	}
}

// literal reads each element a composite literal of the handed value writes, and
// each key of a map literal.
func (s *handleScan) literal(lit *ast.CompositeLit) {
	t := s.w.info.TypeOf(lit)
	if p, pointer := types.Unalias(t).(*types.Pointer); pointer {
		t = p.Elem()
	}
	_, isStruct := underlyingStruct(t)
	for _, elt := range lit.Elts {
		if kv, keyed := elt.(*ast.KeyValueExpr); keyed {
			if !isStruct {
				s.value(kv.Key)
			}
			elt = kv.Value
		}
		s.value(elt)
	}
}

// followed reports whether one handle-typed expression is followed back in its body
// to the handles it may be ([reflectWalk.held]), adding their origins.
func (s *handleScan) followed(expr ast.Expr, t types.Type) bool {
	if !isReflectHandle(t) || s.walk == nil {
		return false
	}
	held, followed := s.walk.held(expr, 0)
	if !followed {
		return false
	}
	for i := range held {
		s.held.origins = append(s.held.origins, held[i].origin)
	}
	return true
}

// function reads a function value handed over, whose results the receiving package
// may read: the results of a function of the program it names, and as untracked any
// other's that carries a handle.
func (s *handleScan) function(expr ast.Expr, sig *types.Signature) {
	fn, named := resolveObject(s.w.info, expr).(*types.Func)
	for i := range sig.Results().Len() {
		result := sig.Results().At(i).Type()
		switch {
		case named && fn.Pkg() != nil && s.f.own[fn.Pkg().Path()] && holdsInterface(result):
			s.queue = append(s.queue, s.w.result(fn, i))
		case holdsHandles(result):
			s.held.untracked = true
		}
	}
}

// part reads a part of the handed value's type, which has no node of its own: each
// field of a struct the program can write, an interface-typed one through its node,
// and the element and key of anything else. A handle met here is in a position no
// store records. An unexported field of a package outside the program holds only
// what that package puts there, and any handle the program hands it is a handoff of
// its own.
func (s *handleScan) part(t types.Type) {
	if t == nil || s.seen[t] {
		return
	}
	s.seen[t] = true
	if carriesHandle(t) {
		s.held.untracked = true
		return
	}
	switch u := types.Unalias(t).Underlying().(type) {
	case *types.Struct:
		s.fields(u)
	case *types.Map:
		s.part(u.Key())
		s.part(u.Elem())
	case interface{ Elem() types.Type }: // a pointer, slice, array or channel
		s.part(u.Elem())
	case *types.Signature:
		for result := range u.Results().Variables() {
			s.held.untracked = s.held.untracked || holdsHandles(result.Type())
		}
	}
}

// fields reads each field of a struct part the program can write.
func (s *handleScan) fields(st *types.Struct) {
	for field := range st.Fields() {
		switch {
		case !field.Exported() && field.Pkg() != nil && !s.f.own[field.Pkg().Path()]:
		case !holdsInterface(field.Type()):
			s.part(field.Type())
		default:
			s.queue = append(s.queue, s.w.field(field))
			if m, isMap := types.Unalias(field.Type()).Underlying().(*types.Map); isMap {
				s.part(m.Key())
			}
		}
	}
}

// drain reads every node the scan reached: the handles it holds, and the parts of
// each concrete type stored in it.
func (s *handleScan) drain() {
	for len(s.queue) > 0 {
		n := s.queue[0]
		s.queue = s.queue[1:]
		if s.visited[n] {
			continue
		}
		s.visited[n] = true
		held := s.w.handles(n)
		s.held.origins = append(s.held.origins, held.origins...)
		s.held.untracked = s.held.untracked || held.untracked
		for _, stored := range s.w.reaching(n) {
			if !carriesHandle(stored) {
				s.part(stored)
			}
		}
	}
}
