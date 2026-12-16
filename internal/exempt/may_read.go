package exempt

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"sort"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
)

// mayReadLimit is how much work the may-read walk does over one configuration, in
// types and edges queued, before it stops and answers every field of the program.
const mayReadLimit = 1 << 16

// mayRead is every field a reader the reference graph does not see may read: each
// field reachable from the type of an operand of reflect.DeepEqual, which compares
// every field at any depth, and from the type of each concrete value boxed inside a
// function literal whose result holds interface values, or into a value assigned to
// a named result that holds them, because the store graph links neither to a
// caller, so the value may reach any reader the caller hands it to. Only a site the
// run's mode counts starts the walk ([holdsInMode]). It retains nothing: the
// findings pass withholds a write-only finding about such a field after every other
// decision ([Computed.MayRead]).
func mayRead(in *Program) ([]inventory.SymbolID, error) {
	return mayReadWithin(in, mayReadLimit)
}

// mayReadWithin is [mayRead] under a limit of work.
func mayReadWithin(in *Program, limit int) ([]inventory.SymbolID, error) {
	s := &mayReadSeeds{}
	for _, p := range in.Facts.Program() {
		for _, file := range in.Facts.Files(p) {
			s.info = p.TypesInfo
			ast.Inspect(file, s.visit)
		}
	}
	s.boxedInside(in.programConversions)

	w := &mayReadWalk{in: in, seen: make(map[types.Type]bool), found: make(map[inventory.SymbolID]bool), limit: limit}
	for _, seed := range s.seeds {
		counted, err := w.counted(seed.at)
		if err != nil {
			return nil, err
		}
		if counted && !w.walk(seed.t) {
			return everyField(in), nil
		}
	}
	found := make([]inventory.SymbolID, 0, len(w.found))
	for id := range w.found {
		found = append(found, id)
	}
	slices.Sort(found)
	return found, nil
}

// mayReadSeed is one type the walk starts from and the site that hands it on.
type mayReadSeed struct {
	t  types.Type
	at token.Pos
}

// posRange is the syntax of one expression or function literal.
type posRange struct{ from, to token.Pos }

// mayReadSeeds collects the walk's starting types in one pass over the syntax.
type mayReadSeeds struct {
	info   *types.Info
	seeds  []mayReadSeed
	ranges []posRange // the function literals and the named-result values whose boxed values are seeds
}

// visit records the seeds one node starts: the operands of a DeepEqual call, the
// syntax of a function literal whose result holds interface values, and the values
// a function assigns to such a named result.
func (s *mayReadSeeds) visit(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.CallExpr:
		if s.deepEqual(n.Fun) {
			for _, arg := range n.Args {
				s.add(s.boxedType(arg), arg.Pos())
			}
		}
	case *ast.FuncLit:
		if sig, _ := s.info.TypeOf(n).(*types.Signature); resultHoldsInterface(sig) {
			s.ranges = append(s.ranges, posRange{from: n.Pos(), to: n.End()})
		}
		s.namedResults(n.Type, n.Body)
	case *ast.FuncDecl:
		s.namedResults(n.Type, n.Body)
	}
	return true
}

// add records one seed, each component of a value of several results its own.
func (s *mayReadSeeds) add(t types.Type, at token.Pos) {
	if tuple, isTuple := t.(*types.Tuple); isTuple {
		for v := range tuple.Variables() {
			s.add(v.Type(), at)
		}
		return
	}
	if t != nil && !types.IsInterface(t) {
		s.seeds = append(s.seeds, mayReadSeed{t: t, at: at})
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

// namedResults records, for every assignment to a named result that holds interface
// values anywhere in a function's syntax, deferred literals included, the type of
// the value assigned and the syntax of the expression, whose boxed values are seeds
// too; a bare return returns those values.
func (s *mayReadSeeds) namedResults(t *ast.FuncType, body *ast.BlockStmt) {
	if t == nil || t.Results == nil || body == nil {
		return
	}
	named := make(map[types.Object]bool)
	for _, field := range t.Results.List {
		for _, name := range field.Names {
			if obj := s.info.Defs[name]; obj != nil && carriesInterface(obj.Type()) {
				named[obj] = true
			}
		}
	}
	if len(named) == 0 {
		return
	}
	ast.Inspect(body, func(n ast.Node) bool {
		assign, isAssign := n.(*ast.AssignStmt)
		if !isAssign {
			return true
		}
		for i, lhs := range assign.Lhs {
			id, isIdent := ast.Unparen(lhs).(*ast.Ident)
			if !isIdent || !named[s.info.Uses[id]] {
				continue
			}
			rhs, slot := assign.Rhs[0], s.info.TypeOf(assign.Rhs[0])
			if len(assign.Rhs) == len(assign.Lhs) {
				rhs, slot = assign.Rhs[i], s.boxedType(assign.Rhs[i])
			} else if tuple, isTuple := slot.(*types.Tuple); isTuple && i < tuple.Len() {
				slot = tuple.At(i).Type()
			}
			s.add(slot, rhs.Pos())
			s.ranges = append(s.ranges, posRange{from: rhs.Pos(), to: rhs.End()})
		}
		return true
	})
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
			s.seeds = append(s.seeds, mayReadSeed{t: site.From, at: site.Site})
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

// counted reports whether the run's mode counts a site, which is what lets the site
// start the walk.
func (w *mayReadWalk) counted(at token.Pos) (bool, error) {
	if _, _, err := w.in.Resolve.Site(at); err != nil {
		return false, err
	}
	site := Exemption{File: w.in.Resolve.File(at), Build: w.in.Resolve.Build(at)}
	return holdsInMode(&site, w.in.Mode), nil
}

// walk records every field reachable from one type: every field of a struct, at any
// depth through fields, pointers, arrays, slices and map keys and values. An
// interface or a type parameter stops it, as do channels and functions, which a deep
// reader compares by identity. It reports false once the work passes the limit.
func (w *mayReadWalk) walk(t types.Type) bool {
	queue := []types.Type{t}
	for len(queue) > 0 {
		one := types.Unalias(queue[len(queue)-1])
		queue = queue[:len(queue)-1]
		if w.seen[one] {
			continue
		}
		w.seen[one] = true
		next := heldTypes(one)
		if w.work += 1 + len(next); w.work > w.limit {
			return false
		}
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
// interface values ([carriesInterface]).
func resultHoldsInterface(sig *types.Signature) bool {
	if sig == nil {
		return false
	}
	for v := range sig.Results().Variables() {
		if carriesInterface(v.Type()) {
			return true
		}
	}
	return false
}

// carriesInterface reports whether a value of type t holds interface values: t is an
// interface or a type parameter, or a pointer, array, slice, channel or map whose
// element or key, at any depth, is one. A struct's fields are stores the graph
// follows wherever the struct goes, so a struct carries none.
func carriesInterface(t types.Type) bool {
	seen := make(map[types.Type]bool)
	queue := []types.Type{t}
	for len(queue) > 0 {
		one := types.Unalias(queue[len(queue)-1])
		queue = queue[:len(queue)-1]
		if seen[one] {
			continue
		}
		seen[one] = true
		if types.IsInterface(one) {
			return true
		}
		switch u := one.Underlying().(type) {
		case *types.Pointer:
			queue = append(queue, u.Elem())
		case *types.Array:
			queue = append(queue, u.Elem())
		case *types.Slice:
			queue = append(queue, u.Elem())
		case *types.Chan:
			queue = append(queue, u.Elem())
		case *types.Map:
			queue = append(queue, u.Key(), u.Elem())
		}
	}
	return false
}
