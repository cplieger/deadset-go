package exempt

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-go/v2/internal/resolve"
	"github.com/cplieger/deadset-spec/v8/vocab"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"
)

// The packages whose functions format a value with the formatting machinery, and
// the methods that machinery reaches through an interface: the two a verb asking for
// a string calls, the one it calls under every verb, and the one the default verb
// with the sharp flag calls (handleMethods in go1.27.3 src/fmt/print.go).
const (
	stringMethod   = "String"
	errorMethod    = "Error"
	formatMethod   = "Format"
	goStringMethod = "GoString"
)

// stringVerbs are the verbs a string operand is valid under, and so the verbs
// under which a formatted value is asked for its string or its error. The
// wrapping verb asks an operand that is an error for its error as well, and only
// the error-construction function answers it.
const (
	stringVerbs = "vsqxX"
	wrapVerb    = "w"
)

// formatFlags are the characters that may stand between a verb's per cent sign
// and its width.
const formatFlags = "+-# 0"

// verbless is the format position of a form that carries no format string, whose
// every operand is formatted as if under the default verb.
const verbless = -1

// printSignature is where one formatting function carries its format string and
// its operands, and whether it wraps an error.
type printSignature struct {
	format   int
	operands int
	wraps    bool
}

// shifted is the signature read at the arguments of a call whose first by
// arguments supply no parameter ([facts.Callee.Shift]).
func (s printSignature) shifted(by int) printSignature {
	if s.format != verbless {
		s.format += by
	}
	s.operands += by
	return s
}

// declaredPrintFunction returns where fn carries its format string and its
// operands, and reports whether fn is one of the functions the standard library
// declares to format its operands. A method's receiver is no argument of the call,
// so a package's functions and the methods of its logger share one entry.
func declaredPrintFunction(fn *types.Func) (printSignature, bool) {
	pkg := fn.Pkg()
	if pkg == nil {
		return printSignature{}, false
	}
	sig, formats := destinations[pkg.Path()].prints[fn.Name()]
	return sig, formats
}

// formatScan is what one format string says about the operands of its call: the
// operands a verb asks for a string, the operands a verb prints, how far into the
// operand list the verbs reached, and whether the format selected an operand by an
// explicit index.
type formatScan struct {
	bound     []operand
	printed   []operand
	reached   int
	reordered bool
}

// operand is one argument a formatting call asks for a string, or prints, with the
// clause the exemption records about the verb that asked. A printed operand carries
// the verb that prints it, anyVerb where the call may print it under any, and
// whether that verb can be the default verb carrying the sharp flag, the one verb
// that calls GoString.
type operand struct {
	under  string
	at     int
	verb   rune
	sharpV bool
}

// anyVerb is the verb of an operand a call may print under any verb.
const anyVerb rune = 0

// FormatVerbContractDetector records the format-verb-contract class: a type whose
// values reach a facility that formats its operands keeps its String and Error
// methods, because the facility calls them through an interface. The facilities are
// the tables of this file and the program's functions forwarding their variadic
// operands to one. A computed format string binds every operand; only a method taking
// no argument and returning one string is retained; and an operand reaches through a
// pointer, a slice, an array and a map, stopping at each defined type. The builtin
// panic is a facility too: it keeps the Error and String methods of the type its
// argument has, with no walk beneath it but the embedded fields of a promoted one,
// and where that argument is an interface, a type parameter or a pointer to one,
// every Error and String method of the program. A panic a loaded consumer writes
// counts as the target's do, a panic with such an argument in the source of a module
// the program imports counts at the import, and a value the program hands to a
// function outside it keeps its Error and String methods, because that function
// may panic with it.
func FormatVerbContractDetector(in *Program) ([]Exemption, error) {
	sites := newDeclarationSites(in.Result.Fset)
	f := &formatFlow{kept: newRetention(in, vocab.FormatVerbContract), sites: sites, wrappers: forwardingWrappers(in, sites)}
	if err := f.walkCalls(); err != nil {
		return nil, err
	}
	if err := f.walkConsumerPanics(); err != nil {
		return nil, err
	}
	if err := f.walkOutsidePanics(); err != nil {
		return nil, err
	}
	if err := f.keepHandedOutside(); err != nil {
		return nil, err
	}
	f.keepUnfollowedPanics()
	return f.kept.exemptions(), nil
}

// formatFlow accumulates the class over one loaded configuration.
type formatFlow struct {
	kept     *retention
	sites    *declarationSites
	wrappers printWrappers

	// unfollowed is every panic site whose argument has an interface or
	// type-parameter type (whose underlying type is its constraint), or is a
	// pointer to a type parameter, which
	// [formatFlow.keepUnfollowedPanics] answers.
	unfollowed []unfollowedPanic
}

// unfollowedPanic is one panic site whose argument's dynamic type is not followed,
// and the interface that argument's static type is, or its type parameter's
// constraint.
type unfollowedPanic struct {
	iface *types.Interface
	site  evidence
}

// panicDetail is the detail of a method the runtime's panic printer calls.
const panicDetail = "formatted by the runtime's panic printer"

// panicked records what one call of the builtin panic hands the runtime's panic
// printer, which calls Error on a value implementing error and otherwise String
// on a fmt.Stringer (preprintpanics in go1.27.4 src/runtime/panic.go). A value of
// a type T or *T keeps T's two methods, with no walk beneath T, and a value of a
// struct type with no name the two it has by promotion. The load admits a file
// with type errors, so a call of panic may have no argument or several.
func (f *formatFlow) panicked(info *types.Info, call *ast.CallExpr) error {
	b, isBuiltin := info.Uses[calledIdent(call.Fun)].(*types.Builtin)
	if !isBuiltin || b.Name() != "panic" || len(call.Args) != 1 {
		return nil
	}
	t := info.TypeOf(call.Args[0])
	if t == nil {
		return nil
	}
	site, err := f.kept.site(call.Args[0].Pos())
	if err != nil {
		return err
	}
	if iface := unfollowedInterface(t); iface != nil {
		f.unfollowed = append(f.unfollowed, unfollowedPanic{iface: iface, site: site})
		return nil
	}
	if named := panickedType(t); named != nil {
		f.keepPrinting(named, &site, panicDetail)
		return nil
	}
	keepPromotedPrinting(f.kept, t, &site, panicDetail, stringMethod, errorMethod)
	return nil
}

// unfollowedInterface is the interface whose every implementation a panic argument
// of type t may hold: t's own where t is an interface or a type parameter (whose
// underlying type is its constraint), and the constraint of the type parameter a
// pointer type points to, whose pointee may be any type argument. It is nil for any
// other type.
func unfollowedInterface(t types.Type) *types.Interface {
	t = types.Unalias(t)
	if pointer, isPointer := t.(*types.Pointer); isPointer {
		if param, isParam := types.Unalias(pointer.Elem()).(*types.TypeParam); isParam {
			t = param
		}
	}
	iface, _ := t.Underlying().(*types.Interface)
	return iface
}

// panickedType is the defined type T of a panic value of type T or *T, or nil.
func panickedType(t types.Type) *types.Named {
	t = types.Unalias(t)
	if pointer, isPointer := t.(*types.Pointer); isPointer {
		t = types.Unalias(pointer.Elem())
	}
	named, _ := t.(*types.Named)
	return named
}

// keepUnfollowedPanics keeps, where a panic argument's dynamic type is not
// followed, every Error and String method of the program the printer may call
// ([formatFlow.keepEveryPrinting]), at the first such site in production code, else
// the first. It matches no type against the argument's interface, so no value
// that reaches the argument where the analysis does not look can lose its method.
func (f *formatFlow) keepUnfollowedPanics() {
	if len(f.unfollowed) == 0 {
		return
	}
	sites := productionFirst(f.unfollowed)
	var printable *printableTypes
	for _, name := range []string{errorMethod, stringMethod} {
		j := slices.IndexFunc(sites, func(u unfollowedPanic) bool { return u.asks(name) })
		if j < 0 {
			continue
		}
		if printable == nil {
			printable = f.printableTypes()
		}
		f.keepEveryPrinting(printable, &sites[j].site, name)
	}
}

// productionFirst is a copy of the sites with those in production code first, each
// group in its order.
func productionFirst(sites []unfollowedPanic) []unfollowedPanic {
	sorted := slices.Clone(sites)
	slices.SortStableFunc(sorted, func(a, b unfollowedPanic) int {
		switch {
		case a.site.testCode() == b.site.testCode():
			return 0
		case b.site.testCode():
			return -1
		default:
			return 1
		}
	})
	return sorted
}

// printableTypes is every method the target and its loaded consumers declare, and
// every type they write or instantiate, once, each with the method set of a
// pointer to it, which holds its value's methods too.
type printableTypes struct {
	methods []*types.Func
	types   []printableType
}

// printableType is one type and the method set of a pointer to it.
type printableType struct {
	t   types.Type
	set *types.MethodSet
}

// printableTypes collects what [formatFlow.keepEveryPrinting] reads: every method
// declared on a type that is not an interface, and every type a type expression
// writes, an alias's right-hand side and a struct type with no name among them,
// every type declared or instantiated, and every type converted to an interface.
func (f *formatFlow) printableTypes() *printableTypes {
	in := f.kept.in
	held := &printableTypes{}
	var seen typeutil.Map
	add := func(t types.Type) {
		t = types.Unalias(t)
		if pointer, isPointer := t.(*types.Pointer); isPointer {
			t = types.Unalias(pointer.Elem())
		}
		if _, isParam := t.(*types.TypeParam); isParam || types.IsInterface(t) || seen.At(t) != nil {
			return
		}
		seen.Set(t, true)
		held.types = append(held.types, printableType{t: t, set: types.NewMethodSet(types.NewPointer(t))})
	}
	for i := range in.programConversions {
		add(in.programConversions[i].From)
	}
	pkgs := slices.Clone(in.Facts.Packages())
	for _, consumer := range in.Result.Referencing() {
		pkgs = append(pkgs, consumer.Packages...)
	}
	for _, p := range pkgs {
		if p.TypesInfo != nil {
			held.addPackage(p.TypesInfo, add)
		}
	}
	return held
}

// addPackage collects the methods and types of one package.
func (p *printableTypes) addPackage(info *types.Info, add func(types.Type)) {
	for _, obj := range info.Defs {
		switch obj := obj.(type) {
		case *types.Func:
			if recv := obj.Signature().Recv(); recv != nil && !types.IsInterface(recv.Type()) {
				p.methods = append(p.methods, obj)
			}
		case *types.TypeName:
			add(obj.Type())
		}
	}
	for _, tv := range info.Types {
		if tv.IsType() {
			add(tv.Type)
		}
	}
	for _, inst := range info.Instances {
		add(inst.Type)
		for arg := range inst.TypeArgs.Types() {
			add(arg)
		}
	}
}

// keepEveryPrinting records, at one site, every method of the given name the
// program declares in the form the printer may call ([keepsAs]), and every one a
// type it writes has by promotion, with the embedded fields on the promotion path.
func (f *formatFlow) keepEveryPrinting(printable *printableTypes, site *evidence, name string) {
	const detail = panicDetail + " from an argument whose type is not followed"
	for _, m := range printable.methods {
		if m.Name() == name && keepsAs(m) {
			f.kept.record(m, site, detail)
		}
	}
	for i := range printable.types {
		one := &printable.types[i]
		if sel := one.set.Lookup(nil, name); sel != nil && len(sel.Index()) > 1 {
			if m, isFunc := sel.Obj().(*types.Func); isFunc && keepsAs(m) {
				f.kept.promoted(one.t, sel, site, detail)
			}
		}
	}
}

// asks reports whether the printer may call the named method on the argument: a
// value of an interface declaring Error() string is always printed by its Error.
func (p *unfollowedPanic) asks(name string) bool {
	if name != stringMethod {
		return true
	}
	for m := range p.iface.Methods() {
		if m.Name() == errorMethod && printsAs(m) {
			return false
		}
	}
	return true
}

// walkConsumerPanics records the panic calls of every loaded consumer's files,
// each file once, which print a target value as the target's own do.
func (f *formatFlow) walkConsumerPanics() error {
	in := f.kept.in
	for _, consumer := range in.Result.Referencing() {
		for p, file := range inventory.Sources(consumer.Packages, in.Result.Fset) {
			if err := f.walkPanics(p.TypesInfo, file); err != nil {
				return err
			}
		}
	}
	return nil
}

// walkPanics records the panic calls of one source file.
func (f *formatFlow) walkPanics(info *types.Info, file *ast.File) error {
	var failed error
	ast.Inspect(file, func(n ast.Node) bool {
		if call, isCall := n.(*ast.CallExpr); isCall && failed == nil {
			failed = f.panicked(info, call)
		}
		return failed == nil
	})
	return failed
}

// outsidePanic is what the panics of one package outside the program may ask the
// printer for: a value whose type is not followed, printed by its Error, and one
// printed by its Error or else its String.
type outsidePanic struct {
	asError, asAny bool
}

// walkOutsidePanics reads the source of every package of a module outside the
// program that the program imports, the standard library's aside, and where one
// panics with an argument whose type is not followed, records an unfollowed panic
// site at each import of the program that reaches that package. A value enters
// the standard library only through a call, which [formatFlow.keepHandedOutside]
// answers, so its source is not read.
func (f *formatFlow) walkOutsidePanics() error {
	in := f.kept.in
	panicking := outsidePanicking(in)
	if len(panicking) == 0 {
		return nil
	}
	r := importReach{panicking: panicking, memo: make(map[*packages.Package]outsidePanic)}
	for _, p := range in.Facts.Program() {
		for _, file := range in.Facts.Files(p) {
			if err := f.recordImports(p, file, &r); err != nil {
				return err
			}
		}
	}
	return nil
}

// recordImports records an unfollowed panic site at each import of one file
// that reaches a panicking package outside the program.
func (f *formatFlow) recordImports(p *packages.Package, file *ast.File, r *importReach) error {
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		imported := p.Imports[path]
		if imported == nil {
			continue
		}
		found := r.of(imported)
		if !found.asError && !found.asAny {
			continue
		}
		site, err := f.kept.site(spec.Path.Pos())
		if err != nil {
			return err
		}
		if found.asError {
			f.unfollowed = append(f.unfollowed, unfollowedPanic{iface: errorInterface, site: site})
		}
		if found.asAny {
			f.unfollowed = append(f.unfollowed, unfollowedPanic{iface: types.NewInterfaceType(nil, nil).Complete(), site: site})
		}
	}
	return nil
}

// importReach answers which panics outside the program a package's import
// closure holds, each package once.
type importReach struct {
	panicking map[*types.Package]outsidePanic
	memo      map[*packages.Package]outsidePanic
}

// of is what the panics of p and of every package it imports may ask for.
func (r *importReach) of(p *packages.Package) outsidePanic {
	if found, held := r.memo[p]; held {
		return found
	}
	r.memo[p] = outsidePanic{}
	found := r.panicking[p.Types]
	for _, imported := range p.Imports {
		next := r.of(imported)
		found.asError = found.asError || next.asError
		found.asAny = found.asAny || next.asAny
	}
	r.memo[p] = found
	return found
}

// outsidePanicking is every package of a module outside the program, the standard
// library's aside, whose source panics with an argument whose type is not followed.
func outsidePanicking(in *Program) map[*types.Package]outsidePanic {
	panicking := make(map[*types.Package]outsidePanic)
	for _, pkg := range in.outside {
		if standardLibrary(pkg.Path()) {
			continue
		}
		if source, read := in.sources.Read(pkg); read {
			if found := outsidePanicsOf(source); found.asError || found.asAny {
				panicking[pkg] = found
			}
		}
	}
	return panicking
}

// outsidePanicsOf is what the panic calls of one package's source may ask for.
func outsidePanicsOf(source *load.Source) outsidePanic {
	var found outsidePanic
	for _, file := range source.Files {
		ast.Inspect(file, func(n ast.Node) bool {
			if iface := unfollowedPanicOf(source.Info, n); iface != nil {
				p := unfollowedPanic{iface: iface}
				found.asError = found.asError || !p.asks(stringMethod)
				found.asAny = found.asAny || p.asks(stringMethod)
			}
			return true
		})
	}
	return found
}

// unfollowedPanicOf is the [unfollowedInterface] of the argument where n is a call
// of the builtin panic, and nil otherwise.
func unfollowedPanicOf(info *types.Info, n ast.Node) *types.Interface {
	call, isCall := n.(*ast.CallExpr)
	if !isCall || len(call.Args) != 1 {
		return nil
	}
	if b, isBuiltin := info.Uses[calledIdent(call.Fun)].(*types.Builtin); !isBuiltin || b.Name() != "panic" {
		return nil
	}
	if t := info.TypeOf(call.Args[0]); t != nil {
		return unfollowedInterface(t)
	}
	return nil
}

// standardLibrary reports whether path names a package of the standard library,
// whose first path element holds no dot, as the go command reads it.
func standardLibrary(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

// calleePanics answers, for functions outside the program, whether a value
// handed to one may reach a panic: its own body, read from its package's source,
// passes the builtin panic an argument whose type is not followed, or that source
// cannot answer, because it cannot be read, is partial or fails its type check.
// Each function is answered once.
type calleePanics struct {
	in     *Program
	bodies map[*types.Func]bool
}

// panics reports whether a value handed to fn may reach a panic. A function the
// complete source declares with no body holds none, an interface method among
// them, and so does a call that names no function.
func (s *calleePanics) panics(fn *types.Func) bool {
	if fn == nil || fn.Pkg() == nil {
		return false
	}
	fn = fn.Origin()
	if held, known := s.bodies[fn]; known {
		return held
	}
	source, read := s.in.sources.Read(fn.Pkg())
	held := !read || !source.Complete || bodyPanics(source, fn)
	s.bodies[fn] = held
	return held
}

// bodyPanics reports whether the body source declares for fn passes the builtin
// panic an argument whose type is not followed.
func bodyPanics(source *load.Source, fn *types.Func) bool {
	found := false
	for _, file := range source.Files {
		for _, decl := range file.Decls {
			d, isFunc := decl.(*ast.FuncDecl)
			if !isFunc || d.Body == nil || d.Name.Name != fn.Name() || declaredReceiver(d) != receiverNameOf(fn) {
				continue
			}
			ast.Inspect(d.Body, func(n ast.Node) bool {
				found = found || unfollowedPanicOf(source.Info, n) != nil
				return !found
			})
		}
	}
	return found
}

// declaredReceiver is the name of the type one declared method's receiver names, and
// the empty string for a function.
func declaredReceiver(d *ast.FuncDecl) string {
	if d.Recv == nil || len(d.Recv.List) == 0 {
		return ""
	}
	t := d.Recv.List[0].Type
	if star, isStar := t.(*ast.StarExpr); isStar {
		t = star.X
	}
	switch x := t.(type) {
	case *ast.IndexExpr:
		t = x.X
	case *ast.IndexListExpr:
		t = x.X
	}
	if id, isIdent := t.(*ast.Ident); isIdent {
		return id.Name
	}
	return ""
}

// receiverNameOf is the name of the defined type fn is a method of, and the empty
// string for a function.
func receiverNameOf(fn *types.Func) string {
	recv := fn.Signature().Recv()
	if recv == nil {
		return ""
	}
	if named := panickedType(recv.Type()); named != nil {
		return named.Obj().Name()
	}
	return ""
}

// keepHandedOutside keeps the Error and String methods of every type a value of
// which the program converts to an interface at an argument of a function outside
// it, a promoted one with the embedded fields on its path, because that function
// may panic with the value and the runtime then prints it. A function counts where
// its own body panics with an argument whose type is not followed, as a Must
// function does with the error it is handed, or where its source cannot answer
// ([calleePanics]). Each type is kept once, at its first site in production code,
// else its first.
func (f *formatFlow) keepHandedOutside() error {
	const detail = panicDetail + " from code outside the analyzed program it is handed to"
	in := f.kept.in
	program := make(map[string]bool)
	for _, p := range in.Facts.Program() {
		program[p.PkgPath] = true
	}
	callees := calleePanics{in: in, bodies: make(map[*types.Func]bool)}
	handedOut := func(c *facts.Conversion) bool {
		return c.Callee != nil && !program[c.Callee.Path()] && callees.panics(c.Func)
	}
	var kept typeutil.Map // a type's value is true once kept at a site in production code
	for i := range in.programConversions {
		c := &in.programConversions[i]
		if !handedOut(c) {
			continue
		}
		held, seen := kept.At(c.From).(bool)
		if seen && held {
			continue
		}
		site, err := f.kept.site(c.Site)
		if err != nil {
			return err
		}
		if seen && site.testCode() {
			continue
		}
		kept.Set(c.From, !site.testCode())
		f.keepHanded(c, &site, detail)
	}
	return nil
}

// keepHanded records the Error and String methods of the type of one value
// handed outside the program, its own or promoted, with the embedded fields on the
// path; only Error where the parameter's interface declares it, because the value
// is printed by its Error from there on.
func (f *formatFlow) keepHanded(c *facts.Conversion, site *evidence, detail string) {
	names := []string{errorMethod}
	if (&unfollowedPanic{iface: c.To}).asks(stringMethod) {
		names = append(names, stringMethod)
	}
	if named := panickedType(c.From); named != nil {
		keepPrintingMethods(f.kept, named, site, detail, names...)
		return
	}
	keepPromotedPrinting(f.kept, types.NewPointer(c.From), site, detail, names...)
}

// walkCalls records every value a formatting call asks for a string.
func (f *formatFlow) walkCalls() error {
	x := f.kept.in.Facts
	for _, p := range x.Packages() {
		for _, file := range x.Files(p) {
			if err := f.walkFile(p.TypesInfo, file); err != nil {
				return err
			}
		}
	}
	return nil
}

// walkFile records the formatting calls of one source file.
func (f *formatFlow) walkFile(info *types.Info, file *ast.File) error {
	var failed error
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok || failed != nil {
			return failed == nil
		}
		if failed = f.panicked(info, call); failed != nil {
			return false
		}
		callees, _ := f.kept.in.callees(info, call)
		for _, callee := range callees {
			if sig, formats := f.printFunction(callee.Fn); formats && failed == nil {
				failed = f.call(info, call, callee.Fn, sig.shifted(callee.Shift))
			}
		}
		return failed == nil
	})
	return failed
}

// printFunction returns where fn carries its format string and its operands, and
// reports whether fn formats its operands at all: either the standard library
// declares it to, or the analysed program forwards its operands to one that does.
func (f *formatFlow) printFunction(fn *types.Func) (printSignature, bool) {
	if sig, formats := declaredPrintFunction(fn); formats {
		return sig, true
	}
	sig, forwards := f.wrappers[f.sites.of(fn)]
	return sig, forwards
}

// printWrappers are the functions of the analysed program that format their
// operands by forwarding them, each kept under the position its declaration is
// written at.
type printWrappers map[token.Position]printSignature

// forwardingWrappers returns the functions of the loaded configuration that format
// their operands by handing their whole final variadic list of any to a function that
// formats its operands, grown until no function joins, so a wrapper of a wrapper
// carries the rule of the one it calls. A wrapper's callers write the format string
// when the wrapper passes its own parameter to the format position; otherwise the
// wrapper formats every operand as the verb-less forms do.
func forwardingWrappers(in *Program, sites *declarationSites) printWrappers {
	candidates := variadicWrappers(in, sites)
	found := make(printWrappers, len(candidates))
	for joined := true; joined; {
		joined = false
		for i := range candidates {
			if _, held := found[candidates[i].at]; held {
				continue
			}
			sig, forwards := candidates[i].signature(sites, found)
			if !forwards {
				continue
			}
			found[candidates[i].at] = sig
			joined = true
		}
	}
	return found
}

// variadicWrapper is one function of the analysed program that may format its
// operands by forwarding them: where its own operands start, and every call that
// hands them on.
type variadicWrapper struct {
	forwards []forwardedCall
	at       token.Position
	operands int
}

// forwardedCall is one call that passes a function's whole variadic operand list to
// another function, with the parameter of the forwarding function each argument
// names, so that a format string the forwarding function was given is recognised
// where the call puts it.
type forwardedCall struct {
	to        *types.Func
	fromParam []int
	shift     int // [facts.Callee.Shift]
}

// signature returns where the wrapper carries its format string and its operands,
// and reports whether any call it makes formats them. The first call that does
// decides, in the order the body writes them.
func (w *variadicWrapper) signature(sites *declarationSites, found printWrappers) (printSignature, bool) {
	for _, call := range w.forwards {
		inner, formats := declaredPrintFunction(call.to)
		if !formats {
			inner, formats = found[sites.of(call.to)]
		}
		if !formats {
			continue
		}
		format := verbless
		if at := inner.shifted(call.shift).format; at >= 0 && at < len(call.fromParam) {
			format = call.fromParam[at]
		}
		return printSignature{format: format, operands: w.operands, wraps: inner.wraps}, true
	}
	return printSignature{}, false
}

// variadicWrappers returns every function of the analysed program whose final
// parameter is a variadic list of any, with the calls that pass that list on. It
// reads the program's own declarations through the one enumeration [Program]
// holds, so a loaded consumer's print wrapper is found exactly as the target's is.
func variadicWrappers(in *Program, sites *declarationSites) []variadicWrapper {
	var found []variadicWrapper
	for _, declared := range in.functions {
		if declared.decl.Body == nil {
			continue
		}
		if w, forwards := variadicOperands(in, sites, declared); forwards {
			found = append(found, w)
		}
	}
	return found
}

// variadicOperands reports whether one declaration takes a variadic list of any as
// its final parameter and hands that whole list to another function, and returns the
// calls that do. A list passed element by element, or a list of its own, is not one.
// The final parameter's element type is read through the boundary's own test of the
// empty interface.
func variadicOperands(in *Program, sites *declarationSites, declared programFunction) (variadicWrapper, bool) {
	sig := declared.fn.Signature()
	params := sig.Params()
	if !sig.Variadic() || params.Len() == 0 {
		return variadicWrapper{}, false
	}
	last := params.Len() - 1
	if list, isSlice := types.Unalias(params.At(last).Type()).(*types.Slice); !isSlice || !isEmptyInterface(list.Elem()) {
		return variadicWrapper{}, false
	}

	w := variadicWrapper{at: sites.of(declared.fn), operands: last}
	operands := params.At(last)
	strung := stringParameters(params)
	info := declared.info
	ast.Inspect(declared.decl.Body, func(n ast.Node) bool {
		call, isCall := n.(*ast.CallExpr)
		if !isCall || !forwardsOperands(info, call, operands) {
			return true
		}
		callees, _ := in.callees(info, call)
		for _, to := range callees {
			w.forwards = append(w.forwards, forwardedCall{to: to.Fn, shift: to.Shift, fromParam: parametersNamed(info, call.Args, strung)})
		}
		return true
	})
	return w, len(w.forwards) > 0
}

// stringParameters indexes the parameters of one signature that are typed as a
// string by their position, which is where a format string a caller writes arrives.
func stringParameters(params *types.Tuple) map[*types.Var]int {
	strung := make(map[*types.Var]int, params.Len())
	for i := range params.Len() {
		p := params.At(i)
		if types.Identical(p.Type(), types.Typ[types.String]) {
			strung[p] = i
		}
	}
	return strung
}

// forwardsOperands reports whether one call passes operands, and nothing else, as
// the list its final argument spreads.
func forwardsOperands(info *types.Info, call *ast.CallExpr, operands *types.Var) bool {
	if !call.Ellipsis.IsValid() || len(call.Args) == 0 {
		return false
	}
	spread, isIdent := ast.Unparen(call.Args[len(call.Args)-1]).(*ast.Ident)
	if !isIdent {
		return false
	}
	return info.Uses[spread] == operands
}

// parametersNamed returns, for each argument of one call, the string parameter of
// the forwarding function the argument names, or verbless where it names none. An
// argument that builds on such a parameter names it, because the verbs the caller
// wrote are in what it built.
func parametersNamed(info *types.Info, args []ast.Expr, strung map[*types.Var]int) []int {
	named := make([]int, len(args))
	for i, arg := range args {
		named[i] = verbless
		ast.Inspect(arg, func(n ast.Node) bool {
			if named[i] != verbless {
				return false
			}
			id, isIdent := n.(*ast.Ident)
			if !isIdent {
				return true
			}
			p, isVar := info.Uses[id].(*types.Var)
			if !isVar {
				return true
			}
			if at, holds := strung[p]; holds {
				named[i] = at
			}
			return true
		})
	}
	return named
}

// call records the operands of one formatting call that a string verb binds.
func (f *formatFlow) call(info *types.Info, call *ast.CallExpr, fn *types.Func, sig printSignature) error {
	if len(call.Args) <= sig.operands {
		return nil
	}
	operands := call.Args[sig.operands:]
	for _, op := range stringOperandsOf(info, call, sig, len(operands)) {
		at := info.TypeOf(operands[op.at])
		if at == nil {
			continue
		}
		if err := f.retain(at, operands[op.at].Pos(), "formatted by "+fn.FullName()+op.under); err != nil {
			return err
		}
	}
	for _, op := range printedOperandsOf(info, call, sig, len(operands)) {
		at := info.TypeOf(operands[op.at])
		if at == nil {
			continue
		}
		site, err := f.kept.site(operands[op.at].Pos())
		if err != nil {
			return err
		}
		recordPrinted(f.kept, at, &site, "formatted by "+fn.FullName()+op.under, false, op)
	}
	return nil
}

// printedOperandsOf returns the operands one call prints, each with whether a verb
// that binds it can be the default verb carrying the sharp flag. A form carrying no
// format string prints every operand under the default verb with no flag
// (doPrint in go1.27.3 src/fmt/print.go); a format string that is not a constant, or
// operands that arrive as a spread slice, may bind any operand to any verb.
func printedOperandsOf(info *types.Info, call *ast.CallExpr, sig printSignature, count int) []operand {
	if sig.format < 0 {
		return defaultOperands(everyOperand(count, ""))
	}
	if call.Ellipsis.IsValid() || sig.format >= len(call.Args) {
		return sharpOperands(everyOperand(count, " under every verb it may carry"))
	}
	format, written := constantString(info, call.Args[sig.format])
	if !written {
		return sharpOperands(everyOperand(count, " under every verb it may carry"))
	}
	return printedOperands(format, count)
}

// printedOperands is the operands a constant format string prints: each operand a
// verb other than %T binds, and every operand past the last one a verb consumed,
// which the formatting package prints under the default verb with no flag unless the
// format selected an operand by an explicit index.
func printedOperands(format string, count int) []operand {
	scan := stringOperands(format, count, stringVerbs)
	if scan.reordered {
		return scan.printed
	}
	for at := scan.reached; at < count; at++ {
		scan.printed = append(scan.printed, operand{at: at, under: " past the format's last verb", verb: 'v'})
	}
	return scan.printed
}

// defaultOperands marks every operand as one the default verb with no flag prints.
func defaultOperands(all []operand) []operand {
	for i := range all {
		all[i].verb = 'v'
	}
	return all
}

// sharpOperands marks every operand as one any verb may print, the default verb
// with the sharp flag among them.
func sharpOperands(all []operand) []operand {
	for i := range all {
		all[i].verb, all[i].sharpV = anyVerb, true
	}
	return all
}

// stringOperandsOf returns the operands one call binds to a verb valid for a
// string. A form carrying no format string binds every operand, and so does a
// call whose format string is not a constant or whose operands arrive as a spread
// slice, because what the verbs are cannot be read at the site.
//
// An operand the verbs never reach is bound as well, under the default verb: the
// formatting package renders every operand past the last one a verb consumed, and
// does so unless the format selected an operand by an explicit index.
func stringOperandsOf(info *types.Info, call *ast.CallExpr, sig printSignature, count int) []operand {
	if sig.format < 0 {
		return everyOperand(count, "")
	}
	if call.Ellipsis.IsValid() || sig.format >= len(call.Args) {
		return everyOperand(count, " under every verb it may carry")
	}
	format, written := constantString(info, call.Args[sig.format])
	if !written {
		return everyOperand(count, " under every verb it may carry")
	}

	verbs := stringVerbs
	if sig.wraps {
		verbs += wrapVerb
	}
	scan := stringOperands(format, count, verbs)
	if scan.reordered {
		return scan.bound
	}
	for at := scan.reached; at < count; at++ {
		scan.bound = append(scan.bound, operand{at: at, under: " past the format's last verb"})
	}
	return scan.bound
}

// everyOperand binds each of count operands, which is what a call whose verbs
// cannot be read at the site is taken to do.
func everyOperand(count int, under string) []operand {
	all := make([]operand, 0, count)
	for i := range count {
		all = append(all, operand{at: i, under: under})
	}
	return all
}

// stringOperands parses one format string and returns what it says about the
// operands of its call. The grammar is the formatting package's own: a per cent
// sign, flags, an explicit argument index, a width, a precision that may carry an
// index of its own, then the verb, with a doubled per cent sign standing for the
// character and an asterisk taking its width or precision from an operand of its
// own.
func stringOperands(format string, count int, verbs string) formatScan {
	var scan formatScan
	arg := 0
	for i := 0; i < len(format); {
		if format[i] != '%' {
			i++
			continue
		}
		i++
		if i < len(format) && format[i] == '%' {
			i++
			continue
		}
		d, held := readDirective(format, i, arg)
		scan.reordered = scan.reordered || d.indexed
		i = d.next
		if !held {
			break
		}
		if d.arg < count {
			scan.add(&d, verbs)
		}
		arg = d.arg + 1
		scan.reached = arg
	}
	return scan
}

// add records what one directive binding an operand of the call says of it:
// whether the verb asks it for a string, and how it prints, which every verb but
// %T does.
func (scan *formatScan) add(d *directive, verbs string) {
	if bindsAString(d.verb, d.sharp, verbs) {
		scan.bound = append(scan.bound, operand{at: d.arg, under: " under %" + string(d.verb)})
	}
	if d.verb == 'T' {
		return
	}
	op := operand{at: d.arg, under: " under %" + string(d.verb), verb: d.verb, sharpV: d.verb == 'v' && d.sharp}
	if d.verb == 'w' {
		op.verb = 'v' // the wrapping verb prints as the default one (handleMethods)
	}
	if op.sharpV {
		op.under = " under %#v"
	}
	scan.printed = append(scan.printed, op)
}

// directive is one verb of a format string: the operand it binds, where the
// format continues after it, the verb itself, whether an explicit index chose the
// operand, and whether the sharp flag stands before the verb.
type directive struct {
	arg     int
	next    int
	verb    rune
	indexed bool
	sharp   bool
}

// readDirective parses one directive, from just after its per cent sign, over the
// operands a call reached so far, and reports whether the string held a verb at
// all.
func readDirective(format string, i, arg int) (directive, bool) {
	flags := i
	i = skipWhile(format, i, formatFlags)
	d := directive{arg: arg, sharp: strings.IndexByte(format[flags:i], '#') >= 0}

	d.arg, i, d.indexed = readIndex(format, i, d.arg)
	d.arg, i = readWidth(format, i, d.arg)
	if i < len(format) && format[i] == '.' {
		var precision bool
		d.arg, i, precision = readIndex(format, i+1, d.arg)
		d.arg, i = readWidth(format, i, d.arg)
		d.indexed = d.indexed || precision
	}
	if i >= len(format) {
		d.next = i
		return d, false
	}

	verb, size := utf8.DecodeRuneInString(format[i:])
	d.verb, d.next = verb, i+size
	return d, true
}

// bindsAString reports whether one verb asks its operand for a string. The sharp
// flag before the default verb asks for a Go-syntax representation instead, which
// the formatting package renders without calling either method.
func bindsAString(verb rune, sharp bool, verbs string) bool {
	if verb == 'v' && sharp {
		return false
	}
	return strings.ContainsRune(verbs, verb)
}

// readIndex reads an explicit argument index and returns the operand it selects,
// the position after it, and whether there was one. An index of no digits, of more
// digits than any call has operands, of zero, or with no closing bracket is not an
// index, and the formatting package renders the text as it stands.
func readIndex(format string, i, arg int) (selected, next int, indexed bool) {
	if i >= len(format) || format[i] != '[' {
		return arg, i, false
	}
	j := i + 1
	n, digits := 0, 0
	for j < len(format) && format[j] >= '0' && format[j] <= '9' {
		n = n*10 + int(format[j]-'0')
		j, digits = j+1, digits+1
	}
	if digits == 0 || digits > 6 || n < 1 || j >= len(format) || format[j] != ']' {
		return arg, i, false
	}
	return n - 1, j + 1, true
}

// readWidth reads a width or a precision, which takes an operand of its own when
// it is written as an asterisk.
func readWidth(format string, i, arg int) (reached, next int) {
	if i < len(format) && format[i] == '*' {
		return arg + 1, i + 1
	}
	return arg, skipWhile(format, i, "0123456789")
}

// skipWhile returns the first position at or after i whose character is not in
// set.
func skipWhile(format string, i int, set string) int {
	for i < len(format) && strings.IndexByte(set, format[i]) >= 0 {
		i++
	}
	return i
}

// constantString returns the value of a format string the call writes as a
// constant, and reports whether the argument is one.
func constantString(info *types.Info, expr ast.Expr) (string, bool) {
	value := info.Types[expr].Value
	if value == nil {
		// An identifier naming a constant is recorded as a use of that constant
		// rather than as an expression carrying a value.
		if c, isConst := resolveObject(info, expr).(*types.Const); isConst {
			value = c.Val()
		}
	}
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

// retain records the string and error methods of every defined type a value of t
// carries.
func (f *formatFlow) retain(t types.Type, at token.Pos, detail string) error {
	site, err := f.kept.site(at)
	if err != nil {
		return err
	}
	for _, named := range formattedTypes(t) {
		f.keepPrinting(named, &site, detail)
	}
	return nil
}

// keepPrinting records the string and error methods of one type, a method it has
// by promotion with the embedded fields the call reads.
func (f *formatFlow) keepPrinting(named *types.Named, site *evidence, detail string) {
	keepPrintingMethods(f.kept, named, site, detail, stringMethod, errorMethod)
}

// keepPrintingMethods records each of the named methods of one type the formatting
// machinery calls, in the form it calls it, a method the type has by promotion with
// the embedded fields the call reads.
//
// A method of a generic type is read at the type's instantiation, so it has the
// form there, and the method recorded is the one the type declares.
func keepPrintingMethods(kept *retention, named *types.Named, site *evidence, detail string, names ...string) {
	for m := range named.Methods() {
		if slices.Contains(names, m.Name()) && keepsAs(m) {
			kept.record(m.Origin(), site, detail)
		}
	}
	keepPromotedPrinting(kept, types.NewPointer(named), site, detail, names...)
}

// keepPromotedPrinting records each of the named methods a value of type t has by
// promotion, with the embedded fields the call reads, where the formatting
// machinery may call it.
func keepPromotedPrinting(kept *retention, t types.Type, site *evidence, detail string, names ...string) {
	set := types.NewMethodSet(t)
	for _, name := range names {
		if sel := set.Lookup(nil, name); sel != nil {
			if m, isFunc := sel.Obj().(*types.Func); isFunc && keepsAs(m) {
				kept.promoted(t, sel, site, detail)
			}
		}
	}
}

// keepsAs reports whether the formatting machinery may call m: m has the form
// [printsAs] names, or m is a String or Error method taking nothing and returning a
// value of a type parameter, written through an alias or not, which may have that
// form at an instantiation. No constraint is read, so the answer fails closed.
func keepsAs(m *types.Func) bool {
	if printsAs(m) {
		return true
	}
	sig := m.Signature()
	if (m.Name() != stringMethod && m.Name() != errorMethod) || sig.TypeParams().Len() != 0 ||
		sig.Params().Len() != 0 || sig.Results().Len() != 1 {
		return false
	}
	_, isParam := types.Unalias(sig.Results().At(0).Type()).(*types.TypeParam)
	return isParam
}

// printsAs reports whether m has the signature the formatting machinery calls a
// method of its name with: String, Error and GoString taking nothing and returning
// one string, Format taking a fmt.State and a rune and returning nothing.
//
// A method declaring type parameters of its own satisfies no interface, so the
// machinery never calls it.
func printsAs(m *types.Func) bool {
	sig := m.Signature()
	if sig.TypeParams().Len() != 0 {
		return false
	}
	switch m.Name() {
	case stringMethod, errorMethod, goStringMethod:
		return sig.Params().Len() == 0 && sig.Results().Len() == 1 &&
			types.Identical(sig.Results().At(0).Type(), types.Typ[types.String])
	case formatMethod:
		if sig.Params().Len() != 2 || sig.Results().Len() != 0 {
			return false
		}
		state, isNamed := types.Unalias(sig.Params().At(0).Type()).(*types.Named)
		return isNamed && state.Obj().Pkg() != nil && state.Obj().Pkg().Path() == "fmt" && state.Obj().Name() == "State" &&
			types.Identical(sig.Params().At(1).Type(), types.Typ[types.Rune])
	default:
		return false
	}
}

// recordPrinted records what the formatting machinery reads of one operand of
// static type t it prints under one verb, where the walk enumerates it
// ([printedFields]): every field it prints, written or not, and on every type it can
// call a method on ([formattedTypes]) the Format method, which it calls under every
// verb but %T and %p, GoString where the default verb with the sharp flag may print
// the operand, and String and Error where str says the caller does not record them
// itself. An operand the walk does not enumerate records nothing here.
func recordPrinted(kept *retention, t types.Type, site *evidence, detail string, str bool, op operand) {
	fields, enumerated := printedFields(t, op.verb, op.sharpV)
	if !enumerated {
		return
	}
	for _, field := range fields {
		kept.record(field, site, detail)
	}
	var names []string
	if op.verb != 'p' {
		names = append(names, formatMethod)
	}
	if op.sharpV {
		names = append(names, goStringMethod)
	}
	if str {
		names = append(names, stringMethod, errorMethod)
	}
	for _, named := range formattedTypes(t) {
		keepPrintingMethods(kept, named, site, detail, names...)
	}
}

// printedFields returns every field fmt prints of a value of static type t under
// one verb, following printArg, handleMethods and printValue (go1.27.3
// src/fmt/print.go): a value whose method set holds a method the verb calls
// (Format, GoString under %#v, Error or String under %v %s %q %x %X) prints none
// of its fields, no method is called below an unexported field, and only the
// operand itself is dereferenced. It reports false where a printed value has an
// interface, type-parameter or reflect.Value type, whose dynamic value t does not
// give.
func printedFields(t types.Type, verb rune, sharpV bool) ([]*types.Var, bool) {
	w := printedWalk{verb: verb, sharpV: sharpV, seen: make(map[string]bool)}
	t = types.Unalias(t)
	if w.callsMethod(t) {
		return nil, true
	}
	if pointer, isPointer := t.Underlying().(*types.Pointer); isPointer {
		t = pointer.Elem()
	}
	queue := []printedValue{{t: t, methods: true}}
	for len(queue) > 0 {
		next, known := w.step(queue[0])
		if !known {
			return nil, false
		}
		queue = append(queue[1:], next...)
	}
	return w.fields, true
}

// printedValue is one value the formatting machinery prints, by its static type,
// and whether it may call a method on it.
type printedValue struct {
	t       types.Type
	methods bool
}

// printedWalk is the state of one [printedFields] walk.
type printedWalk struct {
	seen   map[string]bool
	fields []*types.Var
	verb   rune
	sharpV bool
}

// step records the fields one printed value prints and returns the values beneath
// it the machinery prints, reporting false where the value's type is one whose
// dynamic value the static type does not give.
func (w *printedWalk) step(v printedValue) ([]printedValue, bool) {
	t := types.Unalias(v.t)
	key := resolve.Spell(t, nil)
	if v.methods {
		key += "\x00methods"
	}
	if w.seen[key] {
		return nil, true
	}
	w.seen[key] = true
	if isReflectHandle(t) {
		return nil, false
	}
	if _, isInterface := t.Underlying().(*types.Interface); isInterface {
		return nil, false
	}
	if v.methods && w.callsMethod(t) {
		return nil, true
	}
	var next []printedValue
	switch u := t.Underlying().(type) {
	case *types.Struct:
		for field := range u.Fields() {
			w.fields = append(w.fields, field)
			next = append(next, printedValue{t: field.Type(), methods: v.methods && field.Exported()})
		}
	case *types.Array:
		next = append(next, printedValue{t: u.Elem(), methods: v.methods})
	case *types.Slice:
		next = append(next, printedValue{t: u.Elem(), methods: v.methods})
	case *types.Map:
		next = append(next, printedValue{t: u.Key(), methods: v.methods}, printedValue{t: u.Elem(), methods: v.methods})
	}
	return next, true
}

// callsMethod reports whether the machinery prints a value of type t through a
// method of its method set under the walk's verb rather than by its fields. Under
// any verb only Format is sure to be called.
func (w *printedWalk) callsMethod(t types.Type) bool {
	if _, isInterface := t.Underlying().(*types.Interface); isInterface || w.verb == 'p' {
		return false
	}
	set := types.NewMethodSet(t)
	has := func(name string) bool {
		sel := set.Lookup(nil, name)
		if sel == nil {
			return false
		}
		m, isFunc := sel.Obj().(*types.Func)
		return isFunc && printsAs(m)
	}
	switch {
	case has(formatMethod):
		return true
	case w.verb == anyVerb:
		return false
	case w.verb == 'v' && w.sharpV:
		return has(goStringMethod)
	case strings.ContainsRune(stringVerbs, w.verb):
		return has(errorMethod) || has(stringMethod)
	default:
		return false
	}
}

// formattedTypes returns every defined type the machinery formats a value of t
// through: the types the value is composed of, and those an embedded or exported
// field of a struct type among them holds, defined or with no name, at any depth.
// The walk stops at an interface, whose dynamic type is not seen here, and at an
// unexported field, which is printed without a method call.
func formattedTypes(t types.Type) []*types.Named {
	w := formatWalk{seen: make(map[string]bool), walked: make(map[*types.Struct]bool)}
	for queue := []types.Type{t}; len(queue) > 0; {
		next := queue[0]
		queue = append(queue[1:], w.step(next)...)
	}
	return w.found
}

// formatWalk is the state of one [formattedTypes] walk.
type formatWalk struct {
	seen   map[string]bool
	walked map[*types.Struct]bool
	found  []*types.Named
}

// step records the defined types a value of t is composed of and returns the types
// the walk continues to: the underlying type of each, and the fields of each struct.
func (w *formatWalk) step(t types.Type) []types.Type {
	named, structs := typesReached(t)
	var next []types.Type
	for _, one := range named {
		key := resolve.Spell(one, nil)
		if w.seen[key] {
			continue
		}
		w.seen[key] = true
		w.found = append(w.found, one)
		if st, isStruct := one.Underlying().(*types.Struct); isStruct {
			structs = append(structs, st)
		} else {
			next = append(next, one.Underlying())
		}
	}
	for _, st := range structs {
		next = append(next, w.fields(st)...)
	}
	return next
}

// fields returns the types of the fields of one struct the machinery formats, once
// per struct.
func (w *formatWalk) fields(st *types.Struct) []types.Type {
	if w.walked[st] {
		return nil
	}
	w.walked[st] = true
	var held []types.Type
	for field := range st.Fields() {
		if field.Exported() || field.Embedded() {
			held = append(held, field.Type())
		}
	}
	return held
}
