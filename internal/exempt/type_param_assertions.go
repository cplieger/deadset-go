package exempt

import (
	"go/ast"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// typeParamAssertionOf is the package whose source writes an assertion whose
// asserted type is built from a type parameter, or whose operand's interface is
// ([opensAssertion]), or instantiates a generic function of the standard library
// that asserts so ([stdAssertions]): the program's own packages and its programs run
// on their own first, then every package outside the program they import at any
// depth, read alike. A package whose source the load cannot read whole, or whose
// origin it does not know, counts as one that does. Each instantiation decides what
// such an assertion asserts, so any type may answer it with any of its methods.
func typeParamAssertionOf(in *Program) (*types.Package, bool) {
	program, found := programAssertsTypeParam(in)
	if found != nil {
		return found, true
	}
	std := stdAssertions{sources: in.sources, known: make(map[string]bool)}
	roots, found := ownInstantiations(in, &std, program)
	if found != nil {
		return found, true
	}
	for _, pkg := range dependencies(roots, program) {
		if dependencyAssertsTypeParam(in, &std, program, pkg) {
			return pkg, true
		}
	}
	return nil, false
}

// ownInstantiations is the packages the program's packages and its programs run on
// their own are, and the first of them that instantiates an asserting generic of the
// standard library, or a program that writes such an assertion, nil where none does.
func ownInstantiations(in *Program, std *stdAssertions, program map[*types.Package]bool) (roots []*types.Package, found *types.Package) {
	for _, p := range in.Facts.Program() {
		if p.TypesInfo == nil {
			continue
		}
		roots = append(roots, p.Types)
		if pkg, asserts := std.instantiated(p.TypesInfo, program); asserts {
			return roots, pkg
		}
	}
	for _, run := range in.Result.Programs {
		if run.File == nil || run.Info == nil {
			continue
		}
		roots = append(roots, run.Package)
		if assertsTypeParam(run.File, run.Info) {
			return roots, run.Package
		}
		if pkg, asserts := std.instantiated(run.Info, program); asserts {
			return roots, pkg
		}
	}
	return roots, nil
}

// programAssertsTypeParam is the program's packages, and the first of them whose
// source writes such an assertion, nil where none does.
func programAssertsTypeParam(in *Program) (map[*types.Package]bool, *types.Package) {
	program := make(map[*types.Package]bool)
	var found *types.Package
	for _, p := range in.Facts.Program() {
		if p.Types == nil || p.TypesInfo == nil {
			continue
		}
		program[p.Types] = true
		if found == nil && slices.ContainsFunc(in.Facts.Files(p), func(f *ast.File) bool { return assertsTypeParam(f, p.TypesInfo) }) {
			found = p.Types
		}
	}
	return program, found
}

// dependencyAssertsTypeParam reports whether one package outside the program counts
// as writing such an assertion: a module's package whose source writes one or such an
// instantiation of the standard library, as the program's own source is read, or
// whose source the load cannot read whole, and a package of unknown origin. A
// package of the standard library is read only through its generics' instantiations.
func dependencyAssertsTypeParam(in *Program, std *stdAssertions, program map[*types.Package]bool, pkg *types.Package) bool {
	switch in.sources.Origin(pkg) {
	case load.StandardOrigin:
		return false
	case load.UnknownOrigin:
		return !pseudoPackage(pkg)
	}
	source, read := in.sources.Read(pkg)
	if !read || !source.Complete {
		return true
	}
	if slices.ContainsFunc(source.Files, func(f *ast.File) bool { return assertsTypeParam(f, source.Info) }) {
		return true
	}
	_, asserts := std.instantiated(source.Info, program)
	return asserts
}

// pseudoPackage reports whether pkg is unsafe or cgo's C, which no load lists and
// which declare no code an assertion could stand in.
func pseudoPackage(pkg *types.Package) bool {
	return pkg == types.Unsafe || pkg.Path() == "unsafe" || pkg.Path() == "C"
}

// dependencies is every package roots import at any depth that is not one of the
// program's, ordered by path.
func dependencies(roots []*types.Package, program map[*types.Package]bool) []*types.Package {
	seen := make(map[*types.Package]bool)
	var queue, found []*types.Package
	for _, pkg := range roots {
		if pkg != nil {
			queue = append(queue, pkg)
		}
	}
	for len(queue) > 0 {
		pkg := queue[0]
		queue = queue[1:]
		for _, imported := range pkg.Imports() {
			if !seen[imported] && !program[imported] {
				seen[imported] = true
				found = append(found, imported)
				queue = append(queue, imported)
			}
		}
	}
	slices.SortFunc(found, func(a, b *types.Package) int { return strings.Compare(a.Path(), b.Path()) })
	return found
}

// assertsTypeParam reports whether a syntax tree writes an assertion whose asserted
// type is built from a type parameter, or whose operand's interface is, or refers to
// errors.As, errors.AsType or reflect.TypeAssert other than as a call's callee: a
// function value, an argument or an assignment, which asserts what no call states.
func assertsTypeParam(n ast.Node, info *types.Info) bool {
	callees := make(map[*ast.Ident]bool)
	ast.Inspect(n, func(n ast.Node) bool {
		if call, isCall := n.(*ast.CallExpr); isCall {
			if id := calleeIdent(call.Fun); id != nil {
				callees[id] = true
			}
		}
		return true
	})
	found := false
	ast.Inspect(n, func(n ast.Node) bool {
		if id, isIdent := n.(*ast.Ident); isIdent && !callees[id] && assertingFunc(info.Uses[id]) {
			found = true
		}
		found = found || opensAssertion(n, info)
		return !found
	})
	return found
}

// assertingFunc reports whether obj is errors.As, errors.AsType or reflect.TypeAssert.
func assertingFunc(obj types.Object) bool {
	fn, isFunc := obj.(*types.Func)
	if !isFunc || fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case "errors":
		return fn.Name() == "As" || fn.Name() == "AsType"
	case "reflect":
		return fn.Name() == reflectTypeAssert
	}
	return false
}

// opensAssertion reports whether one node is such an assertion: a type assertion,
// the x.(type) of a type switch, a type switch case, errors.As and errors.AsType by
// their target ([facts.ErrorsAsTarget]) or the error they inspect
// ([facts.ErrorsOperand]), errors.As whose target's type is known only at run time
// ([facts.ErrorsAsOpaque]), and reflect.TypeAssert. An operand's type is always an
// interface, so one test serves both sides.
func opensAssertion(n ast.Node, info *types.Info) bool {
	switch n := n.(type) {
	case *ast.TypeAssertExpr:
		return openType(info.TypeOf(n.X)) || (n.Type != nil && openType(info.TypeOf(n.Type)))
	case *ast.TypeSwitchStmt:
		return slices.ContainsFunc(caseTypes(n, info), openType)
	case *ast.CallExpr:
		if openType(facts.ErrorsAsTarget(info, n)) || openType(facts.ErrorsOperand(info, n)) || facts.ErrorsAsOpaque(info, n) {
			return true
		}
		t, is := reflectInstance(info, n.Fun, reflectTypeAssert)
		return is && openType(t)
	}
	return false
}

// openType reports whether t is built from a type parameter: the parameter itself,
// or a type such as *T, []T, map[K]T or an interface that mentions one.
func openType(t types.Type) bool {
	return t != nil && len(facts.TypeParamsIn(t)) > 0
}

// stdAssertions answers which generic functions of the standard library write such
// an assertion, in their body or in a generic function their body instantiates with
// a type argument built from their own type parameters, each function's answer
// computed once from the source the load holds.
type stdAssertions struct {
	sources *load.Sources
	known   map[string]bool // by package path, receiver type name and function name
}

// instantiated is the package of the first generic function one package's code
// instantiates, by a call or as a value, that is the standard library's and asserts
// so, whatever its type arguments: a closed composite argument such as []I still
// dispatches through the interface it holds. A generic of unknown origin counts as
// asserting; one of a module is read as that module's source.
func (s *stdAssertions) instantiated(info *types.Info, program map[*types.Package]bool) (*types.Package, bool) {
	ids := slices.Collect(maps.Keys(info.Instances))
	slices.SortFunc(ids, func(a, b *ast.Ident) int { return int(a.Pos() - b.Pos()) })
	for _, id := range ids {
		fn, isFunc := info.Uses[id].(*types.Func)
		if !isFunc || fn.Pkg() == nil || program[fn.Pkg()] {
			continue
		}
		switch s.sources.Origin(fn.Pkg()) {
		case load.ModuleOrigin:
			continue
		case load.UnknownOrigin:
			return fn.Pkg(), true
		}
		if !answeredAtCall(fn) && s.asserts(fn, nil) {
			return fn.Pkg(), true
		}
	}
	return nil, false
}

// answeredAtCall reports whether fn is errors.AsType or reflect.TypeAssert, whose
// assertion a direct call states itself: [opensAssertion] reads its type argument
// there, and [assertsTypeParam] fires on any other reference to them.
func answeredAtCall(fn *types.Func) bool {
	switch fn.Pkg().Path() {
	case "errors":
		return fn.Name() == "AsType"
	case "reflect":
		return fn.Name() == reflectTypeAssert
	}
	return false
}

// asserts reports whether the body of one generic function of the standard library
// writes such an assertion, or instantiates a generic function that does with a type
// argument built from its own type parameters. A function whose source or body the
// load does not hold whole counts as asserting, since nothing rules it out. within is the
// source reading the function's package was read in, when the caller holds it.
func (s *stdAssertions) asserts(fn *types.Func, within *load.Source) bool {
	key := fn.Pkg().Path() + "." + fn.Name()
	if r := fn.Signature().Recv(); r != nil {
		key = fn.Pkg().Path() + "." + receiverName(r.Type()) + "." + fn.Name()
	}
	if held, known := s.known[key]; known {
		return held
	}
	s.known[key] = false
	source := within
	if source == nil || !readsPackage(source, fn.Pkg().Path()) {
		read, ok := s.sources.Read(fn.Pkg())
		if !ok || !read.Complete {
			s.known[key] = true
			return true
		}
		source = read
	}
	body := funcBody(source, fn)
	held := body == nil || assertsTypeParam(body, source.Info) || s.passesOn(body, source)
	s.known[key] = held
	return held
}

// passesOn reports whether one generic body forwards to a generic that asserts so:
// a generic function it instantiates with a type argument built from a type
// parameter, or a method, by a call, a value or an expression, of a generic type it
// instantiates so, each followed to its declaration.
func (s *stdAssertions) passesOn(body *ast.BlockStmt, source *load.Source) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		if id, isIdent := n.(*ast.Ident); isIdent && !found {
			if callee, forwards := forwardedTo(source.Info, id); forwards {
				found = s.asserts(callee, source)
			}
		}
		return !found
	})
	return found
}

// forwardedTo is the generic one identifier of a generic body forwards to, its
// origin for a method of an instantiated generic type, and false where it forwards
// to none built from a type parameter.
func forwardedTo(info *types.Info, id *ast.Ident) (*types.Func, bool) {
	callee, isFunc := info.Uses[id].(*types.Func)
	if !isFunc || callee.Pkg() == nil {
		return nil, false
	}
	if inst, instantiated := info.Instances[id]; instantiated {
		return callee, slices.ContainsFunc(slices.Collect(inst.TypeArgs.Types()), openType)
	}
	if recv := callee.Signature().Recv(); recv != nil && openType(recv.Type()) {
		return callee.Origin(), true
	}
	return nil, false
}

// readsPackage reports whether a source reading is of the package at path.
func readsPackage(source *load.Source, path string) bool {
	for _, obj := range source.Info.Defs {
		if obj != nil && obj.Pkg() != nil {
			return obj.Pkg().Path() == path
		}
	}
	return false
}

// funcBody is the body of the declaration of fn in a source reading of its package,
// a method matched by its receiver's type name, and nil where the reading holds none.
func funcBody(source *load.Source, fn *types.Func) *ast.BlockStmt {
	recv := ""
	if r := fn.Signature().Recv(); r != nil {
		recv = receiverName(r.Type())
	}
	for _, f := range source.Files {
		for _, decl := range f.Decls {
			if d, isFunc := decl.(*ast.FuncDecl); isFunc && d.Name.Name == fn.Name() && d.Body != nil && declaredOn(source, d, recv) {
				return d.Body
			}
		}
	}
	return nil
}

// declaredOn reports whether one function declaration of a source reading is a
// method of the defined type named recv, or a function where recv is empty.
func declaredOn(source *load.Source, d *ast.FuncDecl, recv string) bool {
	declared, _ := source.Info.Defs[d.Name].(*types.Func)
	if declared == nil {
		return false
	}
	r := declared.Signature().Recv()
	return (r == nil && recv == "") || (r != nil && receiverName(r.Type()) == recv)
}

// retainEveryMethod appends, for an assertion to a type parameter that pkg's source
// writes, every method of every defined type the program declares, every embedded
// field a method can be promoted through, and every method of an interface embedded
// in a struct, which a promoted call dispatches through. Each is held whatever else is
// live, with production standing wherever it or the assertion is written: the
// instantiation decides the interface, so no method set can be ruled out.
func retainEveryMethod(in *Program, pkg *types.Package, retained []Exemption) ([]Exemption, error) {
	detail := "asserts what each instantiation of a type-parameter assertion in " + pkg.Path() + " decides"
	for _, member := range declaredMembers(in) {
		id, inventoried := in.Resolve.Object(member)
		if !inventoried {
			continue
		}
		consumer, site, err := in.Resolve.Site(member.Pos())
		if err != nil {
			return nil, err
		}
		retained = append(retained, Exemption{
			ID: id, Class: string(vocab.InterfaceSatisfaction), Detail: detail, Consumer: consumer,
			File: in.Resolve.File(member.Pos()), Site: site, Build: in.Resolve.Build(member.Pos()), Production: true,
		})
	}
	return retained, nil
}

// declaredMembers is, for every type a package of the target declares, every method
// of a defined type that is no interface, generic ones included, and the promotion
// members of its struct type and of a struct type an alias names ([structMembers]).
func declaredMembers(in *Program) []types.Object {
	var members []types.Object
	for _, p := range in.Facts.Packages() {
		if p.Types == nil {
			continue
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			if obj, declared := scope.Lookup(name).(*types.TypeName); declared {
				members = typeMembers(obj, members)
			}
		}
	}
	return members
}

// typeMembers appends the members one declared type contributes: an alias the
// promotion members of the struct it names, a defined type that is no interface its
// methods and the promotion members of its struct type.
func typeMembers(obj *types.TypeName, members []types.Object) []types.Object {
	if obj.IsAlias() {
		return structMembers(types.Unalias(obj.Type()), members)
	}
	named, isNamed := obj.Type().(*types.Named)
	if !isNamed || types.IsInterface(named) {
		return members
	}
	for m := range named.Methods() {
		members = append(members, m)
	}
	return structMembers(named.Underlying(), members)
}

// structMembers appends, for a struct type and each struct type literal its fields
// hold through a pointer, a slice, an array, a map or a channel, every embedded field
// and every method of an interface a field embeds. A defined type's fields are its
// own declaration's.
func structMembers(t types.Type, members []types.Object) []types.Object {
	u := types.Unalias(t)
	if elem, holds := elementOf(u); holds {
		return structMembers(elem, members)
	}
	st, isStruct := u.(*types.Struct)
	if !isStruct {
		return members
	}
	for field := range st.Fields() {
		if field.Embedded() {
			members = append(members, field)
			members = embeddedInterfaceMethods(field.Type(), members)
		}
		members = structMembers(field.Type(), members)
	}
	return members
}

// elementOf is the element type of a pointer, a slice, an array, a map or a channel.
func elementOf(t types.Type) (types.Type, bool) {
	switch u := t.(type) {
	case *types.Pointer:
		return u.Elem(), true
	case *types.Slice:
		return u.Elem(), true
	case *types.Array:
		return u.Elem(), true
	case *types.Chan:
		return u.Elem(), true
	case *types.Map:
		return u.Elem(), true
	}
	return nil, false
}

// embeddedInterfaceMethods appends every method of the interface an embedded field's
// type is, through which a call promoted from the struct dispatches.
func embeddedInterfaceMethods(t types.Type, members []types.Object) []types.Object {
	if iface, isInterface := t.Underlying().(*types.Interface); isInterface {
		for m := range iface.Methods() {
			members = append(members, m)
		}
	}
	return members
}
