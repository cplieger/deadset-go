package roots

import (
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-go/v2/internal/scope"
	"golang.org/x/tools/go/packages"
)

// TestSupportRule names the classification of a file as test-support code, which
// no file-name pattern makes.
const TestSupportRule = "test-support"

// testPackageSuffix ends the import path of an external test package, which
// nothing imports.
const testPackageSuffix = "_test"

// The users a package's import or reference is written in, beside the packages of
// the target: a test file, and a consumer's file that is not a test file. Neither
// names a package. A test file is one user whoever owns it, so whether a test file
// of another package uses a package is recorded beside the users ([usersOf]).
var (
	testUser    = load.PackageID{}
	outsideUser = load.PackageID{Path: " consumer"}
)

// TestClasses is a classification of the target's packages only tests reach:
// Support carries test evidence and is test code, Reached does not and stays
// production code. OwnTests is every member of Reached of an application whose
// only users are its own test files, the test files the loader lists in its test
// variant or its external test package in its directory, under a load that read
// every module and command that may import it ([confidence.21]); it stays in
// Reached. Loaded is every package the classification read.
type TestClasses struct {
	Support  map[load.PackageID]bool
	Reached  map[load.PackageID]bool
	OwnTests map[load.PackageID]bool
	Loaded   map[load.PackageID]bool

	vetoed bool // whether the configuration's coverage or target withholds OwnTests
}

// MatrixTests is the matrix's classification of per, one per configuration, which
// is the one every stage after the classification reads. A package is in Support
// where every configuration that loads it classified it so, and in Reached where
// every such configuration classified it either way and not every one Support: a
// production import under one configuration makes the package production code,
// whatever a configuration that compiles none of its importers says. A package is
// in OwnTests where it is in Reached and every configuration that loads it
// classified it so, and no configuration withheld OwnTests.
func MatrixTests(per []TestClasses) TestClasses {
	matrix := TestClasses{Loaded: make(map[load.PackageID]bool)}
	for _, one := range per {
		maps.Copy(matrix.Loaded, one.Loaded)
	}
	everywhere := func(classified func(one TestClasses, key load.PackageID) bool) map[load.PackageID]bool {
		held := make(map[load.PackageID]bool)
		for key := range matrix.Loaded {
			vetoed := slices.ContainsFunc(per, func(one TestClasses) bool { return one.Loaded[key] && !classified(one, key) })
			if !vetoed {
				held[key] = true
			}
		}
		return held
	}
	matrix.Support = everywhere(func(one TestClasses, key load.PackageID) bool { return one.Support[key] })
	matrix.Reached = everywhere(func(one TestClasses, key load.PackageID) bool { return one.Support[key] || one.Reached[key] })
	maps.DeleteFunc(matrix.Reached, func(key load.PackageID, _ bool) bool { return matrix.Support[key] })
	matrix.OwnTests = everywhere(func(one TestClasses, key load.PackageID) bool { return one.OwnTests[key] })
	vetoed := slices.ContainsFunc(per, func(one TestClasses) bool { return one.vetoed })
	maps.DeleteFunc(matrix.OwnTests, func(key load.PackageID, _ bool) bool { return vetoed || !matrix.Reached[key] })
	return matrix
}

// ClassifyTestSupport classifies the target's packages. Support is the largest set
// of non-main, non-test, unrooted packages carrying test evidence that only test
// files and members import or reference by resolved name, so an interface call
// references no implementation. Init functions, blank declarations and tests are no
// root; a library's package qualifies only under an internal tree. Reached is the
// same largest set with no evidence needed, less Support, and OwnTests the members
// of Reached whose one user is test code of their own ([ownTests]).
func ClassifyTestSupport(r *load.Result, symbols []inventory.Symbol, roots []Root, library bool) TestClasses {
	reached := make(map[load.PackageID]bool)
	evidenced := make(map[load.PackageID]bool)
	loaded := make(map[load.PackageID]bool)
	for _, p := range r.Packages {
		loaded[r.ID(p)] = true
		if p.Module != nil && p.Module.Main && supportCandidate(p, library) {
			reached[r.ID(p)] = true
			evidenced[r.ID(p)] = carriesTestEvidence(p)
		}
	}
	for key := range rootedPackages(symbols, roots) {
		delete(reached, key)
	}
	candidates := maps.Clone(reached)
	maps.DeleteFunc(candidates, func(key load.PackageID, _ bool) bool { return !evidenced[key] })
	users, foreign := usersOf(r, reached)
	classes := TestClasses{Support: largestSupport(candidates, users), Reached: largestSupport(reached, users), Loaded: loaded}
	maps.DeleteFunc(classes.Reached, func(key load.PackageID, _ bool) bool { return classes.Support[key] })
	classes.vetoed = library || incomplete(r)
	if !classes.vetoed {
		classes.OwnTests = ownTests(r, classes.Reached, users, foreign)
	}
	return classes
}

// ownTests is every member of reached whose one user is test code and whose every
// test file user is one of its own test files, unless a module of the load other
// than its own may import it through the internal tree it is under.
func ownTests(r *load.Result, reached map[load.PackageID]bool, users map[load.PackageID]map[load.PackageID]bool, foreign map[load.PackageID]bool) map[load.PackageID]bool {
	own := make(map[load.PackageID]bool)
	modules := modulesOf(r)
	for key := range reached {
		if len(users[key]) == 1 && users[key][testUser] && !foreign[key] && !importableElsewhere(key.Path, modules) {
			own[key] = true
		}
	}
	return own
}

// incomplete reports whether code one configuration does not read may import its
// packages: a module, nested module or reader that did not load, a command left
// unread, a hidden or unreadable source, a compiled package no stage reads, or a
// unit a dropped module or an unread path may build against.
func incomplete(r *load.Result) bool {
	return len(r.Dropped) > 0 || len(r.Unlisted) > 0 || len(r.Hidden) > 0 || len(r.Obscured) > 0 || len(r.LeftOut) > 0 ||
		slices.ContainsFunc(r.Units, func(unit load.Unit) bool { return unit.UnanalysedConsumer })
}

// modulesOf is the module path of every unit, nested module and consumer the
// configuration loaded.
func modulesOf(r *load.Result) []string {
	modules := make([]string, 0, len(r.Units)+len(r.Nested)+len(r.Consumers))
	for i := range r.Units {
		modules = append(modules, r.Units[i].Path)
	}
	for _, consumer := range slices.Concat(r.Nested, r.Consumers) {
		modules = append(modules, consumer.ID)
	}
	return modules
}

// importableElsewhere reports whether a module of modules other than the one
// declaring the package at pkgPath sits under the parent of the package's
// internal tree, so its code may import the package.
func importableElsewhere(pkgPath string, modules []string) bool {
	elements := strings.Split(pkgPath, "/")
	at := slices.Index(elements, internalElement)
	if at < 0 {
		return false
	}
	parent := strings.Join(elements[:at], "/")
	declaring := ""
	for _, module := range modules {
		if _, below := scope.UnderName(module, pkgPath); below && len(module) > len(declaring) {
			declaring = module
		}
	}
	return slices.ContainsFunc(modules, func(module string) bool {
		if module == "" || module == declaring {
			return false
		}
		_, below := scope.UnderName(parent, module)
		return below || module == parent
	})
}

// supportCandidate reports whether one package of the main module could be test
// support: a non-main, non-test package, under an internal tree for a library.
func supportCandidate(p *packages.Package, library bool) bool {
	return p.ForTest == "" && p.Name != mainPackage && !strings.HasSuffix(p.PkgPath, testPackageSuffix) &&
		(!library || slices.Contains(strings.Split(p.PkgPath, "/"), internalElement))
}

// testLibraries are the module paths of the assertion, runner and comparison
// libraries whose import is test evidence as the testing package's is; a package
// below one of them counts too.
var testLibraries = [...]string{
	"github.com/google/go-cmp",
	"github.com/onsi/ginkgo",
	"github.com/onsi/gomega",
	"github.com/stretchr/testify",
	"gotest.tools",
}

// carriesTestEvidence reports whether one package's files other than its test files
// import the testing package or a package of a test library. A package only tests
// reach that carries no such evidence is production code a test happens to use.
func carriesTestEvidence(p *packages.Package) bool {
	for imported := range p.Imports {
		if imported == testingPath || slices.ContainsFunc(testLibraries[:], func(library string) bool {
			_, below := scope.UnderName(library, imported)
			return below
		}) {
			return true
		}
	}
	return false
}

// rootedPackages is the key of every package that declares a root of a kind
// that keeps a package out of test-support code.
func rootedPackages(symbols []inventory.Symbol, roots []Root) map[load.PackageID]bool {
	pkgOf := make(map[inventory.SymbolID]load.PackageID, len(symbols))
	for i := range symbols {
		pkgOf[symbols[i].ID] = symbols[i].Package
	}
	rooted := make(map[load.PackageID]bool)
	for _, root := range roots {
		switch root.Kind {
		case RootInit, RootBlank, RootTest:
			continue
		}
		if key, held := pkgOf[root.ID]; held {
			rooted[key] = true
		}
	}
	return rooted
}

// usersOf is, per candidate, every user that imports it or references one of its
// declarations from outside it: the package key of a target file that is not a
// test file, testUser for test code of the target or of a consumer, and
// outsideUser for any other file of a consumer. foreign holds every candidate a
// test file uses that is none of its own test files, recorded before the file
// becomes testUser.
func usersOf(r *load.Result, candidates map[load.PackageID]bool) (users map[load.PackageID]map[load.PackageID]bool, foreign map[load.PackageID]bool) {
	keys := r.TypesIDs()
	users = make(map[load.PackageID]map[load.PackageID]bool, len(candidates))
	foreign = make(map[load.PackageID]bool)
	add := func(to load.PackageID, from fileUser) {
		if !candidates[to] || to == from.user {
			return
		}
		if users[to] == nil {
			users[to] = make(map[load.PackageID]bool)
		}
		users[to][from.user] = true
		if from.user == testUser && from.owner != to {
			foreign[to] = true
		}
	}
	tested := testedPackagesOf(r)
	for _, p := range r.Packages {
		if p.Module != nil && p.Module.Main {
			addUses(r.Fset, p, keys, load.TargetBuild, r.ID(p), tested.of(p), add)
		}
	}
	for _, consumer := range r.Referencing() {
		for _, p := range consumer.Packages {
			addUses(r.Fset, p, keys, consumer.Build, outsideUser, load.PackageID{}, add)
		}
	}
	return users, foreign
}

// testedPackages is the key of every package of the main module the load holds by
// its import path, a test variant aside, and the zero key where two directories
// declare one path.
type testedPackages map[string]load.PackageID

// testedPackagesOf reads the tested packages of r.
func testedPackagesOf(r *load.Result) testedPackages {
	tested := make(testedPackages)
	for _, p := range r.Packages {
		if p.ForTest != "" || p.Module == nil || !p.Module.Main {
			continue
		}
		key := r.ID(p)
		if held, seen := tested[p.PkgPath]; seen && held != key {
			key = load.PackageID{}
		}
		tested[p.PkgPath] = key
	}
	return tested
}

// of is the package whose own test files are the test files of p: the package p
// is the test variant of, or whose external test package p is, and the zero key
// for any other package.
func (t testedPackages) of(p *packages.Package) load.PackageID {
	if p.ForTest == "" || (p.PkgPath != p.ForTest && p.PkgPath != p.ForTest+testPackageSuffix) {
		return load.PackageID{}
	}
	return t[p.ForTest]
}

// addUses records every import and every resolved name of one package of build
// against the user its file is: testUser for test code and production for any
// other. A test file in tested's directory is one of tested's own test files.
func addUses(fset *token.FileSet, p *packages.Package, keys map[*types.Package]load.PackageID, build load.Build, production, tested load.PackageID, add func(to load.PackageID, from fileUser)) {
	files := fileUsers{fset: fset, build: build, production: production, tested: tested, of: make(map[*token.File]fileUser)}
	for _, f := range p.Syntax {
		user := files.at(f.FileStart)
		for _, spec := range f.Imports {
			if imported, err := strconv.Unquote(spec.Path.Value); err == nil {
				add(importKey(p, keys, imported), user)
			}
		}
	}
	if p.TypesInfo == nil {
		return
	}
	for id, object := range p.TypesInfo.Uses {
		if object.Pkg() != nil {
			add(load.TypesID(keys, object.Pkg()), files.at(id.Pos()))
		}
	}
}

// importKey is the identity of the package p imports by that path.
func importKey(p *packages.Package, keys map[*types.Package]load.PackageID, imported string) load.PackageID {
	if dep := p.Imports[imported]; dep != nil && dep.Types != nil {
		return load.TypesID(keys, dep.Types)
	}
	return load.PackageID{Path: imported}
}

// fileUser is the user one file is, and the package it is an own test file of,
// the zero key where it is none.
type fileUser struct {
	user, owner load.PackageID
}

// fileUsers is the user each file of one package is, computed once per file.
type fileUsers struct {
	fset       *token.FileSet
	of         map[*token.File]fileUser
	production load.PackageID
	tested     load.PackageID
	build      load.Build
}

// at is the user of the file holding one position.
func (u *fileUsers) at(pos token.Pos) fileUser {
	file := u.fset.File(pos)
	if user, held := u.of[file]; held {
		return user
	}
	user := fileUser{user: u.production}
	testFile := false
	if file != nil {
		_, testFile = inventory.IsTestFile(file.Name())
	}
	if u.build.TestCode(testFile) {
		user.user = testUser
		if testFile && u.build == load.TargetBuild && u.tested != (load.PackageID{}) && scope.Same(filepath.Dir(file.Name()), u.tested.Dir) {
			user.owner = u.tested
		}
	}
	u.of[file] = user
	return user
}

// largestSupport is the largest subset of the candidates in which every user of a
// member is a test file or another member and a test reaches every member. Each
// pass drops what breaks either condition, and a set either condition holds of
// survives every pass, so the fixpoint is the largest such set.
func largestSupport(candidates map[load.PackageID]bool, users map[load.PackageID]map[load.PackageID]bool) map[load.PackageID]bool {
	support := maps.Clone(candidates)
	for changed := true; changed; {
		changed = false
		for member := range support {
			if hasOutsideUser(users[member], support) {
				delete(support, member)
				changed = true
			}
		}
		reached := reachedByTests(support, users)
		for member := range support {
			if !reached[member] {
				delete(support, member)
				changed = true
			}
		}
	}
	return support
}

// hasOutsideUser reports whether a user of one member is neither a test file nor
// another member.
func hasOutsideUser(users, support map[load.PackageID]bool) bool {
	for user := range users {
		if user != testUser && !support[user] {
			return true
		}
	}
	return false
}

// reachedByTests is every member of support that a chain of users starting at a
// test file reaches through other members.
func reachedByTests(support map[load.PackageID]bool, users map[load.PackageID]map[load.PackageID]bool) map[load.PackageID]bool {
	reached := make(map[load.PackageID]bool, len(support))
	for growing := true; growing; {
		growing = false
		for member := range support {
			if reached[member] {
				continue
			}
			for user := range users[member] {
				if user == testUser || reached[user] {
					reached[member] = true
					growing = true
					break
				}
			}
		}
	}
	return reached
}
