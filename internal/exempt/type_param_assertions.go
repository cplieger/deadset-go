package exempt

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-spec/v8/vocab"
	"golang.org/x/tools/go/packages"
)

// typeParamAssertion is one assertion whose asserted type, or whose operand's type,
// is a type parameter or an interface built from one. Each instantiation decides
// what it asserts, so any type whose value reaches it may answer it with any of
// its methods.
type typeParamAssertion struct {
	pkg *types.Package // the package whose source writes it
	at  token.Pos      // in the program's own source, and NoPos for a dependency's
}

// typeParamAssertionOf is the first such assertion the program's source writes,
// one in a file that is not a test's first, and otherwise the first the source of
// a package outside the program writes, the standard library excepted: its
// generic assertions are errors.AsType and reflect.TypeAssert, which the program's
// calls of them answer here, and the rest assert no interface.
func typeParamAssertionOf(in *Program) (typeParamAssertion, bool) {
	program, found, ok := programTypeParamAssertion(in)
	if ok {
		return found, true
	}
	for _, pkg := range dependencies(program) {
		if at, ok := dependencyTypeParamAssertion(in, pkg); ok {
			return at, true
		}
	}
	return typeParamAssertion{}, false
}

// programTypeParamAssertion is the program's packages, and the first assertion to a
// type parameter their source writes, a test file's only where no other file
// writes one.
func programTypeParamAssertion(in *Program) (map[*types.Package]bool, typeParamAssertion, bool) {
	var test *typeParamAssertion
	program := make(map[*types.Package]bool)
	for _, p := range in.Facts.Program() {
		if p.Types == nil || p.TypesInfo == nil {
			continue
		}
		program[p.Types] = true
		for _, at := range packageTypeParamAssertions(in, p) {
			one := typeParamAssertion{at: at, pkg: p.Types}
			if !in.Resolve.Positions().InTestFile(at) {
				return program, one, true
			}
			if test == nil {
				test = &one
			}
		}
	}
	if test != nil {
		return program, *test, true
	}
	return program, typeParamAssertion{}, false
}

// packageTypeParamAssertions is, per file of one package of the program that writes
// an assertion to a type parameter, the position of its first.
func packageTypeParamAssertions(in *Program, p *packages.Package) []token.Pos {
	var found []token.Pos
	for _, f := range in.Facts.Files(p) {
		if at, writes := assertsTypeParam(f, p.TypesInfo); writes {
			found = append(found, at)
		}
	}
	return found
}

// dependencyTypeParamAssertion is an assertion to a type parameter in the source of
// one package outside the program that belongs to a module and declares a generic.
func dependencyTypeParamAssertion(in *Program, pkg *types.Package) (typeParamAssertion, bool) {
	if !in.sources.InModule(pkg) || !declaresGeneric(pkg) {
		return typeParamAssertion{}, false
	}
	source, read := in.sources.Read(pkg)
	if !read {
		return typeParamAssertion{}, false
	}
	for _, f := range source.Files {
		if _, found := assertsTypeParam(f, source.Info); found {
			return typeParamAssertion{pkg: pkg}, true
		}
	}
	return typeParamAssertion{}, false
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

// declaresGeneric reports whether a package declares a generic function, a method of
// a generic type, or a generic method: the only bodies an assertion to a type
// parameter can stand in.
func declaresGeneric(pkg *types.Package) bool {
	scope := pkg.Scope()
	return slices.ContainsFunc(scope.Names(), func(name string) bool {
		switch obj := scope.Lookup(name).(type) {
		case *types.Func:
			return obj.Signature().TypeParams().Len() > 0
		case *types.TypeName:
			named, isNamed := obj.Type().(*types.Named)
			return isNamed && hasGenericMethod(named)
		}
		return false
	})
}

// hasGenericMethod reports whether a defined type has a method whose body can name a
// type parameter: any method of a generic type, and a generic method.
func hasGenericMethod(named *types.Named) bool {
	for m := range named.Methods() {
		if named.TypeParams().Len() > 0 || m.Signature().TypeParams().Len() > 0 {
			return true
		}
	}
	return false
}

// assertsTypeParam is the position of the first assertion of one file whose
// asserted type or operand's type is a type parameter or an interface built from
// one: a type assertion, a type switch, errors.As and errors.AsType
// ([facts.ErrorsAsTarget]), and reflect.TypeAssert.
func assertsTypeParam(f *ast.File, info *types.Info) (token.Pos, bool) {
	at := token.NoPos
	ast.Inspect(f, func(n ast.Node) bool {
		if !at.IsValid() && opensAssertion(n, info) {
			at = n.Pos()
		}
		return !at.IsValid()
	})
	return at, at.IsValid()
}

// opensAssertion reports whether one node is an assertion whose asserted type or
// operand's type is a type parameter or an interface built from one.
func opensAssertion(n ast.Node, info *types.Info) bool {
	switch n := n.(type) {
	case *ast.TypeAssertExpr:
		return n.Type != nil && (openType(info.TypeOf(n.Type)) || openType(info.TypeOf(n.X)))
	case *ast.TypeSwitchStmt:
		return slices.ContainsFunc(caseTypes(n, info), openType)
	case *ast.CallExpr:
		if openType(facts.ErrorsAsTarget(info, n)) {
			return true
		}
		t, is := reflectInstance(info, n.Fun, reflectTypeAssert)
		return is && openType(t)
	}
	return false
}

// openType reports whether t is a type parameter or an interface built from one.
func openType(t types.Type) bool {
	return t != nil && types.IsInterface(t) && len(facts.TypeParamsIn(t)) > 0
}

// retainEveryMethod appends, for an assertion to a type parameter, every method of
// every defined type the program declares and every embedded field a method can be
// promoted through, each held whatever else is live: the instantiation decides the
// interface, so no method set the program converts can be ruled out.
func retainEveryMethod(in *Program, a typeParamAssertion, retained []Exemption) ([]Exemption, error) {
	detail := "asserts what each instantiation of a type-parameter assertion in " + a.pkg.Path() + " decides"
	for _, member := range declaredMembers(in) {
		id, inventoried := in.Resolve.Object(member)
		if !inventoried {
			continue
		}
		at := a.at
		if !at.IsValid() {
			at = member.Pos()
		}
		consumer, site, err := in.Resolve.Site(at)
		if err != nil {
			return nil, err
		}
		retained = append(retained, Exemption{
			ID: id, Class: string(vocab.InterfaceSatisfaction), Detail: detail, Consumer: consumer,
			File: in.Resolve.File(at), Site: site, Build: in.Resolve.Build(at),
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
