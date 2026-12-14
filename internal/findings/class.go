package findings

import (
	"path"
	"slices"

	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-go/v2/internal/scope"
	"github.com/cplieger/deadset-spec/v8/report"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// mainPackageName is the name of a package nothing can import.
const mainPackageName = "main"

// classOrder is the classes from the most to the least certain.
var classOrder = vocab.Classes()

// rank orders the classes, certain above probable above possible, so the lower of
// two is the weaker claim. A value outside the set ranks below every class, which
// is what leaves an unset ceiling capping nothing.
func rank(c vocab.Class) int {
	at := slices.Index(classOrder, c)
	if at < 0 {
		return 0
	}
	return len(classOrder) - at
}

// Withholds reports whether a minimum confidence withholds a finding of class c. A
// minimum outside the set withholds nothing.
func Withholds(minimum, c vocab.Class) bool { return rank(c) < rank(minimum) }

// lower returns the weaker of two classes, and c where other is not a class.
func lower(c, other vocab.Class) vocab.Class {
	if rank(other) == 0 || rank(c) <= rank(other) {
		return c
	}
	return other
}

// classOf is the reachability class of one declaration under this run: possible
// beside code the analysis does not see, where only configurations leaving a
// command unread declare it, in an importable package of an application no build
// links in a run declaring no consumer, for an export a left-out package may name,
// and for one a dropped module may name ([pass.unanalysedReaches]). Otherwise it is
// certain for an application subject, an unexported, test-file or non-importable
// declaration, a type parameter and a [pass.hiddenMember]; a library's other export
// is certain, probable or possible as consumers loaded.
func (in *pass) classOf(id inventory.SymbolID) vocab.Class {
	symbol := in.symbol(id)
	switch {
	case symbol == nil:
		return vocab.Certain
	case in.unreadBeside(symbol):
		return vocab.Possible
	case in.unlinkedApplicationPackage(symbol):
		return vocab.Possible
	case !symbol.Exported:
		return vocab.Certain
	case in.typeParameterSubject(symbol):
		return vocab.Certain
	case symbol.InTestFile:
		return vocab.Certain
	case in.leftOutReaches(symbol):
		return vocab.Possible
	case in.hiddenMember(symbol):
		return vocab.Certain
	case in.unanalysedReaches(symbol):
		return vocab.Possible
	case !in.importable(symbol):
		return vocab.Certain
	case in.Config == nil || in.Config.Target.Kind != report.TargetKindLibrary:
		return vocab.Certain
	case in.everyConsumerLoaded():
		return vocab.Certain
	case len(in.Consumers.Declared) > 0:
		return vocab.Probable
	default:
		return vocab.Possible
	}
}

// unreadBeside reports whether code the analysis does not read may name one
// symbol: code in its directory it does not see, or a command every configuration
// declaring it leaves unread.
func (in *pass) unreadBeside(symbol *inventory.Symbol) bool {
	return in.obscured[path.Dir(symbol.File)] || in.unlistedOnly(symbol)
}

// unlistedOnly reports whether every configuration declaring one symbol leaves a
// command unread ([load.Result.Unlisted]): such a command may name it, and no load
// that declares it reads what the command names ([matrix.1]).
func (in *pass) unlistedOnly(symbol *inventory.Symbol) bool {
	declaring := symbol.Configs
	if declaring == 0 {
		declaring = in.configurations
	}
	return in.unlisted != 0 && declaring&^in.unlisted == 0
}

// leftOutReaches reports whether a package the run leaves out may name one
// declaration: an export of a target package it reaches ([load.Result.LeftOut]).
// Every kind that decides from the references or callers it sees reads it,
// through the class, the narrowing kinds' closed world or the unused-result kind's
// unknown callers; TestEveryKindAnswersForTheCallersOfALeftOutPackage holds each
// kind to one.
func (in *pass) leftOutReaches(symbol *inventory.Symbol) bool {
	return symbol.Exported && !symbol.InTestFile && in.leftOutReached[in.packageOf(symbol)]
}

// Unseen is every production declaration of the inventory whose reachability class
// is possible, which programs outside the analysis may call: the sweep counts each
// as a live target of a test that references it. It reads no sweep.
func Unseen(in *Input) (map[inventory.SymbolID]bool, error) {
	a, err := classesOf(in)
	if err != nil {
		return nil, err
	}
	unseen := make(map[inventory.SymbolID]bool)
	for i := range in.Merged.Symbols {
		symbol := &in.Merged.Symbols[i]
		if !symbol.InTestFile && !symbol.TestSupport && a.classOf(symbol.ID) == vocab.Possible {
			unseen[symbol.ID] = true
		}
	}
	return unseen, nil
}

// unlinkedApplicationPackage reports whether an importable package of an
// application that no build links declares one symbol, in a run that declares no
// consumer: outside programs may import it, so every declaration of it is possible.
func (in *pass) unlinkedApplicationPackage(symbol *inventory.Symbol) bool {
	if in.Config == nil || in.Config.Target.Kind != report.TargetKindApplication ||
		len(in.Consumers.Declared) > 0 || symbol.InTestFile || !in.importable(symbol) {
		return false
	}
	return in.unlinked[in.packageOf(symbol)]
}

// unanalysedReaches reports whether a module the run did not analyze may name one
// declaration: an export of a production file of a package such a module may
// import ([pass.unanalysedImporters]) that the exports it may import do not hide
// from it ([pass.hiddenFrom]). Every kind that decides from the references or
// callers it sees reads it beside [pass.leftOutReaches].
func (in *pass) unanalysedReaches(symbol *inventory.Symbol) bool {
	if !symbol.Exported || symbol.InTestFile {
		return false
	}
	return slices.ContainsFunc(in.unanalysedImporters(symbol), func(from load.Importer) bool {
		return !in.hiddenFrom(symbol, in.exposedTo[from])
	})
}

// unanalysedImports reports whether a module the run did not analyze may import
// the package declaring one symbol ([pass.unanalysedImporters]).
func (in *pass) unanalysedImports(symbol *inventory.Symbol) bool {
	return len(in.unanalysedImporters(symbol)) > 0
}

// unanalysedImporters is every importer the run did not analyze that may import
// the package declaring one symbol: each module the innermost unit holding it
// reads from [load.Unit.Unanalysed], and the code the analysis does not see in
// each other package directory ([pass.obscuredElsewhere]), that Go's import rules
// let import it ([load.ImportableFrom]), internal packages included.
func (in *pass) unanalysedImporters(symbol *inventory.Symbol) []load.Importer {
	depth, modules := -1, []string(nil)
	for unit, importers := range in.unanalysed {
		length := len(unit)
		if unit == "." {
			length = 0
		} else if _, below := scope.UnderName(unit, symbol.File); !below || symbol.File == unit {
			continue
		}
		if length > depth {
			depth, modules = length, importers
		}
	}
	candidates := in.obscuredElsewhere(path.Dir(symbol.File))
	for _, module := range modules {
		candidates = append(candidates, load.Importer{Path: module})
	}
	main := in.mains[in.packageOf(symbol)]
	var importers []load.Importer
	for _, from := range candidates {
		if load.ImportableFrom(symbol.PkgPath, from, main) && !slices.Contains(importers, from) {
			importers = append(importers, from)
		}
	}
	return importers
}

// obscuredElsewhere is the importer of the code the analysis does not see in
// each package directory other than the target-relative dir: it may import that
// directory's package, which code of the package itself cannot.
func (in *pass) obscuredElsewhere(dir string) []load.Importer {
	var importers []load.Importer
	for _, obscured := range in.obscuredFrom {
		if obscured.outside || !scope.SameName(obscured.dir, dir) {
			importers = append(importers, obscured.from)
		}
	}
	return importers
}

// publishedAPI reports whether one declaration is published API of a library: an
// exported production declaration of a package outside programs can import.
func (in *pass) publishedAPI(symbol *inventory.Symbol) bool {
	return in.Config != nil && in.Config.Target.Kind == report.TargetKindLibrary && symbol.Exported &&
		!symbol.InTestFile && in.importable(symbol)
}

// everyConsumerLoaded reports whether the run declared at least one consumer and
// loaded every one it declared, which is what makes a library's published surface
// as known as an application's.
//
// A run that declared none has no consumer information, whatever the configuration
// says about the set being complete: the class is what the analysis loaded rather
// than what the configuration asserts.
func (in *pass) everyConsumerLoaded() bool {
	return len(in.Consumers.Declared) > 0 && in.everyDeclaredLoaded()
}

// everyDeclaredLoaded reports whether the load resolved every consumer the scope
// declared, which is vacuously true of a scope that declared none. It is the one
// reading of the loaded set the three consumer facts of this file share.
func (in *pass) everyDeclaredLoaded() bool {
	for _, declared := range in.Consumers.Declared {
		if !slices.Contains(in.Consumers.Loaded, declared) {
			return false
		}
	}
	return true
}

// importable reports whether anything outside the target module can import the
// package declaring symbol: not a main package, not an external test package, and
// not under an internal tree, which for a target analyzed alone is every internal
// package.
func (in *pass) importable(symbol *inventory.Symbol) bool {
	return load.Published(symbol.PkgPath, in.mains[in.packageOf(symbol)])
}

// consumersLoaded reports whether the configuration declares the consumer set
// complete and every consumer the run declared loaded, which is the closed world the
// narrowing kinds need: narrowing a published declaration says no consumer outside
// the set exists, and only the declaration supplies that.
//
// It is not the reachability class's rule: a published surface whose declared
// consumers all loaded is as known as an application's whether or not the set is
// declared complete, which is what the class is about.
func (in *pass) consumersLoaded() bool {
	return in.Consumers.Complete && in.everyDeclaredLoaded()
}

// hiddenMember reports whether one declaration of an importable package is a
// member the published API hides ([pass.hiddenFrom]), so no code outside the
// module holds a value to select it on.
func (in *pass) hiddenMember(symbol *inventory.Symbol) bool {
	return in.importable(symbol) && in.hiddenFrom(symbol, in.exposed)
}

// hiddenFrom reports whether one declaration is a field of an unexported type, or
// a method of an unexported interface, that no type of exposed is, so code that
// reaches only those types holds no value to select it on. A
// concrete type's method is never hidden: a value converted to an interface carries
// it out, where an assertion calls it. A field of an anonymous struct belongs to
// the type that holds the struct.
func (in *pass) hiddenFrom(symbol *inventory.Symbol, exposed map[inventory.SymbolID]bool) bool {
	switch symbol.Kind {
	case inventory.KindField, inventory.KindInterfaceMethod:
	default:
		return false
	}
	owner := in.container(symbol)
	for owner != nil && owner.Kind == inventory.KindField {
		owner = in.container(owner)
	}
	if owner == nil || owner.Exported || (owner.Kind != inventory.KindType && owner.Kind != inventory.KindInterface) {
		return false
	}
	return !exposed[owner.ID]
}
