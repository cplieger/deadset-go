package load

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/packages"
)

// A dropped nested module whose directory holds several files declaring main is a
// set of scripts, each checked alone against the target's packages, so what each
// names resolves to the target's own declarations. A lone main of a dropped module,
// a test file and a file of a nested module of its own are no script.
func TestLoadChecksTheScriptsOfADroppedModuleEachAlone(t *testing.T) {
	stableToolchain(t)
	root := writeTree(t, map[string]string{
		"go.mod":               "module example.com/b\n\ngo 1.27.1\n",
		"b.go":                 "package b\n\nfunc ByFirst() {}\n\nfunc BySecond() {}\n\nfunc ByLone() {}\n\nfunc ByTest() {}\n\nfunc ByInner() {}\n",
		"scripts/go.mod":       "module example.com/b/scripts\n\ngo 1.27.1\n\nrequire example.com/b v0.0.0\n\nreplace example.com/b => ../\n",
		"scripts/first.go":     "package main\n\nimport \"example.com/b\"\n\nfunc main() { b.ByFirst() }\n",
		"scripts/second.go":    "package main\n\nimport \"example.com/b\"\n\nfunc main() { b.BySecond() }\n",
		"scripts/x_test.go":    "package main\n\nimport \"example.com/b\"\n\nfunc main() { b.ByTest() }\n",
		"scripts/inner/go.mod": "module example.com/b/scripts/inner\n\ngo 1.27.1\n",
		"scripts/inner/a.go":   "package main\n\nimport \"example.com/b\"\n\nfunc main() { b.ByInner() }\n",
		"scripts/inner/b.go":   "package main\n\nfunc main() {}\n",
		"lone/go.mod":          "module example.com/b/lone\n\ngo 1.27.1\n\nrequire example.com/b v0.0.0\n\nreplace example.com/b => ../\n",
		"lone/main.go":         "package main\n\nimport \"example.com/b\"\n\nfunc main() { b.ByLone(); undefined() }\n",
	})

	got, err := loadTree(t, root, ".")
	if err != nil {
		t.Fatalf("Load(a module with a nested script module) = _, %v, want no error", err)
	}
	if len(got.Dropped) < 2 {
		t.Fatalf("Load() dropped %v, want the script module and the lone module", got.Dropped)
	}
	var target *types.Package
	for _, p := range got.Packages {
		if p.PkgPath == "example.com/b" && p.Types != nil {
			target = p.Types
		}
	}
	if target == nil {
		t.Fatal("Load() holds no package example.com/b")
	}
	var named []string
	for _, program := range got.Programs {
		for _, obj := range program.Info.Uses {
			if obj.Pkg() == target && target.Scope().Lookup(obj.Name()) == obj {
				named = append(named, obj.Name())
			}
		}
	}
	slices.Sort(named)
	if want := []string{"ByFirst", "BySecond"}; !slices.Equal(named, want) {
		t.Errorf("Load() programs name %v of the target, want %v", named, want)
	}
}

// A file of package main that the ignore tag builds together with another condition,
// alone in its directory or in a nested module, and one only a later release builds,
// are programs the load neither compiles nor checks, so the load lists them as unread.
// A plain ignore-tagged tool it checks and an ordinary command it compiles are read.
func TestLoadListsTheProgramsItDoesNotRead(t *testing.T) {
	stableToolchain(t)
	root := writeTree(t, map[string]string{
		"go.mod":              "module example.com/u\n\ngo 1.27.1\n",
		"main.go":             "package main\n\nfunc main() {}\n",
		"tools/nocgo.go":      "//go:build ignore && !cgo\n\npackage main\n\nfunc main() {}\n",
		"tagged/gen.go":       "//go:build ignore && tools\n\npackage main\n\nfunc main() {}\n",
		"later/run.go":        "//go:build go1.99\n\npackage main\n\nfunc main() {}\n",
		"plain/gen.go":        "//go:build ignore\n\npackage main\n\nfunc main() {}\n",
		"nested/go.mod":       "module example.com/u/nested\n\ngo 1.27.1\n\nrequire example.com/u v0.0.0\n\nreplace example.com/u => ../\n",
		"nested/use/use.go":   "package use\n\nimport _ \"example.com/u/lib\"\n",
		"nested/tools/gen.go": "//go:build ignore && !cgo\n\npackage main\n\nfunc main() {}\n",
		"lib/lib.go":          "package lib\n",
	})
	got, err := loadTree(t, root, ".")
	if err != nil {
		t.Fatalf("Setup: load = _, %v", err)
	}
	var names []string
	for _, name := range got.UnreadPrograms {
		rel, relErr := filepath.Rel(root, name)
		if relErr != nil {
			rel = name
		}
		names = append(names, filepath.ToSlash(rel))
	}
	for _, want := range []string{"tools/nocgo.go", "tagged/gen.go", "later/run.go", "nested/tools/gen.go"} {
		if !slices.Contains(names, want) {
			t.Errorf("Load listed the unread programs %v, want %s among them", names, want)
		}
	}
	for _, unwanted := range []string{"main.go", "plain/gen.go"} {
		if slices.Contains(names, unwanted) {
			t.Errorf("Load listed the unread programs %v, want no %s: the load reads it", names, unwanted)
		}
	}
}

// A package outside the program is reread under the sizes its load checked it under,
// so a declaration that is valid only on that architecture reads whole.
func TestSourcesRereadAPackageUnderItsOwnSizes(t *testing.T) {
	stableToolchain(t)
	root := writeTree(t, map[string]string{
		"dep.go": "package dep\n\nimport \"unsafe\"\n\nvar _ [4 - unsafe.Sizeof(uintptr(0))]byte\n",
	})
	name := filepath.Join(root, "dep.go")
	sizes := types.SizesFor("gc", "386")
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, nil, 0)
	if err != nil {
		t.Fatalf("Setup: parse: %v", err)
	}
	checked, err := (&types.Config{Sizes: sizes, Importer: importer{pkg: &packages.Package{}}}).Check("example.com/dep", fset, []*ast.File{f}, nil)
	if err != nil {
		t.Fatalf("Setup: check under 386 sizes: %v", err)
	}
	p := &packages.Package{PkgPath: "example.com/dep", Name: "dep", CompiledGoFiles: []string{name}, Types: checked, TypesSizes: sizes}
	source, read := (&Result{Packages: []*packages.Package{p}}).Sources().Read(checked)
	if !read || !source.Complete {
		t.Errorf("Sources().Read(dep checked under 386 sizes) = read %t, complete %t; want both true", read, read && source.Complete)
	}
}
