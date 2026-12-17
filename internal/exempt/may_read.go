package exempt

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"sort"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// mayReadLimit is how much work each half of the may-read pass does over one
// configuration before it stops and answers every field of the program: the
// questions of which types hold interface values, one unit per type answered
// afresh, and the walk from the seeds, one unit per type walked and per edge it
// queues.
const mayReadLimit = 1 << 16

// MayRead is every field a reader the reference graph does not see may read: each
// field reachable from the type of an operand of a call that may reach
// reflect.DeepEqual, which compares fields at any depth, and from the type of each
// value a site inside a selected syntax range boxes or hands on: a function literal
// whose result holds interface values, and the value assigned to a named result that
// holds them, because the store graph links neither to a caller, so the value may
// reach any reader the caller hands it to. [mayReadSeeds.scan] decides which files it
// reads. It answers nothing where the options disable the encoding-reflection class,
// and every field where a DeepEqual operand's type, or the type a range gives a
// selected value, is lost ([mayReadSeeds.operand], [mayReadSeeds.ranged]). It
// retains nothing: the findings pass withholds a write-only finding about such a
// field after every other decision. The walk is a conservative reach rule, not a
// model of either reader ([mayReadWalk.walk]).
func MayRead(in *Program, support map[load.PackageID]bool) []inventory.SymbolID {
	if slices.Contains(in.Options.Disabled, vocab.EncodingReflection) {
		return nil
	}
	return mayReadWithin(in, support, mayReadLimit)
}

// mayReadWithin is [MayRead] under a limit of work.
func mayReadWithin(in *Program, support map[load.PackageID]bool, limit int) []inventory.SymbolID {
	s := &mayReadSeeds{in: in, seeded: make(map[types.Type]bool), named: make(map[types.Object]bool), cores: make(map[types.Type]termsAnswer), carries: carrier{memo: make(map[types.Type]bool), limit: limit}}
	if !s.scan(support) || s.unknown {
		return everyField(in)
	}
	if len(s.ranges) > 0 {
		merged := mergeRanges(s.ranges)
		if slices.ContainsFunc(s.lost, func(at token.Pos) bool { return inRanges(merged, at) }) {
			return everyField(in)
		}
		s.boxedInside(merged, in.programConversions, s.unlisted)
	}

	w := &mayReadWalk{in: in, seen: make(map[types.Type]bool), found: make(map[inventory.SymbolID]bool), limit: limit}
	for _, seed := range s.seeds {
		if !w.walk(seed) {
			return everyField(in)
		}
	}
	found := make([]inventory.SymbolID, 0, len(w.found))
	for id := range w.found {
		found = append(found, id)
	}
	slices.Sort(found)
	return found
}

// posRange is the syntax of one expression or function literal.
type posRange struct{ from, to token.Pos }

// mayReadSeeds collects the walk's starting types in one pass over the syntax.
type mayReadSeeds struct {
	in       *Program
	info     *types.Info
	seeds    []types.Type          // each once
	seeded   map[types.Type]bool   // keyed by the type value itself, like [mayReadWalk.seen]
	ranges   []posRange            // the function literals and the named-result values whose boxed values are seeds
	named    map[types.Object]bool // the named results that hold interface values
	unlisted []facts.Conversion    // the values handed on that facts.Conversions does not list
	lost     []token.Pos           // where a range gives an interface-typed destination a value of a type it cannot tell
	cores    map[types.Type]termsAnswer
	carries  carrier
	unknown  bool // a DeepEqual operand or a named result has a value of a type the pass cannot tell: the answer is every field
}

// scan visits every file the run counts once per group of [programGroups], the
// groups the program's conversion sites come from. Under a production mode it skips
// the files of a package in support, unless the mode counts a consumer's test file as
// production: support is decided with every test file as test code, so such a test
// may then be the production caller of a support package. It reports false once the
// question of which types hold interface values passes its limit.
func (s *mayReadSeeds) scan(support map[load.PackageID]bool) bool {
	in := s.in
	skipSupport := in.Mode.Production && !in.Mode.ConsumerTestsProduction
	for group, pkgs := range programGroups(in.Result) {
		for p, file := range inventory.Sources(pkgs, in.Result.Fset) {
			if !counted(in, file.Pos()) || (group == 0 && skipSupport && support[in.Result.ID(p)]) {
				continue
			}
			s.info = p.TypesInfo
			ast.Inspect(file, s.visit)
			if s.carries.over {
				return false
			}
		}
	}
	return true
}

// visit records the seeds one node starts: the operands of a call that may reach
// DeepEqual, the syntax of a function literal whose result holds interface values,
// the values a function assigns to such a named result, and the values handed on
// that [facts.Conversions] does not list. A function's named results are met before
// its body, deferred literals included. It stops once the question of which types
// hold interface values passes its limit.
func (s *mayReadSeeds) visit(n ast.Node) bool {
	if s.carries.over {
		return false
	}
	switch n := n.(type) {
	case *ast.CallExpr:
		if s.deepEqual(n) {
			for _, arg := range n.Args {
				s.operand(s.boxedType(arg))
			}
		}
	case *ast.FuncLit:
		if sig, _ := s.info.TypeOf(n).(*types.Signature); s.resultHoldsInterface(sig) {
			s.ranges = append(s.ranges, posRange{from: n.Pos(), to: n.End()})
		}
		s.namedResults(n.Type)
	case *ast.FuncDecl:
		s.namedResults(n.Type)
	case *ast.AssignStmt:
		s.assigned(n)
		s.redeclared(n)
	case *ast.RangeStmt:
		s.ranged(n)
	case *ast.Ident:
		s.instantiated(n)
	}
	return true
}

// operand records the seed an operand of type t of a call that may reach DeepEqual
// starts: t, or a type parameter's core type. Where the type parameter's constraint
// lists type terms that give no single underlying type, the operand's type is lost
// and the answer is every field; one that lists none, such as any, seeds nothing.
func (s *mayReadSeeds) operand(t types.Type) {
	param, isParam := types.Unalias(t).(*types.TypeParam)
	if !isParam {
		s.add(t)
		return
	}
	answer := s.termsCore(param.Constraint())
	s.add(answer.core)
	s.unknown = s.unknown || (answer.terms && answer.core == nil)
}

// add records one seed, once, each component of a value of several results its own.
func (s *mayReadSeeds) add(t types.Type) {
	if tuple, isTuple := t.(*types.Tuple); isTuple {
		for v := range tuple.Variables() {
			s.add(v.Type())
		}
		return
	}
	if t = types.Unalias(t); t != nil && !types.IsInterface(t) && !s.seeded[t] {
		s.seeded[t] = true
		s.seeds = append(s.seeds, t)
	}
}

// deepEqualSignature is the signature of reflect.DeepEqual, which a function value
// that may hold it has.
var deepEqualSignature = types.NewSignatureType(nil, nil, nil,
	types.NewTuple(types.NewParam(token.NoPos, nil, "x", types.Universe.Lookup("any").Type()), types.NewParam(token.NoPos, nil, "y", types.Universe.Lookup("any").Type())),
	types.NewTuple(types.NewParam(token.NoPos, nil, "", types.Typ[types.Bool])), false)

// deepEqual reports whether a call may reach reflect.DeepEqual: a call naming it,
// and a call of a function value of its signature, a type parameter's core type
// included, or of a type parameter whose core type is lost, that the call graph
// resolves to it or cannot resolve ([facts.Callees.Of]).
func (s *mayReadSeeds) deepEqual(call *ast.CallExpr) bool {
	if fn, named := s.info.Uses[calledIdent(call.Fun)].(*types.Func); named {
		return isDeepEqual(fn)
	}
	tv, typed := s.info.Types[call.Fun]
	if !typed || tv.IsType() {
		return false
	}
	if core := s.coreOf(tv.Type); core != nil && !types.Identical(core.Underlying(), deepEqualSignature) {
		return false
	}
	callees, dynamic := s.in.callees(s.info, call)
	return dynamic || slices.ContainsFunc(callees, func(c facts.Callee) bool { return isDeepEqual(c.Fn) })
}

// isDeepEqual reports whether fn is reflect.DeepEqual.
func isDeepEqual(fn *types.Func) bool {
	return fn != nil && fn.Pkg() != nil && fn.Pkg().Path() == reflectPackage && fn.Name() == "DeepEqual"
}

// boxedType is the type of the value an expression boxes: its own type, or the type
// of the operand of an explicit conversion to an interface type, such as any(x).
func (s *mayReadSeeds) boxedType(e ast.Expr) types.Type {
	e = ast.Unparen(e)
	if call, isCall := e.(*ast.CallExpr); isCall && len(call.Args) == 1 {
		if tv, known := s.info.Types[call.Fun]; known && tv.IsType() && types.IsInterface(tv.Type) {
			return s.boxedType(call.Args[0])
		}
	}
	return s.info.TypeOf(e)
}

// namedResults records a function's named results that hold interface values.
func (s *mayReadSeeds) namedResults(t *ast.FuncType) {
	if t == nil || t.Results == nil {
		return
	}
	for _, field := range t.Results.List {
		for _, name := range field.Names {
			if obj := s.info.Defs[name]; obj != nil && s.carries.interfaces(obj.Type()) {
				s.named[obj] = true
			}
		}
	}
}

// namedResult reports whether an assigned expression names a named result that
// holds interface values.
func (s *mayReadSeeds) namedResult(e ast.Expr) bool {
	id, isIdent := ast.Unparen(e).(*ast.Ident)
	return isIdent && s.named[s.info.Uses[id]]
}

// assigned records, for an assignment to a named result that holds interface
// values, a short declaration's included, the type of the value assigned and the
// syntax of the expression, whose boxed values are seeds too; a bare return
// returns those values.
func (s *mayReadSeeds) assigned(assign *ast.AssignStmt) {
	for i, lhs := range assign.Lhs {
		if !s.namedResult(lhs) {
			continue
		}
		slot, _ := s.slot(assign, i)
		s.add(slot)
		rhs := assign.Rhs[min(i, len(assign.Rhs)-1)]
		s.ranges = append(s.ranges, posRange{from: rhs.Pos(), to: rhs.End()})
	}
}

// redeclared records, for a short declaration that assigns again to a variable of
// interface type, the boxing of the concrete value it assigns, which
// [facts.Conversions] does not list; a range then holds it like any other site.
func (s *mayReadSeeds) redeclared(assign *ast.AssignStmt) {
	if assign.Tok != token.DEFINE {
		return
	}
	for i, lhs := range assign.Lhs {
		id, _ := lhs.(*ast.Ident)
		if v, reused := s.info.Uses[id].(*types.Var); !reused || !types.IsInterface(v.Type()) {
			continue
		}
		if from, at := s.slot(assign, i); from != nil && !types.IsInterface(from) {
			s.unlisted = append(s.unlisted, facts.Conversion{From: from, Site: at})
		}
	}
}

// instantiated records each type argument of an instantiation an identifier names,
// which a generic function may box into a value it hands on and which
// [facts.Conversions] lists only where the constraint requires a method; a range
// then holds it like any other site.
func (s *mayReadSeeds) instantiated(id *ast.Ident) {
	if inst, generic := s.info.Instances[id]; generic {
		for arg := range inst.TypeArgs.Types() {
			s.unlisted = append(s.unlisted, facts.Conversion{From: arg, Site: id.Pos()})
		}
	}
}

// slot is the type of the value an assignment gives its destination at i, and where
// that value is written: the one multi-valued operand's for every destination.
func (s *mayReadSeeds) slot(assign *ast.AssignStmt, i int) (types.Type, token.Pos) {
	if len(assign.Rhs) == len(assign.Lhs) {
		return s.boxedType(assign.Rhs[i]), assign.Rhs[i].Pos()
	}
	rhs := assign.Rhs[0]
	if tuple, isTuple := s.info.TypeOf(rhs).(*types.Tuple); isTuple && i < tuple.Len() {
		return tuple.At(i).Type(), rhs.Pos()
	}
	return s.info.TypeOf(rhs), rhs.Pos()
}

// ranged records, for a range clause assigning to a named result that holds
// interface values, the type the clause yields that destination, through a type
// parameter's core type, and the syntax of the ranged expression, whose boxed values
// are seeds too. A value it yields a destination of interface type is handed on
// there, which [facts.Conversions] does not list over a type parameter. Where the
// clause's type does not tell the type it yields a destination, such as over a type
// parameter whose core type is lost or a function whose yield parameter is a type
// parameter, that type is lost: for a named result at once, and for any other where
// the range is selected.
func (s *mayReadSeeds) ranged(r *ast.RangeStmt) {
	if r.Tok != token.ASSIGN {
		return
	}
	key, value := facts.RangeTypes(s.coreOf(s.info.TypeOf(r.X)))
	result := false
	for _, one := range [...]struct {
		to      ast.Expr
		yielded types.Type
	}{{r.Key, key}, {r.Value, value}} {
		if one.to == nil {
			continue
		}
		dest := s.info.TypeOf(one.to) // nil for the blank identifier
		lost := one.yielded == nil
		switch {
		case s.namedResult(one.to):
			s.add(one.yielded)
			s.unknown = s.unknown || lost
			result = true
		case dest != nil && types.IsInterface(dest):
			s.unlisted = append(s.unlisted, facts.Conversion{From: one.yielded, Site: r.X.Pos()})
			if lost {
				s.lost = append(s.lost, r.X.Pos())
			}
		}
	}
	if result {
		s.ranges = append(s.ranges, posRange{from: r.X.Pos(), to: r.X.End()})
	}
}

// termsAnswer is what a constraint's type terms give ([mayReadSeeds.termsCore]).
type termsAnswer struct {
	core  types.Type
	terms bool
}

// coreOf is the type a value of type t ranges and calls as: for a type parameter,
// the one underlying type its constraint's type terms give, through the constraints
// it embeds at any depth, nil where they give several or none; t itself for anything
// else.
func (s *mayReadSeeds) coreOf(t types.Type) types.Type {
	param, isParam := types.Unalias(t).(*types.TypeParam)
	if !isParam {
		return t
	}
	return s.termsCore(param.Constraint()).core
}

// termsCore is the one underlying type the type terms of a constraint, or of one of
// its terms, give, nil where they give several, and whether it lists a type term at
// all: one that lists only methods, or comparable, lists none and counts for nothing
// in the constraint that embeds it. It reads the terms as written and does not
// compute the type set they meet in. Two terms give one underlying type only where
// theirs are the same go/types value, as for `type B A`: types declared apart with
// equal underlying types give several, so the core type is lost and the pass fails
// closed, where a comparison of structure would take work without bound in the size
// of the types. Each constraint is answered once, so constraints that embed the same
// ones are not read again.
func (s *mayReadSeeds) termsCore(t types.Type) termsAnswer {
	u := t.Underlying()
	if known, answered := s.cores[u]; answered {
		return known
	}
	answer := termsAnswer{core: u, terms: true}
	switch u := u.(type) {
	case *types.Union:
		answer.core = s.unionCore(u)
	case *types.Interface:
		answer = s.embeddedCore(u)
	}
	s.cores[u] = answer
	return answer
}

// unionCore is the one underlying type of every term of a union, nil where they
// give several or a term lists no type term.
func (s *mayReadSeeds) unionCore(u *types.Union) types.Type {
	var core types.Type
	for term := range u.Terms() {
		one := s.termsCore(term.Type())
		if !one.terms || one.core == nil || (core != nil && core != one.core) {
			return nil
		}
		core = one.core
	}
	return core
}

// embeddedCore is the one underlying type every constraint an interface embeds that
// lists a type term agrees on, and whether one lists a type term.
func (s *mayReadSeeds) embeddedCore(iface *types.Interface) termsAnswer {
	var answer termsAnswer
	for embedded := range iface.EmbeddedTypes() {
		one := s.termsCore(embedded)
		if !one.terms {
			continue
		}
		if one.core == nil || (answer.terms && answer.core != one.core) {
			return termsAnswer{terms: true}
		}
		answer = one
	}
	return answer
}

// boxedInside records as a seed the concrete type of every value a recorded site
// inside a recorded range boxes or hands on, whatever the site: a value a literal
// returns, holds in a local before it returns it, or puts in a container it returns,
// a value boxed into a named result's value, an assertion's derived value, a type
// argument and a recorded conversion of a sibling destination's value. A site that
// may hand on nothing still seeds, so the pass withholds too much rather than too
// little.
func (s *mayReadSeeds) boxedInside(merged []posRange, sets ...[]facts.Conversion) {
	for _, sites := range sets {
		for i := range sites {
			if inRanges(merged, sites[i].Site) {
				s.add(sites[i].From)
			}
		}
	}
}

// inRanges reports whether a position falls inside one of the merged ranges.
func inRanges(merged []posRange, at token.Pos) bool {
	after := sort.Search(len(merged), func(j int) bool { return merged[j].from > at })
	return after > 0 && at < merged[after-1].to
}

// mergeRanges orders ranges by start and joins the ones that overlap.
func mergeRanges(ranges []posRange) []posRange {
	slices.SortFunc(ranges, func(a, b posRange) int { return int(a.from) - int(b.from) })
	var merged []posRange
	for _, one := range ranges {
		if n := len(merged); n > 0 && one.from < merged[n-1].to {
			merged[n-1].to = max(merged[n-1].to, one.to)
			continue
		}
		merged = append(merged, one)
	}
	return merged
}

// mayReadWalk is the may-read walk over one configuration.
type mayReadWalk struct {
	in    *Program
	seen  map[types.Type]bool // keyed by the type value itself, never its spelling: two equally spelled struct types are two keys
	found map[inventory.SymbolID]bool
	work  int
	limit int
}

// counted reports whether the run's mode counts the file writing a position, from
// the file and its build: only a counted file's syntax is read.
func counted(in *Program, at token.Pos) bool {
	site := Exemption{File: in.Resolve.File(at), Build: in.Resolve.Build(at)}
	return holdsInMode(&site, in.Mode)
}

// walk records every field reachable from one type: every field of a struct, at any
// depth through fields, pointers, arrays, slices and map keys and values. An
// interface, a type parameter, a channel and a function stop it. It reports false
// once the work, charged before a type's edges are listed, passes the limit.
func (w *mayReadWalk) walk(t types.Type) bool {
	queue := []types.Type{t}
	for len(queue) > 0 {
		one := types.Unalias(queue[len(queue)-1])
		queue = queue[:len(queue)-1]
		if w.seen[one] {
			continue
		}
		w.seen[one] = true
		st, isStruct := one.Underlying().(*types.Struct)
		if !isStruct {
			next := elements(one.Underlying())
			if w.work += 1 + len(next); w.work > w.limit {
				return false
			}
			queue = append(queue, next...)
			continue
		}
		if w.work += 1 + st.NumFields(); w.work > w.limit {
			return false
		}
		for field := range st.Fields() {
			if id, held := w.in.Resolve.Object(field.Origin()); held {
				w.found[id] = true
			}
			queue = append(queue, field.Type())
		}
	}
	return true
}

// elements is the types the values of a pointer, an array, a slice or a map hold:
// the element, and a map's key too.
func elements(u types.Type) []types.Type {
	switch u := u.(type) {
	case *types.Pointer:
		return []types.Type{u.Elem()}
	case *types.Array:
		return []types.Type{u.Elem()}
	case *types.Slice:
		return []types.Type{u.Elem()}
	case *types.Map:
		return []types.Type{u.Key(), u.Elem()}
	default:
		return nil
	}
}

// everyField is every field of the program, which is what the walk answers once its
// work passes the limit.
func everyField(in *Program) []inventory.SymbolID {
	var found []inventory.SymbolID
	for i := range in.Symbols {
		if in.Symbols[i].Kind == inventory.KindField {
			found = append(found, in.Symbols[i].ID)
		}
	}
	slices.Sort(found)
	return found
}

// resultHoldsInterface reports whether a signature has a result that holds
// interface values ([carrier.interfaces]).
func (s *mayReadSeeds) resultHoldsInterface(sig *types.Signature) bool {
	if sig == nil {
		return false
	}
	for v := range sig.Results().Variables() {
		if s.carries.interfaces(v.Type()) {
			return true
		}
	}
	return false
}

// carrier answers which types hold interface values, each answer kept for the
// configuration, under a limit of work it shares across every question.
type carrier struct {
	memo  map[types.Type]bool // keyed by the type value itself, like [mayReadWalk.seen]
	path  map[types.Type]int  // the types being answered, by depth, which a cycle meets again
	work  int
	limit int
	over  bool // the work passed the limit: the pass answers every field
}

// interfaces reports whether a value of type t holds interface values: t is an
// interface or a type parameter, or a pointer, array, slice, channel or map whose
// element or key, at any depth, is one. A struct's fields are stores the graph
// follows wherever the struct goes, so a struct carries none. Past the limit it
// answers true and marks the pass over.
func (c *carrier) interfaces(t types.Type) bool {
	if c.path == nil {
		c.path = make(map[types.Type]int)
	}
	held, _ := c.answer(t, 0)
	return held
}

// noCycle is the depth [carrier.answer] reports for an answer no type still being
// answered took part in.
const noCycle = int(^uint(0) >> 1)

// answer is [carrier.interfaces] for one type at a depth of the question, and the
// least depth of a type still being answered that a false answer met again. A
// false answer is kept only once every type it met is answered, since one met on
// the way may still turn true.
func (c *carrier) answer(t types.Type, depth int) (held bool, cycle int) {
	t = types.Unalias(t)
	if held, known := c.memo[t]; known {
		return held, noCycle
	}
	if at, open := c.path[t]; open {
		return false, at
	}
	c.work++
	if c.over || c.work > c.limit {
		c.over = true
		return true, noCycle
	}
	if types.IsInterface(t) {
		c.memo[t] = true
		return true, noCycle
	}
	next := elements(t.Underlying())
	if ch, isChan := t.Underlying().(*types.Chan); isChan {
		next = []types.Type{ch.Elem()}
	}
	c.path[t] = depth
	defer delete(c.path, t)
	cycle = noCycle
	for _, one := range next {
		h, low := c.answer(one, depth+1)
		if h {
			c.memo[t] = true
			return true, noCycle
		}
		cycle = min(cycle, low)
	}
	if cycle >= depth {
		c.memo[t] = false
		return false, noCycle
	}
	return false, cycle
}
