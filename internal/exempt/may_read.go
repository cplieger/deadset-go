package exempt

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"sort"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// mayReadLimit is how much work each half of the may-read pass does over one
// configuration before it stops and answers every field of the program: the
// questions of which types hold interface values, one unit per type answered
// afresh, and the walk from the seeds, one unit per type walked and per edge it
// queues.
const mayReadLimit = 1 << 16

// mayRead is every field a reader the reference graph does not see may read: each
// field reachable from the type of an operand of reflect.DeepEqual, which compares
// fields at any depth, and from the type of each concrete value boxed inside a
// function literal whose result holds interface values, or into a value assigned to
// a named result that holds them, because the store graph links neither to a
// caller, so the value may reach any reader the caller hands it to. Only a site the
// run's mode counts is read ([holdsInMode]). It retains nothing: the
// findings pass withholds a write-only finding about such a field after every other
// decision ([Computed.MayRead]). The walk is a conservative reach rule, not a model
// of either reader ([mayReadWalk.walk]).
func mayRead(in *Program) []inventory.SymbolID {
	return mayReadWithin(in, mayReadLimit)
}

// mayReadIn is [mayRead] where the detector table holds the encoding-reflection
// class and the options leave it on, and nothing otherwise or for a program with
// no loaded syntax.
func mayReadIn(in *Program, detectors map[vocab.Exemption]Detector, disabled map[vocab.Exemption]bool) []inventory.SymbolID {
	if _, carried := detectors[vocab.EncodingReflection]; !carried || disabled[vocab.EncodingReflection] || in.Facts == nil {
		return nil
	}
	return mayRead(in)
}

// mayReadWithin is [mayRead] under a limit of work.
func mayReadWithin(in *Program, limit int) []inventory.SymbolID {
	s := &mayReadSeeds{seeded: make(map[types.Type]bool), named: make(map[types.Object]bool), carries: carrier{memo: make(map[types.Type]bool), limit: limit}}
	for p, file := range inventory.Sources(in.Facts.Program(), in.Resolve.Positions().Fset) { // each file once
		if !counted(in, file.Pos()) {
			continue
		}
		s.info = p.TypesInfo
		ast.Inspect(file, s.visit)
		if s.carries.over {
			return everyField(in)
		}
	}
	s.boxedInside(in.programConversions)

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
	info    *types.Info
	seeds   []types.Type          // each once
	seeded  map[types.Type]bool   // keyed by the type value itself, like [mayReadWalk.seen]
	ranges  []posRange            // the function literals and the named-result values whose boxed values are seeds
	named   map[types.Object]bool // the named results that hold interface values
	carries carrier
}

// visit records the seeds one node starts: the operands of a DeepEqual call, the
// syntax of a function literal whose result holds interface values, and the values
// a function assigns to such a named result. A function's named results are met
// before its body, deferred literals included. It stops once the question of which
// types hold interface values passes its limit.
func (s *mayReadSeeds) visit(n ast.Node) bool {
	if s.carries.over {
		return false
	}
	switch n := n.(type) {
	case *ast.CallExpr:
		if s.deepEqual(n.Fun) {
			for _, arg := range n.Args {
				s.add(s.boxedType(arg))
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
	}
	return true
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

// deepEqual reports whether a callee expression names reflect.DeepEqual.
func (s *mayReadSeeds) deepEqual(fun ast.Expr) bool {
	var id *ast.Ident
	switch f := ast.Unparen(fun).(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return false
	}
	fn, isFunc := s.info.Uses[id].(*types.Func)
	return isFunc && fn.Pkg() != nil && fn.Pkg().Path() == reflectPackage && fn.Name() == "DeepEqual"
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

// assigned records, for an assignment to a named result that holds interface
// values, the type of the value assigned and the syntax of the expression, whose
// boxed values are seeds too; a bare return returns those values.
func (s *mayReadSeeds) assigned(assign *ast.AssignStmt) {
	for i, lhs := range assign.Lhs {
		id, isIdent := ast.Unparen(lhs).(*ast.Ident)
		if !isIdent || !s.named[s.info.Uses[id]] {
			continue
		}
		rhs, slot := assign.Rhs[0], s.info.TypeOf(assign.Rhs[0])
		if len(assign.Rhs) == len(assign.Lhs) {
			rhs, slot = assign.Rhs[i], s.boxedType(assign.Rhs[i])
		} else if tuple, isTuple := slot.(*types.Tuple); isTuple && i < tuple.Len() {
			slot = tuple.At(i).Type()
		}
		s.add(slot)
		s.ranges = append(s.ranges, posRange{from: rhs.Pos(), to: rhs.End()})
	}
}

// boxedInside records as a seed the concrete type of every conversion site inside a
// recorded range: a value a literal returns, holds in a local before it returns it,
// or puts in a container it returns, and a value boxed into a named result's value.
func (s *mayReadSeeds) boxedInside(sites []facts.Conversion) {
	merged := mergeRanges(s.ranges)
	for i := range sites {
		site := &sites[i]
		if types.IsInterface(site.From) {
			continue
		}
		after := sort.Search(len(merged), func(j int) bool { return merged[j].from > site.Site })
		if after > 0 && site.Site < merged[after-1].to {
			s.add(site.From)
		}
	}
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
		if w.work += 1 + heldCount(one); w.work > w.limit {
			return false
		}
		next := heldTypes(one)
		if st, isStruct := one.Underlying().(*types.Struct); isStruct {
			for field := range st.Fields() {
				if id, held := w.in.Resolve.Object(field.Origin()); held {
					w.found[id] = true
				}
			}
		}
		queue = append(queue, next...)
	}
	return true
}

// heldTypes is the types one type's values hold: a struct's field types, the element
// of a pointer, an array or a slice, and a map's key and value.
func heldTypes(t types.Type) []types.Type {
	switch u := t.Underlying().(type) {
	case *types.Struct:
		found := make([]types.Type, 0, u.NumFields())
		for field := range u.Fields() {
			found = append(found, field.Type())
		}
		return found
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

// heldCount is how many types [heldTypes] lists for t.
func heldCount(t types.Type) int {
	switch u := t.Underlying().(type) {
	case *types.Struct:
		return u.NumFields()
	case *types.Pointer, *types.Array, *types.Slice:
		return 1
	case *types.Map:
		return 2
	default:
		return 0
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
	var next []types.Type
	switch u := t.Underlying().(type) {
	case *types.Pointer:
		next = []types.Type{u.Elem()}
	case *types.Array:
		next = []types.Type{u.Elem()}
	case *types.Slice:
		next = []types.Type{u.Elem()}
	case *types.Chan:
		next = []types.Type{u.Elem()}
	case *types.Map:
		next = []types.Type{u.Key(), u.Elem()}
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
