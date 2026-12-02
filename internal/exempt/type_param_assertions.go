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
// with an interface or a type parameter where that function asserts so
// ([stdAssertions]): the program's own first, then a package outside the program
// that belongs to a module, read alike. Each instantiation decides what such an
// assertion asserts, so any type may answer it with any of its methods.
func typeParamAssertionOf(in *Program) (*types.Package, bool) {
	program, found := programAssertsTypeParam(in)
	if found != nil {
		return found, true
	}
	std := stdAssertions{sources: in.sources, known: make(map[string]bool)}
	for _, p := range in.Facts.Program() {
		if p.TypesInfo == nil {
			continue
		}
		if pkg, asserts := std.instantiated(p.TypesInfo, program); asserts {
			return pkg, true
		}
	}
	for _, pkg := range dependencies(program) {
		if dependencyAssertsTypeParam(in, &std, program, pkg) {
			return pkg, true
		}
	}
	return nil, false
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

// dependencyAssertsTypeParam reports whether the source of one package outside the
// program that belongs to a module writes such an assertion or such an
// instantiation of the standard library, as the program's own source is read.
func dependencyAssertsTypeParam(in *Program, std *stdAssertions, program map[*types.Package]bool, pkg *types.Package) bool {
	if !in.sources.InModule(pkg) {
		return false
	}
	source, read := in.sources.Read(pkg)
	if !read {
		return false
	}
	if slices.ContainsFunc(source.Files, func(f *ast.File) bool { return assertsTypeParam(f, source.Info) }) {
		return true
	}
	_, asserts := std.instantiated(source.Info, program)
	return asserts
}

// dependencies is every package the program imports at any depth that is not one of
// its own, ordered by path.
func dependencies(program map[*types.Package]bool) []*types.Package {
	seen := make(map[*types.Package]bool)
	var queue, found []*types.Package
	for pkg := range program {
		queue = append(queue, pkg)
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
// the x.(type) of a type switch, a type switch case, errors.As and errors.AsType
// ([facts.ErrorsAsTarget]), errors.As whose target's type is known only at run time
// ([facts.ErrorsAsOpaque]), and reflect.TypeAssert. An operand's type is always an
// interface, so one test serves both sides.
func opensAssertion(n ast.Node, info *types.Info) bool {
	switch n := n.(type) {
	case *ast.TypeAssertExpr:
		return openType(info.TypeOf(n.X)) || (n.Type != nil && openType(info.TypeOf(n.Type)))
	case *ast.TypeSwitchStmt:
		return slices.ContainsFunc(caseTypes(n, info), openType)
	case *ast.CallExpr:
		if openType(facts.ErrorsAsTarget(info, n)) || facts.ErrorsAsOpaque(info, n) {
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

// instantiated is the package of the first generic function of the standard library
// one package's code instantiates with a type argument that is an interface or
// built from a type parameter, and whose body asserts so.
func (s *stdAssertions) instantiated(info *types.Info, program map[*types.Package]bool) (*types.Package, bool) {
	ids := slices.Collect(maps.Keys(info.Instances))
	slices.SortFunc(ids, func(a, b *ast.Ident) int { return int(a.Pos() - b.Pos()) })
	for _, id := range ids {
		inst := info.Instances[id]
		fn, isFunc := info.Uses[id].(*types.Func)
		if !isFunc || fn.Pkg() == nil || program[fn.Pkg()] || s.sources.InModule(fn.Pkg()) || answeredAtCall(fn) {
			continue
		}
		if slices.ContainsFunc(slices.Collect(inst.TypeArgs.Types()), openArgument) && s.asserts(fn, nil) {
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

// openArgument reports whether a type argument leaves what an assertion to it
// asserts open: an interface, a type parameter, or a type built from one.
func openArgument(t types.Type) bool {
	return types.IsInterface(t) || len(facts.TypeParamsIn(t)) > 0
}

// asserts reports whether the body of one generic function of the standard library
// writes such an assertion, or instantiates a generic function that does with a type
// argument built from its own type parameters. A function whose source or body the
// load does not hold counts as asserting, since nothing rules it out. within is the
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
		if !ok {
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

// passesOn reports whether one generic body instantiates a generic function that
// asserts so with a type argument built from a type parameter.
func (s *stdAssertions) passesOn(body *ast.BlockStmt, source *load.Source) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		id, isIdent := n.(*ast.Ident)
		if found || !isIdent {
			return !found
		}
		inst, instantiated := source.Info.Instances[id]
		callee, isFunc := source.Info.Uses[id].(*types.Func)
		if instantiated && isFunc && callee.Pkg() != nil &&
			slices.ContainsFunc(slices.Collect(inst.TypeArgs.Types()), func(t types.Type) bool { return len(facts.TypeParamsIn(t)) > 0 }) {
			found = s.asserts(callee, source)
		}
		return !found
	})
	return found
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
// writes, every method of every defined type the program declares and every embedded
// field a method can be promoted through, each held whatever else is live at its own
// declaration: the instantiation decides the interface, so no method set can be ruled
// out, and the file that writes the assertion, a test's included, never makes the
// retention a test's evidence.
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
			File: in.Resolve.File(member.Pos()), Site: site, Build: in.Resolve.Build(member.Pos()),
		})
	}
	return retained, nil
}

// declaredMembers is every method, generic ones included, and every embedded field
// of every defined type that is no interface a package of the target declares.
func declaredMembers(in *Program) []types.Object {
	var members []types.Object
	for _, p := range in.Facts.Packages() {
		if p.Types == nil {
			continue
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			obj, declared := scope.Lookup(name).(*types.TypeName)
			if !declared {
				continue
			}
			if named, isNamed := obj.Type().(*types.Named); isNamed && !types.IsInterface(named) {
				members = append(members, methodSetMembers(named)...)
			}
		}
	}
	return members
}

// methodSetMembers is every method one defined type declares, generic ones
// included, and every embedded field of its struct type.
func methodSetMembers(named *types.Named) []types.Object {
	var members []types.Object
	for m := range named.Methods() {
		members = append(members, m)
	}
	if st, isStruct := named.Underlying().(*types.Struct); isStruct {
		for field := range st.Fields() {
			if field.Embedded() {
				members = append(members, field)
			}
		}
	}
	return members
}
