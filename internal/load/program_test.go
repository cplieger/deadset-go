package load

import (
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/scope"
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

// A file of package main that no load compiles, under the ignore tag with another
// condition, alone in its directory or in a nested module, only under a later
// release, or under a tag combination no configuration sets, is checked on its own as
// go run builds it by name: one that checks whole is a program of the load, and one
// whose check fails, a later release's file under this toolchain included, is listed
// as unread. A plain ignore-tagged tool and an ordinary
// command are read as before.
func TestLoadChecksTheProgramsNoConfigurationCompiles(t *testing.T) {
	stableToolchain(t)
	root := writeTree(t, map[string]string{
		"go.mod":              "module example.com/u\n\ngo 1.27.1\n",
		"main.go":             "package main\n\nfunc main() {}\n",
		"tools/nocgo.go":      "//go:build ignore && !cgo\n\npackage main\n\nfunc main() {}\n",
		"tagged/gen.go":       "//go:build ignore && tools\n\npackage main\n\nfunc main() {}\n",
		"later/run.go":        "//go:build go1.99\n\npackage main\n\nfunc main() {}\n",
		"plain/gen.go":        "//go:build ignore\n\npackage main\n\nfunc main() {}\n",
		"combo/run.go":        "//go:build linux && arm64 && foo\n\npackage main\n\nimport \"example.com/u/lib\"\n\nfunc main() { lib.Use() }\n",
		"broken/run.go":       "//go:build linux && arm64 && foo\n\npackage main\n\nfunc main() { var n int = \"n\"; _ = n }\n",
		"nested/go.mod":       "module example.com/u/nested\n\ngo 1.27.1\n\nrequire example.com/u v0.0.0\n\nreplace example.com/u => ../\n\nignore ./old\n",
		"nested/use/use.go":   "package use\n\nimport _ \"example.com/u/lib\"\n",
		"nested/tools/gen.go": "//go:build ignore && !cgo\n\npackage main\n\nfunc main() { undefined() }\n",
		"nested/old/gen.go":   "//go:build ignore && !cgo\n\npackage main\n\nfunc main() { undefined() }\n",
		"lib/lib.go":          "package lib\n\nfunc Use() {}\n",
		"lib/plan9.go":        "//go:build plan9\n\npackage lib\n\nfunc Plan9() {}\n",
		"lib/_draft.go":       "package main\n\nfunc main() { undefined() }\n",
		"lib/.hidden.go":      "package main\n\nfunc main() { undefined() }\n",
		"missing/gen.go":      "//go:build ignore\n\npackage main\n\nimport _ \"example.com/absent\"\n\nfunc main() {}\n",
	})
	got, err := loadTree(t, root, ".")
	if err != nil {
		t.Fatalf("Setup: load = _, %v", err)
	}
	relative := func(name string) string {
		rel, relErr := filepath.Rel(root, name)
		if relErr != nil {
			rel = name
		}
		return filepath.ToSlash(rel)
	}
	var unread, programs []string
	for _, name := range got.UnreadPrograms {
		unread = append(unread, relative(name))
	}
	for _, program := range got.Programs {
		programs = append(programs, relative(got.Fset.Position(program.File.Package).Filename))
	}
	for _, want := range []string{"tools/nocgo.go", "tagged/gen.go", "combo/run.go"} {
		if !slices.Contains(programs, want) || slices.Contains(unread, want) {
			t.Errorf("Load checked the programs %v and listed %v as unread, want %s among the programs alone", programs, unread, want)
		}
	}
	if !slices.ContainsFunc(got.Programs, func(p programFile) bool { return p.Whole && slices.Contains(p.Imports, "example.com/u/lib") }) {
		t.Errorf("Load checked the programs %v, want combo/run.go checked whole against the target's lib", programs)
	}
	for _, want := range []string{"broken/run.go", "later/run.go", "nested/tools/gen.go", "missing/gen.go", "lib/plan9.go"} {
		if !slices.Contains(unread, want) {
			t.Errorf("Load listed the unread programs %v, want %s among them: no configuration compiles it or its check fails", unread, want)
		}
	}
	for _, unwanted := range []string{"main.go", "plain/gen.go", "nested/old/gen.go", "lib/_draft.go", "lib/.hidden.go", "lib/lib.go"} {
		if slices.Contains(unread, unwanted) {
			t.Errorf("Load listed the unread programs %v, want no %s: the load reads it or its module ignores it", unread, unwanted)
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

// A file one configuration of the matrix compiles is read by the run, though another
// configuration's load lists it, so a command's Windows helper leaves nothing unread
// under a Linux and Windows matrix.
func TestAllReadsAFileAnyConfigurationCompiles(t *testing.T) {
	stableToolchain(t)
	root := writeTree(t, map[string]string{
		"go.mod":                    "module example.com/w\n\ngo 1.27.1\n",
		"cmd/app/main.go":           "package main\n\nfunc main() { helper() }\n",
		"cmd/app/helper_windows.go": "package main\n\nfunc helper() {}\n",
		"cmd/app/helper_other.go":   "//go:build !windows\n\npackage main\n\nfunc helper() {}\n",
		"cmd/app/only_plan9.go":     "//go:build plan9\n\npackage main\n\nfunc plan9() {}\n",
	})
	doc, err := scope.ForDir(root)
	if err != nil {
		t.Fatalf("Setup: scope.ForDir = _, %v", err)
	}
	m := NewMatrix(discovered(t, doc))
	if _, _, err := m.All(t.Context(), matrix(), func(*Result) error { return nil }); err != nil {
		t.Fatalf("All(a Linux and Windows matrix) = _, _, %v, want no error", err)
	}
	var unread []string
	for _, name := range m.UnreadPrograms() {
		rel, relErr := filepath.Rel(root, name)
		if relErr != nil {
			rel = name
		}
		unread = append(unread, filepath.ToSlash(rel))
	}
	if want := []string{"cmd/app/only_plan9.go"}; !slices.Equal(unread, want) {
		t.Errorf("All left %v unread, want %v: Windows compiles helper_windows.go and no configuration only_plan9.go", unread, want)
	}
}
