package exempt

import (
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
)

// The interface stores never call a value unknown when a place they do not follow
// may hold it: a value received from a channel, recovered, written through a
// pointer or returned by a function literal another call reaches stays open, and
// reflection on an open value reads every type. Each row is one program shape and
// the members the class must hold at full confidence; a row's unheld members are
// ones the class must not hold, each a field nothing reads.
func TestEncodingReflectionHoldsWhatAnUnfollowedPlaceMayStore(t *testing.T) {
	t.Parallel()
	const module = "example.com/sg"
	for _, test := range []struct {
		shape  string
		held   []string
		unheld []string
	}{
		{shape: "open-receive-literal", held: []string{"live.mark"}},
		{shape: "open-receive-local", held: []string{"live.mark"}},
		{shape: "open-receive-declared", held: []string{"live.mark"}},
		{shape: "open-select-receive", held: []string{"live.mark"}},
		{shape: "open-receive-ok", held: []string{"live.mark"}},
		{shape: "open-address", held: []string{"live.mark"}},
		{shape: "open-field-alias", held: []string{"live.mark"}},
		{shape: "spelled-alike", held: []string{"alternate.Body.ID", "wire.Body.ID"}},
		{shape: "interface-method-result", held: []string{"row.ID"}},
		{shape: "literal-argument", held: []string{"row.ID"}},
		{shape: "literal-table", held: []string{"credential.Bearer", "credential.Cookie", "object.Code", "object.ID"}},
		{shape: "compared-fields", held: []string{"holdings.keys", "holdings.sessions"}},
		{shape: "receive-through-literal", held: []string{"row.ID"}},
		{shape: "recovered", held: []string{"row.ID"}},
		{shape: "exact-callee-open-argument", held: []string{"row.ID"}},
		{shape: "ranged-function", held: []string{"row.ID"}},
		{shape: "captured-function", held: []string{"row.ID"}},
		{shape: "discarded-literal", held: []string{"row.ID"}},
		{shape: "tuple-container", held: []string{"row.ID"}},
		{shape: "pointer-receiver-write", held: []string{"row.ID"}},
		{shape: "struct-transfer", held: []string{"row.ID"}},
		{shape: "abstract-method-value", held: []string{"row.ID"}},
		{shape: "parenthesized-literal", held: []string{"row.ID"}},
		{shape: "literal-parameter-assigned", held: []string{"row.ID"}},
		{shape: "imported-interface-method", held: []string{"row.ID"}},
		{shape: "spelled-alike-addressing", held: []string{"row.ID"}},
		{shape: "ranged-parameter", held: []string{"live.mark"}},
		{shape: "literal-tuple-argument", held: []string{"row.ID"}},
		{shape: "generic-implementation", held: []string{"row.ID"}},
		{shape: "recovered-panic", held: []string{"row.ID"}},
		{shape: "ranged-handle-parameter", held: []string{"row.Mark"}},
		{shape: "assigned-parameter", held: []string{"live.mark"}},
		{shape: "instances-spelled-alike", held: []string{"/p#row.ID"}},
		{shape: "variadic-tuple-argument", held: []string{"row.ID"}},
		{shape: "generic-promoted-method", held: []string{"row.ID"}},
		{shape: "panic-append", held: []string{"row.ID"}},
		{shape: "unrelated-literal", unheld: []string{"row.ID"}},
		// A zero check anywhere keeps the layout of every type a handle describes,
		// so the field nothing reads is held too: the price of a program-wide row.
		{shape: "zero-check", held: []string{"row.ID", "row.spare"}},
		{shape: "received-handle", held: []string{"row.Mark"}},
		{shape: "escaped-variadic-tuple", held: []string{"live.mark"}},
		{shape: "escaped-method-value", held: []string{"live.mark"}},
		{shape: "retyped-pointer", held: []string{"live.mark"}},
		{shape: "retyped-pointer-named-result", held: []string{"live.mark"}},
		{shape: "sliced-capture", held: []string{"live.mark"}},
		{shape: "generic-receive", held: []string{"live.mark"}},
		{shape: "map-key", held: []string{"live.mark"}},
		// Every caller of the function is read, so the parameter holds only what
		// they and its own assignment store.
		{shape: "direct-parameter", held: []string{"live.mark"}, unheld: []string{"spare.mark"}},
		// Every call fills a variadic parameter: an element, a slice spread, or the
		// results of a call.
		{shape: "variadic-element", held: []string{"live.mark"}},
		{shape: "variadic-spread", held: []string{"live.mark"}},
		{shape: "variadic-tuple", held: []string{"live.mark"}},
	} {
		t.Run(test.shape, func(t *testing.T) {
			t.Parallel()
			archive := "encoding-reflection-store-" + test.shape + ".txtar"
			in := inputOf(t, archive, Options{})
			in.Mode = facts.Mode{Production: true}
			found, err := EncodingReflectionDetector(in)
			if err != nil {
				t.Fatalf("EncodingReflectionDetector(%s) error: %v", archive, err)
			}
			refOf := make(map[inventory.SymbolID]string, len(in.Symbols))
			for i := range in.Symbols {
				refOf[in.Symbols[i].ID] = in.Symbols[i].Ref
			}
			held, possible := splitByConfidence(found, refOf)
			for _, member := range test.held {
				if ref := refIn(module, member); !slices.Contains(held, ref) {
					t.Errorf("EncodingReflectionDetector(%s) did not hold %s at full confidence; held %v, possible %v",
						archive, ref, held, possible)
				}
			}
			for _, member := range test.unheld {
				if ref := refIn(module, member); slices.Contains(held, ref) || slices.Contains(possible, ref) {
					t.Errorf("EncodingReflectionDetector(%s) held %s, which nothing reads; held %v, possible %v",
						archive, ref, held, possible)
				}
			}
		})
	}
}

// refIn spells the reference of one member of the fixture module: a type's member
// in the root package, or, written "/path#type.member", one in a package below it.
func refIn(module, member string) string {
	if strings.HasPrefix(member, "/") {
		return "go://" + module + member
	}
	return "go://" + module + "#" + member
}

// The walk decides every kind of statement and expression go/ast declares: each is
// a case of [storeWalk.statement] or [storeWalk.source], so a kind a newer Go adds
// fails here until someone decides what it stores, rather than falling silently to
// the default.
func TestStoreWalkDecidesEveryKind(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "interface_stores.go", nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("Setup: parse interface_stores.go: %v", err)
	}
	pkg, err := importer.ForCompiler(fset, "source", nil).Import("go/ast")
	if err != nil {
		t.Fatalf("Setup: import go/ast: %v", err)
	}
	for kind, decider := range map[string]string{"Stmt": "statement", "Expr": "source"} {
		decided := decidedKinds(file, decider)
		iface, _ := pkg.Scope().Lookup(kind).Type().Underlying().(*types.Interface)
		for _, name := range pkg.Scope().Names() {
			typeName, isType := pkg.Scope().Lookup(name).(*types.TypeName)
			if !isType || !typeName.Exported() || types.IsInterface(typeName.Type()) {
				continue
			}
			if types.Implements(types.NewPointer(typeName.Type()), iface) && !decided[name] {
				t.Errorf("storeWalk.%s has no case for *ast.%s, an ast.%s", decider, name, kind)
			}
		}
	}
}

// decidedKinds is the name of every go/ast type a case of the type switch in the
// method name of storeWalk lists.
func decidedKinds(file *ast.File, name string) map[string]bool {
	found := make(map[string]bool)
	for _, decl := range file.Decls {
		fd, isFunc := decl.(*ast.FuncDecl)
		if !isFunc || fd.Name.Name != name || fd.Recv == nil {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			if clause, isCase := n.(*ast.CaseClause); isCase {
				for _, listed := range clause.List {
					if star, isStar := listed.(*ast.StarExpr); isStar {
						if sel, isSelector := star.X.(*ast.SelectorExpr); isSelector {
							found[sel.Sel.Name] = true
						}
					}
				}
			}
			return true
		})
	}
	return found
}
