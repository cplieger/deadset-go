package facts

import (
	"go/ast"
	"go/token"
	"go/types"
	"strconv"

	"github.com/cplieger/deadset-go/v2/internal/load"
)

// ConversionOptions are what [Conversions] reads beyond the syntax to make a site of
// a value of a type parameter's type converted to an interface, which converts each
// type argument the parameter stands for there.
type ConversionOptions struct {
	// Instances are the program's instantiations, which bind the type parameters.
	Instances *Instantiations

	// Sources reads a generic declared outside the program, whose body may convert
	// a value of its type parameter's type to an interface.
	Sources *load.Sources

	// Program is the program's packages, the target's and every loaded consumer's.
	Program map[*types.Package]bool

	// Types is every type a value of an unknown binding may be: a pointer to each
	// defined type that is no interface the target declares, whose method set holds
	// the type's own.
	Types []types.Type

	// Published states that the target is a library, whose exported generics an
	// outside program instantiates as it likes.
	Published bool
}

// boxed is one conversion of a value of a type parameter's type, or of a pointer to
// one, to an interface, written in the program.
type boxed struct {
	param   *types.TypeParam
	dst     types.Type
	iface   *types.Interface
	callee  *types.Package
	pos     token.Pos
	holder  token.Pos
	pointer bool
	outside bool // converted in an outside generic's body, at the program's instantiation
}

// boxedParam is the type parameter a value of type t is, or points to, and false for
// any other type.
func boxedParam(t types.Type) (param *types.TypeParam, pointer, ok bool) {
	t = types.Unalias(t)
	if p, isPointer := t.(*types.Pointer); isPointer {
		param, ok = types.Unalias(p.Elem()).(*types.TypeParam)
		return param, true, ok
	}
	param, ok = t.(*types.TypeParam)
	return param, false, ok
}

// outsideInstance is one instantiation, written in the program, of a generic a
// package outside the program declares.
type outsideInstance struct {
	obj    types.Object
	args   *types.TypeList
	pos    token.Pos
	holder token.Pos
}

// boxedSites appends, for each conversion of a value of a type parameter's type the
// program writes and each instantiation of an outside generic whose body writes one
// ([boxSummaries]), a site converting each type the parameter stands for to the
// interface, held by the declaration holding the conversion or the instantiation. An
// outside generic's site names its package as the callee, whose source's assertions
// the value then meets.
// Where a binding is unknown ([Instantiations.Bound]), each of the options' types is
// converted there, so the value's type is never left out.
func (s *conversionScan) boxedSites() {
	if s.options == nil {
		return
	}
	seen := make(map[string]bool)
	for i := range s.boxes {
		b := &s.boxes[i]
		bound, known := s.options.Instances.Bound(b.param, s.options.Published)
		s.keepBound(b, bound, known, b.pointer, b.dst, b.iface, seen)
	}
	summaries := boxSummaries{sources: s.options.Sources, held: make(map[string][]boxEntry)}
	for i := range s.outside {
		o := &s.outside[i]
		params := typeParamsOf(o.obj)
		for _, entry := range summaries.of(o.obj) {
			if entry.index >= o.args.Len() || entry.index >= params.Len() {
				continue
			}
			dst := closedDestination(entry.dst, params, o.args)
			b := &boxed{dst: dst, iface: interfaceOf(dst), pos: o.pos, holder: o.holder, callee: o.obj.Pkg(), outside: true}
			if b.iface == nil {
				continue
			}
			bound, known, pointer := s.argumentBound(o.args.At(entry.index), entry.pointer)
			s.keepBound(b, bound, known, pointer, dst, b.iface, seen)
		}
	}
}

// argumentBound is the types one type argument of an outside generic stands for: the
// argument itself, the bindings of the program's type parameter it is, and false
// where those are unknown or it is built from a type parameter some other way.
func (s *conversionScan) argumentBound(arg types.Type, pointer bool) (bound []types.Type, known, isPointer bool) {
	if len(TypeParamsIn(arg)) == 0 {
		return []types.Type{arg}, true, pointer
	}
	param, wrapped, isParam := boxedParam(arg)
	if !isParam || (wrapped && pointer) {
		return nil, false, pointer
	}
	bound, known = s.options.Instances.Bound(param, s.options.Published)
	return bound, known, pointer || wrapped
}

// keepBound adds the sites one conversion makes for the types its parameter stands
// for, or for every type of the options where those are unknown, each once per
// holder and interface where unknown.
func (s *conversionScan) keepBound(b *boxed, bound []types.Type, known, pointer bool, dst types.Type, iface *types.Interface, seen map[string]bool) {
	if !known {
		key := spell(dst) + "\x00" + strconv.Itoa(int(b.holder))
		if seen[key] {
			return
		}
		seen[key] = true
		bound, pointer = s.options.Types, false
	}
	for _, t := range bound {
		if pointer {
			t = types.NewPointer(t)
		}
		if !concrete(t) {
			continue
		}
		s.sites = append(s.sites, Conversion{From: t, Interface: dst, To: iface, Name: spell(dst), Site: b.pos, Callee: b.callee, Outside: b.outside})
		s.holders = append(s.holders, b.holder)
	}
}

// closedDestination is the interface type an outside generic converts to, with its
// type parameters replaced by an instantiation's arguments, and the empty interface
// where that leaves a type parameter behind, which every value reaches.
func closedDestination(dst types.Type, params *types.TypeParamList, args *types.TypeList) types.Type {
	if len(TypeParamsIn(dst)) == 0 {
		return dst
	}
	if closed := substituted(dst, params, args); len(TypeParamsIn(closed)) == 0 {
		return closed
	}
	return types.NewInterfaceType(nil, nil).Complete()
}

// boxEntry is one type parameter, by its index among the generic's, a value of whose
// type, or of a pointer to which, the generic's body converts to an interface.
type boxEntry struct {
	dst     types.Type
	index   int
	pointer bool
}

// boxSummaries answers, for a generic declared outside the program, which of its type
// parameters its body converts to an interface, directly or through a generic it
// instantiates with one of them, each generic's answer computed once from its
// package's source ([load.Sources.Read]). A generic whose source the load cannot read,
// and one met again while its own answer is being computed, as two generics that
// instantiate each other are, count as converting each of their type parameters to
// the empty interface, so the answer never depends on which is read first.
type boxSummaries struct {
	sources *load.Sources
	held    map[string][]boxEntry
	reading map[string]bool // the generics whose answer is being computed
}

// of is the entries of one generic function or type.
func (b *boxSummaries) of(obj types.Object) []boxEntry {
	key := genericKey(obj)
	if held, known := b.held[key]; known {
		return held
	}
	params := typeParamsOf(obj)
	if b.reading[key] {
		return everyParam(params)
	}
	source, read := b.sources.Read(obj.Pkg())
	if !read || !source.Complete {
		all := everyParam(params)
		b.held[key] = all
		return all
	}
	if b.reading == nil {
		b.reading = make(map[string]bool)
	}
	b.reading[key] = true
	var found []boxEntry
	for _, decl := range genericBodies(source, obj) {
		found = append(found, b.bodyEntries(source, decl)...)
	}
	delete(b.reading, key)
	b.held[key] = found
	return found
}

// everyParam is the entries of a generic that converts each of its type parameters
// to the empty interface.
func everyParam(params *types.TypeParamList) []boxEntry {
	all := make([]boxEntry, 0, params.Len())
	for i := range params.Len() {
		all = append(all, boxEntry{index: i, dst: types.NewInterfaceType(nil, nil).Complete()})
	}
	return all
}

// genericKey names one generic function, method or type by its package, its
// receiver's type and its name.
func genericKey(obj types.Object) string {
	key := obj.Pkg().Path() + "." + obj.Name()
	if fn, isFunc := obj.(*types.Func); isFunc {
		if recv := fn.Signature().Recv(); recv != nil {
			key = obj.Pkg().Path() + "." + receiverTypeName(recv.Type()) + "." + obj.Name()
		}
	}
	return key
}

// receiverTypeName is the name of the defined type a receiver of type t is, or points to.
func receiverTypeName(t types.Type) string {
	if pointer, isPointer := types.Unalias(t).(*types.Pointer); isPointer {
		t = pointer.Elem()
	}
	if named, isNamed := types.Unalias(t).(*types.Named); isNamed {
		return named.Obj().Name()
	}
	return ""
}

// genericBody is one declaration a generic's code stands in, and the type parameters
// its body names in the generic's order: a function's own, a method's receiver's.
type genericBody struct {
	decl   *ast.FuncDecl
	params *types.TypeParamList
}

// genericBodies is the declaration of a generic function, or every method of a
// generic type, in a source reading of its package.
func genericBodies(source *load.Source, obj types.Object) []genericBody {
	_, isType := obj.(*types.TypeName)
	var found []genericBody
	for _, f := range source.Files {
		for _, d := range f.Decls {
			decl, isFunc := d.(*ast.FuncDecl)
			if !isFunc || decl.Body == nil {
				continue
			}
			declared, _ := source.Info.Defs[decl.Name].(*types.Func)
			if declared == nil {
				continue
			}
			sig := declared.Signature()
			switch {
			case isType && sig.Recv() != nil && receiverTypeName(sig.Recv().Type()) == obj.Name():
				found = append(found, genericBody{decl: decl, params: sig.RecvTypeParams()})
			case !isType && decl.Name.Name == obj.Name() && sameReceiver(sig, obj):
				found = append(found, genericBody{decl: decl, params: sig.TypeParams()})
			}
		}
	}
	return found
}

// sameReceiver reports whether a declared signature has the receiver obj has, none
// for a function.
func sameReceiver(sig *types.Signature, obj types.Object) bool {
	fn, _ := obj.(*types.Func)
	want := ""
	if fn != nil && fn.Signature().Recv() != nil {
		want = receiverTypeName(fn.Signature().Recv().Type())
	}
	got := ""
	if sig.Recv() != nil {
		got = receiverTypeName(sig.Recv().Type())
	}
	return got == want
}

// bodyEntries is what one generic body converts: each value of its type parameter's
// type it converts to an interface, and what each generic it instantiates with one of
// its type parameters converts in turn.
func (b *boxSummaries) bodyEntries(source *load.Source, body genericBody) []boxEntry {
	index := make(map[*types.TypeParam]int)
	for i := range body.params.Len() {
		index[body.params.At(i)] = i
	}
	scan := &conversionScan{info: source.Info, collect: true}
	ast.Inspect(body.decl, scan.visit)
	var found []boxEntry
	for _, boxed := range scan.boxes {
		if i, own := index[boxed.param]; own {
			found = append(found, boxEntry{index: i, pointer: boxed.pointer, dst: boxed.dst})
		}
	}
	ast.Inspect(body.decl.Body, func(n ast.Node) bool {
		if sel, isSelector := n.(*ast.SelectorExpr); isSelector {
			if generic, args, selected := selectedGeneric(source.Info, sel); selected {
				found = append(found, b.forwarded(generic, args, index)...)
			}
			return true
		}
		id, isIdent := n.(*ast.Ident)
		if !isIdent {
			return true
		}
		inst, instantiated := source.Info.Instances[id]
		callee := source.Info.Uses[id]
		if !instantiated || callee == nil || callee.Pkg() == nil {
			return true
		}
		found = append(found, b.forwarded(callee, inst.TypeArgs, index)...)
		return true
	})
	return found
}

// selectedGeneric is the generic type, and the type arguments of its instance, whose
// method a selector names: the method's receiver, followed through a pointer and
// through the embedding that promotes it, so an instance the code reaches by
// inference, a constructor's result or a field's type, and never spells is found too.
func selectedGeneric(info *types.Info, sel *ast.SelectorExpr) (types.Object, *types.TypeList, bool) {
	selection := info.Selections[sel]
	if selection == nil || selection.Kind() == types.FieldVal {
		return nil, nil, false
	}
	method, isMethod := selection.Obj().(*types.Func)
	if !isMethod || method.Signature().Recv() == nil {
		return nil, nil, false
	}
	recv := types.Unalias(method.Signature().Recv().Type())
	if pointer, isPointer := recv.(*types.Pointer); isPointer {
		recv = types.Unalias(pointer.Elem())
	}
	named, isNamed := recv.(*types.Named)
	if !isNamed || named.TypeArgs().Len() == 0 || named.Obj().Pkg() == nil {
		return nil, nil, false
	}
	if _, isInterface := named.Underlying().(*types.Interface); isInterface {
		return nil, nil, false
	}
	return named.Origin().Obj(), named.TypeArgs(), true
}

// forwarded is the entries a generic one body instantiates contributes to the body's
// own: each conversion of the callee's type parameter at an index the body binds to
// one of its own type parameters, or to a pointer to one.
func (b *boxSummaries) forwarded(callee types.Object, args *types.TypeList, index map[*types.TypeParam]int) []boxEntry {
	var found []boxEntry
	for _, entry := range b.of(callee) {
		if entry.index >= args.Len() {
			continue
		}
		param, wrapped, isParam := boxedParam(args.At(entry.index))
		i, own := index[param]
		if !isParam || !own || (wrapped && entry.pointer) {
			continue
		}
		found = append(found, boxEntry{index: i, pointer: wrapped || entry.pointer, dst: entry.dst})
	}
	return found
}
