package facts

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/cplieger/deadset-go/v2/internal/gotypes"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-go/v2/internal/scope"
	"golang.org/x/tools/go/packages"
)

// Conversion is one site where a value reaches a position typed as an interface: an
// assertion, conversion, argument, result, assignment, stored element, send, range
// assignment, or a type argument whose constraint declares methods.
//
// From is the value's type, possibly an interface, never a type parameter. To is
// the structural interface reached, stated in From's reading so [Satisfies] decides
// one against the other; Interface is the type the site names, and Name spells it as
// the site does, because a defined interface is not derivable from To.
type Conversion struct {
	From      types.Type
	Interface types.Type
	To        *types.Interface
	Callee    *types.Package // on an argument site, the package declaring the function called
	Name      string

	// Held is, on a site an assertion derives, the position of the assertion and
	// of every site it derives from: the derived site holds only while every
	// declaration holding one of them is live. Empty on a site the source writes.
	Held []token.Pos

	Site token.Pos

	// Outside marks a site of a value whose type holds a type parameter, written in
	// the program or in the body of a generic outside it that the program's
	// instantiation stands for ([conversionScan.boxedSites]): the value meets its
	// callee's own assertions whatever interface it is converted to.
	Outside bool
}

// Conversions returns every conversion site of one loaded configuration's
// packages, each file walked once ([inventory.Sources]), ordered by position, then
// by the type converted and the interface reached.
//
// A type assertion takes a value out of an interface, so it is no site itself; a
// concrete type whose value reaches the operand's interface and that implements the
// asserted one reaches the asserted interface there ([conversionScan.asserted]). A
// value whose type is or holds a type parameter converts every type the options name
// ([conversionScan.boxedSites]), when options are given.
func Conversions(at *inventory.Positions, pkgs []*packages.Package, options *ConversionOptions) []Conversion {
	s := &conversionScan{at: at, options: options}
	for p, f := range inventory.Sources(pkgs, at.Fset) {
		s.info = p.TypesInfo
		s.walk(f)
	}
	s.boxedSites()
	s.sites = append(s.sites, s.asserted()...)
	slices.SortFunc(s.sites, s.bySite)
	return s.sites
}

// conversionsIn returns the conversion sites one declaration's syntax holds,
// under the type information of the package compiling it, in syntax order.
func conversionsIn(info *types.Info, decl ast.Node) []Conversion {
	s := &conversionScan{info: info}
	ast.Inspect(decl, s.visit)
	return s.sites
}

// conversionScan accumulates the conversion sites of one loaded configuration.
type conversionScan struct {
	at         *inventory.Positions
	info       *types.Info    // the type information of the variant compiling the file being walked
	callee     *types.Package // the package of the call whose arguments are being recorded
	results    []types.Type   // the result types of the enclosing function
	sites      []Conversion
	holders    []token.Pos // per site, the start of the top-level declaration or specification holding it
	assertions []assertion
	options    *ConversionOptions
	boxes      []boxed           // the values whose type holds a type parameter converted to an interface
	outside    []outsideInstance // the instantiations of generics outside the program
	holder     token.Pos
	collect    bool // keep boxes with no options, for the reading of an outside generic's body
}

// walk visits one file a top-level declaration, or a specification of a group, at
// a time, so each site records the one that holds it.
func (s *conversionScan) walk(f *ast.File) {
	for _, decl := range f.Decls {
		gen, grouped := decl.(*ast.GenDecl)
		if !grouped {
			s.holder = decl.Pos()
			ast.Inspect(decl, s.visit)
			continue
		}
		for _, spec := range gen.Specs {
			s.holder = spec.Pos()
			ast.Inspect(spec, s.visit)
		}
	}
}

// assertion is one type assertion or type-switch case naming an interface, on an
// operand of interface type.
type assertion struct {
	operand *types.Interface
	to      types.Type
	site    token.Pos
	holder  token.Pos
}

// bySite orders two conversions by where they are written, then by the type
// converted and the interface reached.
//
//nolint:gocritic // slices.SortFunc fixes a comparator's parameters to values.
func (s *conversionScan) bySite(a, b Conversion) int {
	p, q := s.at.Offset(a.Site), s.at.Offset(b.Site)
	if c := scope.Order(p.File, q.File); c != 0 {
		return c
	}
	if c := p.At - q.At; c != 0 {
		return c
	}
	if c := strings.Compare(a.From.String(), b.From.String()); c != 0 {
		return c
	}
	return strings.Compare(a.Name, b.Name)
}

// visit records the conversions one node carries. A function's body is walked
// under that function's result types, so a return statement knows what it returns
// into.
func (s *conversionScan) visit(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.FuncDecl:
		s.function(s.declaredSignature(n), n.Type, n.Body)
		return false
	case *ast.FuncLit:
		sig, _ := s.typeOf(n).(*types.Signature)
		s.function(sig, n.Type, n.Body)
		return false
	case *ast.ValueSpec:
		s.valueSpec(n)
	case *ast.AssignStmt:
		s.assign(n)
	case *ast.ReturnStmt:
		s.returnStmt(n)
	case *ast.CallExpr:
		s.call(n)
	case *ast.CompositeLit:
		s.composite(n)
	case *ast.SendStmt:
		s.send(n)
	case *ast.IndexExpr:
		s.mapKey(n)
	case *ast.RangeStmt:
		s.rangeStmt(n)
	case *ast.Ident, *ast.SelectorExpr:
		s.instantiation(n)
	case *ast.TypeAssertExpr:
		if n.Type != nil {
			s.assert(n.X, n.Type)
		}
	case *ast.TypeSwitchStmt:
		s.typeSwitch(n)
	}
	return true
}

// declaredSignature returns the signature of one declared function or method.
func (s *conversionScan) declaredSignature(d *ast.FuncDecl) *types.Signature {
	obj := s.info.Defs[d.Name]
	if obj == nil {
		return nil
	}
	sig, _ := obj.Type().(*types.Signature)
	return sig
}

// function walks one function under its own result types.
func (s *conversionScan) function(sig *types.Signature, t *ast.FuncType, body *ast.BlockStmt) {
	outer := s.results
	s.results = resultTypes(sig)
	if t != nil {
		ast.Inspect(t, s.visit)
	}
	if body != nil {
		ast.Inspect(body, s.visit)
	}
	s.results = outer
}

// resultTypes lists the types one signature returns.
func resultTypes(sig *types.Signature) []types.Type {
	if sig == nil {
		return nil
	}
	return gotypes.TupleTypes(sig.Results())
}

// valueSpec records a declaration that names an interface type: the satisfaction
// assertion, and every other declaration of an interface-typed variable with an
// initial value.
func (s *conversionScan) valueSpec(spec *ast.ValueSpec) {
	if spec.Type == nil || len(spec.Values) == 0 {
		return
	}
	tv, ok := s.info.Types[spec.Type]
	if !ok || !tv.IsType() {
		return
	}
	declared := make([]types.Type, len(spec.Names))
	for i := range declared {
		declared[i] = tv.Type
	}
	s.into(declared, spec.Values)
}

// assign records an assignment into a variable, a field, an element or a
// dereference of interface type. A short variable declaration gives a variable it
// declares the type of the value, so that converts nothing, while a variable it
// assigns again, already declared in the same scope, keeps its own type.
func (s *conversionScan) assign(a *ast.AssignStmt) {
	switch a.Tok {
	case token.ASSIGN:
	case token.DEFINE:
		if !slices.ContainsFunc(a.Lhs, s.redeclared) {
			return
		}
	default:
		return
	}
	declared := make([]types.Type, 0, len(a.Lhs))
	for _, l := range a.Lhs {
		if a.Tok == token.DEFINE && !s.redeclared(l) {
			declared = append(declared, nil)
			continue
		}
		declared = append(declared, s.typeOf(l))
	}
	s.into(declared, a.Rhs)
}

// redeclared reports whether one left-hand side of a short variable declaration is
// a variable declared before it, which the declaration assigns rather than declares.
func (s *conversionScan) redeclared(l ast.Expr) bool {
	id, isIdent := l.(*ast.Ident)
	if !isIdent || id.Name == "_" {
		return false
	}
	_, used := s.info.Uses[id]
	return used
}

// mapKey records a key used to index a map whose key type is an interface, which
// converts the key whether the index reads or writes.
func (s *conversionScan) mapKey(ix *ast.IndexExpr) {
	if m, isMap := coreType(s.typeOf(ix.X)).(*types.Map); isMap {
		s.record(m.Key(), ix.Index)
	}
}

// coreType is the underlying type of t, and for a type parameter the one underlying
// type every type its constraint admits shares, nil where they differ.
func coreType(t types.Type) types.Type {
	if t == nil {
		return nil
	}
	param, isParam := types.Unalias(t).(*types.TypeParam)
	if !isParam {
		return t.Underlying()
	}
	iface, _ := param.Constraint().Underlying().(*types.Interface)
	if iface == nil {
		return nil
	}
	var core types.Type
	for embedded := range iface.EmbeddedTypes() {
		for _, under := range termUnderlyings(embedded) {
			if core != nil && !types.Identical(core, under) {
				return nil
			}
			core = under
		}
	}
	return core
}

// termUnderlyings is the underlying type of each term one embedded element of a
// constraint admits: each term of a union, or the element itself.
func termUnderlyings(embedded types.Type) []types.Type {
	union, isUnion := embedded.(*types.Union)
	if !isUnion {
		return []types.Type{embedded.Underlying()}
	}
	held := make([]types.Type, 0, union.Len())
	for term := range union.Terms() {
		held = append(held, term.Type().Underlying())
	}
	return held
}

// returnStmt records a value returned into a result of interface type.
func (s *conversionScan) returnStmt(r *ast.ReturnStmt) {
	if len(r.Results) == 0 {
		return
	}
	s.into(s.results, r.Results)
}

// call records the arguments of one call, and the operand of one explicit
// conversion, which the syntax spells the same way.
func (s *conversionScan) call(c *ast.CallExpr) {
	tv, ok := s.info.Types[c.Fun]
	if !ok {
		return
	}
	if tv.IsType() {
		if len(c.Args) == 1 {
			s.record(tv.Type, c.Args[0])
		}
		return
	}
	sig, ok := tv.Type.Underlying().(*types.Signature)
	if !ok {
		return
	}
	s.errorsAs(c)
	held := s.callee
	s.callee = s.calleePackage(c.Fun)
	defer func() { s.callee = held }()
	// One call supplying every parameter from one multi-valued operand.
	if len(c.Args) == 1 && !c.Ellipsis.IsValid() {
		if tuple, ok := s.typeOf(c.Args[0]).(*types.Tuple); ok {
			for i := range tuple.Len() {
				s.keep(gotypes.ParameterType(sig, i, false), tuple.At(i).Type(), c.Args[0].Pos())
			}
			return
		}
	}
	for i, arg := range c.Args {
		s.record(gotypes.ParameterType(sig, i, c.Ellipsis.IsValid()), arg)
	}
}

// calleePackage is the package that declares the function or method a call names,
// the interface's package for a call through an interface value, and nil for a call
// of a function value.
func (s *conversionScan) calleePackage(fun ast.Expr) *types.Package {
	name := calleeName(fun)
	if name == nil {
		return nil
	}
	if fn, isFunc := s.info.Uses[name].(*types.Func); isFunc {
		return fn.Pkg()
	}
	return nil
}

// errorsAs keeps a call of errors.As or errors.AsType as the assertion of an error
// to the target type it is, which the standard library makes by reflection.
func (s *conversionScan) errorsAs(c *ast.CallExpr) {
	target := ErrorsAsTarget(s.info, c)
	if target == nil || interfaceOf(target) == nil {
		return
	}
	errorType, _ := types.Universe.Lookup("error").Type().Underlying().(*types.Interface)
	s.assertions = append(s.assertions, assertion{operand: errorType, to: target, site: c.Pos(), holder: s.holder})
}

// ErrorsAsTarget is the type a call of errors.As or errors.AsType asserts its error
// to: what the second argument of errors.As points to, and the type argument of
// errors.AsType. It is nil for any other call.
func ErrorsAsTarget(info *types.Info, c *ast.CallExpr) types.Type {
	call, ok := errorsCallOf(info, c)
	if !ok {
		return nil
	}
	if call.name == "AsType" {
		return call.typeArg
	}
	if len(call.args) == 2 {
		if pointer, isPointer := pointerOf(call.args[1]); isPointer {
			return pointer.Elem()
		}
	}
	return nil
}

// ErrorsAsOpaque reports whether one call is errors.As with a second argument whose
// static type is no pointer, such as any(&t): its target type is known only at run
// time, so the call may assert any interface.
func ErrorsAsOpaque(info *types.Info, c *ast.CallExpr) bool {
	call, ok := errorsCallOf(info, c)
	if !ok || call.name != "As" || len(call.args) != 2 {
		return false
	}
	_, isPointer := pointerOf(call.args[1])
	return !isPointer
}

// ErrorsOperand is the static type of the error a call of errors.As or
// errors.AsType inspects, and nil for any other call.
func ErrorsOperand(info *types.Info, c *ast.CallExpr) types.Type {
	call, ok := errorsCallOf(info, c)
	if !ok || len(call.args) == 0 {
		return nil
	}
	return call.args[0]
}

// errorsCall is one call of errors.As or errors.AsType as its parameters receive it.
type errorsCall struct {
	typeArg types.Type   // the type argument of errors.AsType
	name    string       // As or AsType
	args    []types.Type // the static types of the logical arguments
}

// errorsCallOf reads one call of errors.As or errors.AsType, a sole multi-valued
// argument expanded to the values it supplies, which the language lets one call
// pass as every argument (https://go.dev/ref/spec#Calls).
func errorsCallOf(info *types.Info, c *ast.CallExpr) (errorsCall, bool) {
	name := calleeName(c.Fun)
	fn, isFunc := info.Uses[name].(*types.Func)
	if name == nil || !isFunc || fn.Pkg() == nil || fn.Pkg().Path() != "errors" || (fn.Name() != "As" && fn.Name() != "AsType") {
		return errorsCall{}, false
	}
	call := errorsCall{name: fn.Name()}
	if inst, instantiated := info.Instances[name]; instantiated && inst.TypeArgs.Len() == 1 {
		call.typeArg = inst.TypeArgs.At(0)
	}
	if len(c.Args) == 1 {
		if tuple, isTuple := info.TypeOf(c.Args[0]).(*types.Tuple); isTuple {
			call.args = gotypes.TupleTypes(tuple)
			return call, true
		}
	}
	for _, arg := range c.Args {
		call.args = append(call.args, info.TypeOf(arg))
	}
	return call, true
}

// pointerOf is the pointer type t is, through an alias and a defined pointer type.
func pointerOf(t types.Type) (*types.Pointer, bool) {
	if t == nil {
		return nil, false
	}
	pointer, isPointer := types.Unalias(t).Underlying().(*types.Pointer)
	return pointer, isPointer
}

// calleeName is the identifier a call names its function by, through a package
// qualifier and an instantiation, and nil for any other callee.
func calleeName(fun ast.Expr) *ast.Ident {
	switch f := ast.Unparen(fun).(type) {
	case *ast.IndexExpr:
		return calleeName(f.X)
	case *ast.IndexListExpr:
		return calleeName(f.X)
	case *ast.SelectorExpr:
		return f.Sel
	case *ast.Ident:
		return f
	default:
		return nil
	}
}

// composite records the elements of one composite literal stored into an
// interface-typed element, key or field. The literal's own type is read from the
// type information rather than from the syntax, so an element whose type the
// outer literal elides is recorded too.
func (s *conversionScan) composite(lit *ast.CompositeLit) {
	switch u := gotypes.Underlying(s.typeOf(lit)).(type) {
	case *types.Slice:
		s.elements(u.Elem(), nil, lit.Elts)
	case *types.Array:
		s.elements(u.Elem(), nil, lit.Elts)
	case *types.Map:
		s.elements(u.Elem(), u.Key(), lit.Elts)
	case *types.Struct:
		s.fields(u, lit.Elts)
	}
}

// elements records the elements of a slice, an array or a map literal. A keyed
// element of a slice or an array carries an index rather than a key, so key is
// nil there and the key records nothing.
func (s *conversionScan) elements(elem, key types.Type, elts []ast.Expr) {
	for _, e := range elts {
		kv, keyed := e.(*ast.KeyValueExpr)
		if !keyed {
			s.record(elem, e)
			continue
		}
		if key != nil {
			s.record(key, kv.Key)
		}
		s.record(elem, kv.Value)
	}
}

// fields records the elements of one struct literal, keyed or positional.
func (s *conversionScan) fields(st *types.Struct, elts []ast.Expr) {
	for i, e := range elts {
		kv, keyed := e.(*ast.KeyValueExpr)
		if !keyed {
			if i < st.NumFields() {
				s.record(st.Field(i).Type(), e)
			}
			continue
		}
		name, ok := kv.Key.(*ast.Ident)
		if !ok {
			continue
		}
		if field, ok := s.info.Uses[name].(*types.Var); ok {
			s.record(field.Type(), kv.Value)
		}
	}
}

// send records a value sent into a channel of interface element type, a channel
// a type parameter's constraint fixes included.
func (s *conversionScan) send(st *ast.SendStmt) {
	if ch, ok := coreType(s.typeOf(st.Chan)).(*types.Chan); ok {
		s.record(ch.Elem(), st.Value)
	}
}

// rangeStmt records a range clause that assigns into an existing variable of
// interface type. A clause that declares its variables gives each the type the
// range yields, so it converts nothing.
func (s *conversionScan) rangeStmt(r *ast.RangeStmt) {
	if r.Tok != token.ASSIGN {
		return
	}
	key, value := s.rangeTypes(r.X)
	if r.Key != nil {
		s.keep(s.typeOf(r.Key), key, r.X.Pos())
	}
	if r.Value != nil {
		s.keep(s.typeOf(r.Value), value, r.X.Pos())
	}
}

// rangeTypes returns the two types a range clause over x yields. A clause over
// an integer or a channel yields one value, so the second is nil.
func (s *conversionScan) rangeTypes(x ast.Expr) (key, value types.Type) {
	switch u := gotypes.Underlying(s.typeOf(x)).(type) {
	case *types.Basic:
		if u.Info()&types.IsString != 0 {
			return types.Typ[types.Int], types.Typ[types.Rune]
		}
		return s.typeOf(x), nil
	case *types.Slice:
		return types.Typ[types.Int], u.Elem()
	case *types.Array:
		return types.Typ[types.Int], u.Elem()
	case *types.Pointer:
		if a, ok := gotypes.Underlying(u.Elem()).(*types.Array); ok {
			return types.Typ[types.Int], a.Elem()
		}
	case *types.Map:
		return u.Key(), u.Elem()
	case *types.Chan:
		return u.Elem(), nil
	case *types.Signature:
		return yieldTypes(u)
	}
	return nil, nil
}

// yieldTypes returns the two types the yield function of a range-over-function
// clause takes.
func yieldTypes(sig *types.Signature) (key, value types.Type) {
	if sig.Params().Len() != 1 {
		return nil, nil
	}
	yield, ok := gotypes.Underlying(sig.Params().At(0).Type()).(*types.Signature)
	if !ok {
		return nil, nil
	}
	declared := gotypes.TupleTypes(yield.Params())
	for len(declared) < 2 {
		declared = append(declared, nil)
	}
	return declared[0], declared[1]
}

// into records every value of one assignment or declaration against the type of
// the destination it reaches, including the one multi-valued operand that
// supplies every destination.
func (s *conversionScan) into(declared []types.Type, values []ast.Expr) {
	if len(values) == 1 && len(declared) > 1 {
		if tuple, ok := s.typeOf(values[0]).(*types.Tuple); ok && tuple.Len() == len(declared) {
			for i := range declared {
				s.keep(declared[i], tuple.At(i).Type(), values[0].Pos())
			}
		}
		return
	}
	if len(declared) != len(values) {
		return
	}
	for i, v := range values {
		s.record(declared[i], v)
	}
}

// record keeps the site where the value of one expression reaches dst. An
// expression that denotes a type rather than a value reaches nothing: the
// argument of make and of new is spelled like an argument and is a type.
func (s *conversionScan) record(dst types.Type, value ast.Expr) {
	tv, ok := s.info.Types[value]
	if ok && tv.IsType() {
		return
	}
	s.keep(dst, s.typeOf(value), value.Pos())
}

// keep holds one site, once dst names an interface and from names a type whose
// method set is its own.
func (s *conversionScan) keep(dst, from types.Type, pos token.Pos) {
	iface := interfaceOf(dst)
	if iface == nil {
		return
	}
	if holdsTypeParam(from) && (s.options != nil || s.collect) {
		s.boxes = append(s.boxes, boxed{dst: dst, iface: iface, pos: pos, holder: s.holder, callee: s.callee})
		return
	}
	if !concrete(from) {
		return
	}
	s.sites = append(s.sites, Conversion{From: from, Interface: dst, To: iface, Name: spell(dst), Site: pos, Callee: s.callee})
	s.holders = append(s.holders, s.holder)
}

// interfaceOf returns the interface dst is, and nil when it is not one. The
// underlying type of a type parameter is its constraint, which is an interface
// the parameter does not stand for, so a type parameter names none.
func interfaceOf(dst types.Type) *types.Interface {
	if dst == nil {
		return nil
	}
	if _, ok := dst.(*types.TypeParam); ok {
		return nil
	}
	iface, _ := dst.Underlying().(*types.Interface)
	return iface
}

// concrete reports whether from is a type whose own method set can satisfy an
// interface: an interface or a defined or literal type, and not a type parameter,
// the untyped nil or an invalid type the type checker left behind.
func concrete(from types.Type) bool {
	if from == nil {
		return false
	}
	switch t := from.(type) {
	case *types.TypeParam, *types.Tuple:
		return false
	case *types.Basic:
		if t.Kind() == types.Invalid || t.Info()&types.IsUntyped != 0 {
			return false
		}
	}
	return true
}

// spell names one interface type the way a message carries it.
func spell(dst types.Type) string {
	return types.TypeString(dst, func(p *types.Package) string { return p.Name() })
}

// instantiation records what one identifier or selector instantiates
// ([conversionScan.instance], [conversionScan.selectedInstance]).
func (s *conversionScan) instantiation(n ast.Node) {
	switch n := n.(type) {
	case *ast.Ident:
		s.instance(n)
	case *ast.SelectorExpr:
		s.selectedInstance(n)
	}
}

// selectedInstance records, as an instantiation, the instance of a generic type an
// outside package declares whose method one selector names ([selectedGeneric]), held
// where the selector is written, so a method of an instance the program reaches only
// by inference converts what its body converts.
func (s *conversionScan) selectedInstance(sel *ast.SelectorExpr) {
	if s.options == nil {
		return
	}
	generic, selected := selectedGeneric(s.info, sel)
	if !selected || s.options.Program[generic.Pkg()] {
		return
	}
	s.outside = append(s.outside, outsideInstance{obj: generic, pos: sel.Sel.Pos(), holder: s.holder})
}

// instance records the type arguments one instantiation passes to type
// parameters whose constraints declare methods: each argument reaches the methods
// its constraint requires, through which the generic body calls them.
func (s *conversionScan) instance(id *ast.Ident) {
	inst, ok := s.info.Instances[id]
	if !ok {
		return
	}
	if obj := s.info.Uses[id]; s.options != nil && obj != nil && obj.Pkg() != nil && !s.options.Program[obj.Pkg()] && typeParamsOf(obj).Len() > 0 {
		s.outside = append(s.outside, outsideInstance{obj: obj, pos: id.Pos(), holder: s.holder})
	}
	var params *types.TypeParamList
	switch obj := s.info.Uses[id].(type) {
	case *types.Func:
		params = obj.Signature().TypeParams()
	case *types.TypeName:
		if named, isNamed := obj.Type().(*types.Named); isNamed {
			params = named.TypeParams()
		}
	}
	for i := range min(params.Len(), inst.TypeArgs.Len()) {
		constraint := params.At(i).Constraint()
		from := inst.TypeArgs.At(i)
		if !concrete(from) {
			continue
		}
		if required := requiredMethods(constraint, params, inst.TypeArgs); required != nil {
			s.sites = append(s.sites, Conversion{From: from, Interface: constraint, To: required, Name: spell(constraint), Site: id.Pos()})
			s.holders = append(s.holders, s.holder)
		}
	}
}

// requiredMethods is the interface of the methods one constraint requires of the
// type arguments of one instantiation, with each method's signature written at
// those arguments, and nil where it requires none. The type terms are left out,
// because an argument the program compiles with is in the type set.
func requiredMethods(constraint types.Type, params *types.TypeParamList, args *types.TypeList) *types.Interface {
	iface := interfaceOf(constraint)
	if iface == nil || iface.NumMethods() == 0 {
		return nil
	}
	return substitutedInterface(iface, params, args)
}

// instantiatedAt is one generic type's instance with every type parameter of
// params among its type arguments replaced by the argument at its index, and the
// type itself where it has no type argument or the instantiation fails.
func instantiatedAt(named *types.Named, params *types.TypeParamList, args *types.TypeList) types.Type {
	if named.TypeArgs().Len() == 0 {
		return named
	}
	mapped := make([]types.Type, named.TypeArgs().Len())
	for j := range mapped {
		mapped[j] = substituted(named.TypeArgs().At(j), params, args)
	}
	instantiated, err := types.Instantiate(nil, named.Origin(), mapped, false)
	if err != nil {
		return named
	}
	return instantiated
}

// substituted is t with every type parameter of params replaced by the argument
// at its index, through every type constructor and through the type arguments of
// a generic type. A signature loses its receiver.
func substituted(t types.Type, params *types.TypeParamList, args *types.TypeList) types.Type {
	switch u := types.Unalias(t).(type) {
	case *types.TypeParam:
		for k := range min(params.Len(), args.Len()) {
			if params.At(k) == u {
				return args.At(k)
			}
		}
	case *types.Pointer:
		return types.NewPointer(substituted(u.Elem(), params, args))
	case *types.Slice:
		return types.NewSlice(substituted(u.Elem(), params, args))
	case *types.Array:
		return types.NewArray(substituted(u.Elem(), params, args), u.Len())
	case *types.Map:
		return types.NewMap(substituted(u.Key(), params, args), substituted(u.Elem(), params, args))
	case *types.Chan:
		return types.NewChan(u.Dir(), substituted(u.Elem(), params, args))
	case *types.Signature:
		return types.NewSignatureType(nil, nil, nil,
			substitutedTuple(u.Params(), params, args), substitutedTuple(u.Results(), params, args), u.Variadic())
	case *types.Struct:
		return substitutedStruct(u, params, args)
	case *types.Interface:
		return substitutedInterface(u, params, args)
	case *types.Named:
		return instantiatedAt(u, params, args)
	}
	return t
}

// substitutedStruct is one struct type with [substituted] applied to every field's
// type.
func substitutedStruct(u *types.Struct, params *types.TypeParamList, args *types.TypeList) *types.Struct {
	fields := make([]*types.Var, u.NumFields())
	tags := make([]string, u.NumFields())
	for i := range u.NumFields() {
		f := u.Field(i)
		fields[i] = types.NewField(f.Pos(), f.Pkg(), f.Name(), substituted(f.Type(), params, args), f.Embedded())
		tags[i] = u.Tag(i)
	}
	return types.NewStruct(fields, tags)
}

// substitutedInterface is the interface of one interface type's methods with
// [substituted] applied to every signature. Its type terms are left out.
func substitutedInterface(u *types.Interface, params *types.TypeParamList, args *types.TypeList) *types.Interface {
	methods := make([]*types.Func, 0, u.NumMethods())
	for m := range u.Methods() {
		sig, _ := substituted(m.Signature(), params, args).(*types.Signature)
		methods = append(methods, types.NewFunc(m.Pos(), m.Pkg(), m.Name(), sig))
	}
	return types.NewInterfaceType(methods, nil).Complete()
}

// substitutedTuple is one parameter or result list with [substituted] applied to
// every variable's type.
func substitutedTuple(tuple *types.Tuple, params *types.TypeParamList, args *types.TypeList) *types.Tuple {
	vars := make([]*types.Var, 0, tuple.Len())
	for v := range tuple.Variables() {
		vars = append(vars, types.NewParam(v.Pos(), v.Pkg(), v.Name(), substituted(v.Type(), params, args)))
	}
	return types.NewTuple(vars...)
}

// assert keeps one type assertion of an interface-typed operand to an interface.
func (s *conversionScan) assert(operand, asserted ast.Expr) {
	from := interfaceOf(s.typeOf(operand))
	to := s.typeOf(asserted)
	if from == nil || interfaceOf(to) == nil {
		return
	}
	s.assertions = append(s.assertions, assertion{operand: from, to: to, site: asserted.Pos(), holder: s.holder})
}

// typeSwitch keeps every interface case of one type switch.
func (s *conversionScan) typeSwitch(ts *ast.TypeSwitchStmt) {
	var operand ast.Expr
	switch a := ts.Assign.(type) {
	case *ast.ExprStmt:
		operand = a.X
	case *ast.AssignStmt:
		if len(a.Rhs) == 1 {
			operand = a.Rhs[0]
		}
	}
	guard, ok := ast.Unparen(operand).(*ast.TypeAssertExpr)
	if !ok {
		return
	}
	for _, stmt := range ts.Body.List {
		if clause, isClause := stmt.(*ast.CaseClause); isClause {
			for _, expr := range clause.List {
				s.assert(guard.X, expr)
			}
		}
	}
}

// typeOf returns the type one expression has, and nil when the type checker
// recorded none.
func (s *conversionScan) typeOf(e ast.Expr) types.Type {
	if e == nil {
		return nil
	}
	return s.info.TypeOf(e)
}
