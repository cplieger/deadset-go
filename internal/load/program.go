package load

import (
	"context"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/deadset-go/v2/internal/buildconstraint"
	"github.com/cplieger/deadset-go/v2/internal/scope"
	"golang.org/x/tools/go/packages"
)

// mainFunction is the name of the function a program starts at.
const mainFunction = "main"

// programFile is one file of the target that its build constraint keeps out of the
// configuration unless the ignore tag is set, and that declares package main: a
// program of its own, run with go run, that no package of the target compiles.
//
// Info is what checking the file alone against the configuration's packages
// recorded, so every declaration of the target the file names resolves to the
// object the target's own packages declare. The check may have reported errors,
// and what it resolved is recorded all the same.
type programFile struct {
	Info *types.Info

	// File is the program's syntax, and Package what checking it declared, whose
	// imports are the packages the program builds with.
	File    *ast.File
	Package *types.Package

	// Imports is the path of every package the file imports, a blank or dot import's
	// included, whose initialization runs whenever the program does.
	Imports []string

	// Whole reports that the check resolved every import and reported no error.
	Whole bool
}

// checkPrograms finds and checks every program of one unit's packages under
// configuration c, a tool alone in a directory no package of the unit lists
// included ([Topology.toolPaths]), in the order of their paths, and returns the
// packages it loaded on demand too.
func checkPrograms(ctx context.Context, top *Topology, fset *token.FileSet, from unitDir, pkgs []*packages.Package, c *Configuration) ([]programFile, []*packages.Package) {
	paths := slices.Concat(programPaths(pkgs, c), top.toolPaths(from.dir, treeAt(from.dir), pkgs, c))
	slices.SortFunc(paths, scope.Order)
	return checkProgramFiles(ctx, fset, top.root, from, pkgs, c, paths)
}

// toolPaths lists every Go file below the module root dir, in no nested module and
// no directory tree skips, other than a test file, that configuration c builds only
// once the ignore tag is set and that declares a function main in package main, in a
// directory holding no file of a package pkgs list: a tool such as tools/gen.go run
// with go run, which no listing reports as an ignored file. Each is named as the run
// names it ([scope.Root.Name]).
func (top *Topology) toolPaths(dir string, tree ModuleTree, pkgs []*packages.Package, c *Configuration) []string {
	listed := make(map[string]bool)
	for _, p := range pkgs {
		for _, file := range slices.Concat(p.GoFiles, p.CompiledGoFiles, p.IgnoredFiles, p.OtherFiles) {
			listed[filepath.Dir(file)] = true
		}
	}
	without := cgoEnabledContext(c)
	with := cgoEnabledContext(c)
	with.BuildTags = append(with.BuildTags, buildconstraint.IgnoreTag)
	enters := func(dir string) bool { return !tree.Skips(dir) && !IsModuleRoot(dir) }
	var paths []string
	// The visit returns no error, so neither does the walk.
	_ = top.Walk(dir, enters, func(path string, kind Kind) error {
		if kind != File || filepath.Ext(path) != goFileExt || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		named := top.root.Name(path)
		if !listed[filepath.Dir(named)] && !listed[filepath.Dir(path)] && onlyWith(&without, &with, path) && declaresMain(path) {
			paths = append(paths, named)
		}
		return nil
	})
	return paths
}

// checkScripts checks, each alone against the packages pkgs loaded, every script of
// the dropped module rooted at from's directory: a file run with go run on its own,
// which no build of its package compiles because a sibling file declares main as
// well. A package a script imports that pkgs do not hold is loaded from there, so the
// script's own module file decides it, unless from is offline.
func checkScripts(ctx context.Context, top *Topology, fset *token.FileSet, from unitDir, pkgs []*packages.Package, c *Configuration) ([]programFile, []*packages.Package) {
	return checkProgramFiles(ctx, fset, top.root, from, pkgs, c, top.scriptPaths(from.dir, treeAt(from.dir), c))
}

// scriptPaths lists, sorted, every Go file below the module root dir, in no nested
// module and no directory tree skips, other than a test file, that configuration c
// builds with or without the ignore tag and that declares a function main with no
// receiver in package main, where another such file shares its directory, each by
// the name the run gives it ([scope.Root.Name]).
func (top *Topology) scriptPaths(dir string, tree ModuleTree, c *Configuration) []string {
	without := cgoEnabledContext(c)
	with := cgoEnabledContext(c)
	with.BuildTags = append(with.BuildTags, buildconstraint.IgnoreTag)
	byDir := make(map[string][]string)
	enters := func(dir string) bool { return !tree.Skips(dir) && !IsModuleRoot(dir) }
	// The visit returns no error, so neither does the walk.
	_ = top.Walk(dir, enters, func(path string, kind Kind) error {
		if kind == File && isScript(&without, &with, path) {
			parent := filepath.Dir(path)
			byDir[parent] = append(byDir[parent], top.root.Name(path))
		}
		return nil
	})
	var paths []string
	for _, held := range byDir {
		if len(held) > 1 {
			paths = append(paths, held...)
		}
	}
	slices.SortFunc(paths, scope.Order)
	return paths
}

// isScript reports whether the file at path is a Go file other than a test file that
// the context without or the context with builds and that declares main.
func isScript(without, with *build.Context, path string) bool {
	if filepath.Ext(path) != goFileExt || strings.HasSuffix(path, "_test.go") {
		return false
	}
	parent, name := filepath.Split(path)
	built, err := without.MatchFile(parent, name)
	if err == nil && !built {
		built, err = with.MatchFile(parent, name)
	}
	return err == nil && built && declaresMain(path)
}

// declaresMain reports whether the file at path declares package main and a function
// main with no receiver.
func declaresMain(path string) bool {
	src, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	f, err := scope.ParseText(src, parser.SkipObjectResolution)
	if err != nil || f.Name.Name != mainPackageName {
		return false
	}
	return slices.ContainsFunc(f.Decls, func(decl ast.Decl) bool {
		fn, ok := decl.(*ast.FuncDecl)
		return ok && fn.Recv == nil && fn.Name.Name == mainFunction
	})
}

// checkProgramFiles checks each file of paths, each named as names names it, that
// declares package main alone under configuration c, against pkgs and what loads
// from from.
func checkProgramFiles(ctx context.Context, fset *token.FileSet, names scope.Root, from unitDir, pkgs []*packages.Package, c *Configuration, paths []string) ([]programFile, []*packages.Package) {
	if len(paths) == 0 {
		return nil, nil
	}
	imports := newCgoImporter(ctx, fset, names, from, c, pkgs)
	sizes := types.SizesFor(buildconstraint.Compiler, c.Arch)
	version := mainModuleVersion(pkgs)
	held := make([]programFile, 0, len(paths))
	for _, path := range paths {
		f, err := names.Parse(fset, path, nil, parser.SkipObjectResolution)
		if err != nil || f.Name.Name != mainPackageName {
			continue
		}
		info := &types.Info{
			Types:      make(map[ast.Expr]types.TypeAndValue),
			Defs:       make(map[*ast.Ident]types.Object),
			Uses:       make(map[*ast.Ident]types.Object),
			Instances:  make(map[*ast.Ident]types.Instance),
			Selections: make(map[*ast.SelectorExpr]*types.Selection),
		}
		whole := true
		conf := &types.Config{GoVersion: version, Importer: imports, Sizes: sizes, Error: func(error) { whole = false }}
		// The errors are dropped by the Error function above: a program the
		// configuration cannot fully check still names what it resolved.
		checked, _ := conf.Check(mainPackageName, fset, []*ast.File{f}, info)
		var imported []string
		for _, spec := range f.Imports {
			if path, err := strconv.Unquote(spec.Path.Value); err == nil {
				imported = append(imported, path)
			}
		}
		held = append(held, programFile{Info: info, File: f, Package: checked, Imports: imported, Whole: whole})
	}
	return held, imports.loaded
}

// programPaths lists, sorted, every Go file a main-module package ignores that
// configuration c builds once the ignore tag is set and does not build without
// it. Both answers are read with cgo enabled, so a file ignored for importing "C"
// alone is no program.
func programPaths(pkgs []*packages.Package, c *Configuration) []string {
	without := cgoEnabledContext(c)
	with := cgoEnabledContext(c)
	with.BuildTags = append(with.BuildTags, buildconstraint.IgnoreTag)
	seen := make(map[string]bool)
	var paths []string
	for _, p := range pkgs {
		if p.Module == nil || !p.Module.Main {
			continue
		}
		for _, path := range p.IgnoredFiles {
			if seen[path] || filepath.Ext(path) != goFileExt {
				continue
			}
			seen[path] = true
			if onlyWith(&without, &with, path) {
				paths = append(paths, path)
			}
		}
	}
	slices.SortFunc(paths, scope.Order)
	return paths
}

// onlyWith reports whether the context with builds the file at path and the
// context without does not.
func onlyWith(without, with *build.Context, path string) bool {
	dir, name := filepath.Split(path)
	if built, err := without.MatchFile(dir, name); err != nil || built {
		return false
	}
	run, err := with.MatchFile(dir, name)
	return err == nil && run
}

// mainModuleVersion is the language version the load checked the main module's
// packages under.
func mainModuleVersion(pkgs []*packages.Package) string {
	for _, p := range pkgs {
		if p.Module != nil && p.Module.Main && p.Types != nil {
			return p.Types.GoVersion()
		}
	}
	return ""
}

// namedPrograms checks every file of package main below a unit of r that no package
// the load holds compiles and no program check read ([loader.namedFiles]). A file
// that declares a function main in a unit's own module is checked alone against the
// packages the load holds and what loads from the unit's directory, as go run builds
// a file it names whatever its build constraint, and one that checks whole is one of
// r's programs. Every other such file is listed in r.UnreadPrograms, sorted: one whose
// check fails, an import left unresolved or a type error; one of a module the run
// read no build list of, a nested module's or a dropped one's; and one with no main,
// part of a package no configuration the run reads compiles. Each is a program a
// person can run whose code the run could not read. A file of a module other than a
// unit's is never checked against the unit's packages: its own build list decides
// what it imports, and checking it against the target's would resolve an import go
// run refuses there.
func (l *loader) namedPrograms(r *Result) {
	units := make(map[string]unitDir)
	for i := range l.top.Units {
		unit := &l.top.Units[i]
		units[unit.Dir] = unitDir{dir: unit.Dir, workspace: unit.Workspace, toolchain: l.toolchain}
	}
	byUnit := make(map[string][]string)
	for _, file := range l.namedFiles(r) {
		if _, own := units[file.module]; own && file.runnable {
			byUnit[file.module] = append(byUnit[file.module], file.name)
		} else {
			r.UnreadPrograms = append(r.UnreadPrograms, file.name)
		}
	}
	known := slices.Concat(r.Packages, l.loaded)
	for _, dir := range slices.Sorted(maps.Keys(byUnit)) {
		l.checkNamed(r, units[dir], known, byUnit[dir])
	}
	slices.SortFunc(r.UnreadPrograms, scope.Order)
}

// checkNamed checks each file of paths alone against known and what loads from
// from, adding to r's programs each that checks whole and to r.UnreadPrograms every
// other.
func (l *loader) checkNamed(r *Result, from unitDir, known []*packages.Package, paths []string) {
	programs, loaded := checkProgramFiles(l.ctx, r.Fset, l.top.root, from, known, l.c, paths)
	l.loaded = append(l.loaded, loaded...)
	whole := make(map[string]bool)
	for _, program := range programs {
		if program.Whole {
			r.Programs = append(r.Programs, program)
			whole[filepath.Clean(r.Fset.Position(program.File.Package).Filename)] = true
		}
	}
	for _, path := range paths {
		if !whole[path] {
			r.UnreadPrograms = append(r.UnreadPrograms, path)
		}
	}
}

// namedFile is one file of package main no load read, by the name the run gives it,
// the root of the nearest module holding it, and whether it declares a function main
// go run can start it at.
type namedFile struct {
	name     string
	module   string
	runnable bool
}

// namedFiles lists every Go file below a unit of r, nested modules included and no
// directory its nearest module's tree skips, other than a test file, that declares
// package main and that no package the load holds compiles and no program check
// read, whatever its build constraint: a tool such as tools/gen.go under
// //go:build ignore && !cgo, or a command under a tag combination no derived
// configuration sets.
func (l *loader) namedFiles(r *Result) []namedFile {
	read := loadedFiles(r, l.loaded)
	enters := nearestTreeEnters()
	seen := make(map[string]bool)
	var found []namedFile
	for _, unit := range r.Units {
		// The visit returns no error, so neither does the walk.
		_ = l.top.Walk(unit.Dir, enters, func(path string, kind Kind) error {
			named := filepath.Clean(l.top.root.Name(path))
			if kind != File || seen[named] || read[named] || read[filepath.Clean(path)] {
				return nil
			}
			seen[named] = true
			if declaresPackageMain(path) {
				found = append(found, namedFile{name: named, module: nearestModule(filepath.Dir(path)), runnable: declaresMain(path)})
			}
			return nil
		})
	}
	return found
}

// loadedFiles is every file a package r or loaded holds compiles, a referencing
// consumer's included, and every program r checked.
func loadedFiles(r *Result, loaded []*packages.Package) map[string]bool {
	read := make(map[string]bool)
	all := slices.Concat(r.Packages, loaded)
	for _, c := range r.Referencing() {
		all = append(all, c.Packages...)
	}
	packages.Visit(all, nil, func(p *packages.Package) {
		for _, file := range slices.Concat(p.GoFiles, p.CompiledGoFiles) {
			read[filepath.Clean(file)] = true
		}
	})
	for _, program := range r.Programs {
		if program.File != nil {
			read[filepath.Clean(r.Fset.Position(program.File.Package).Filename)] = true
		}
	}
	return read
}

// nearestTreeEnters is a walk's directory filter that enters a directory unless the
// tree of its nearest module skips it, a module root entered unless its name is one a
// module tree always leaves out.
func nearestTreeEnters() func(string) bool {
	trees := make(map[string]ModuleTree)
	return func(dir string) bool {
		if IsModuleRoot(dir) {
			return !leavesOut(filepath.Base(dir))
		}
		tree, held := trees[dir]
		if !held {
			tree = treeAt(dir)
			trees[dir] = tree
		}
		return !tree.Skips(dir)
	}
}

// nearestModule is the directory of the module file nearest above dir, dir included,
// and dir itself where none is.
func nearestModule(dir string) string {
	for at := dir; ; at = filepath.Dir(at) {
		if IsModuleRoot(at) {
			return at
		}
		if filepath.Dir(at) == at {
			return dir
		}
	}
}

// declaresPackageMain reports whether the file at path is a Go file other than a
// test file that declares package main.
func declaresPackageMain(path string) bool {
	if filepath.Ext(path) != goFileExt || strings.HasSuffix(path, "_test.go") {
		return false
	}
	src, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	f, err := scope.ParseText(src, parser.PackageClauseOnly)
	return err == nil && f.Name.Name == mainPackageName
}
