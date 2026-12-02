package run

import (
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-go/v2/internal/roots"
	"github.com/cplieger/deadset-spec/v8/report"
	"golang.org/x/tools/go/packages"
)

// notes is every hint the run has about its setup: one module-not-loaded note per
// module some configuration dropped, one unlisted-command note per configuration
// that leaves a command unread, and, for an application that declares no
// consumers, one published-package note per published package that no other
// package of the target, program, [load.Result.Nested] consumer or left-out package
// imports under any configuration. A library's packages are its published API already, and a run
// that declares consumers has named the outside programs.
func (l *Loaded) notes() ([]report.Note, error) {
	notes := append(l.droppedNotes(), l.unlistedNotes()...)
	if l.req.Config.Target.Kind != report.TargetKindApplication || len(l.Declared) > 0 {
		return notes, nil
	}
	imported := imports{ids: make(map[load.PackageID]bool), paths: make(map[string]bool)}
	directories := make(map[load.PackageID]string)
	for i := range l.loads.Len() {
		one, err := l.loads.At(i)
		if err != nil {
			return nil, err
		}
		result := one.Result
		imported.idOf = result.ID
		for _, p := range result.Packages {
			if p.Module != nil && p.Module.Main {
				imported.add(p)
				addPublishable(directories, l.Topology, result, p, &l.Merged.Tests)
			}
		}
		imported.addReaders(result)
	}
	for id, directory := range directories {
		if imported.holds(id) {
			continue
		}
		notes = append(notes, report.Note{
			Kind: report.NoteKindPublishedPackage,
			Path: directory,
			Key:  rootsPatternsSetting,
			Message: "package " + directory + " is imported by no other package of the target, and outside programs may import it: " +
				rootsPatternsSetting + " roots its published declarations if they do",
		})
	}
	return notes, nil
}

// unlistedNotes is one note per configuration whose toolchain refused to list a
// command a loaded module holds, naming each one's directory ([load.Result.Unlisted]).
func (l *Loaded) unlistedNotes() []report.Note {
	var notes []report.Note
	for i := range l.loads.outlines {
		unlisted := l.loads.outlines[i].unlisted
		if len(unlisted) == 0 {
			continue
		}
		dirs := make([]string, len(unlisted))
		for j, dir := range unlisted {
			dirs[j] = l.Topology.Rel(dir)
		}
		c := &l.loads.configurations[i]
		notes = append(notes, report.Note{
			Kind: report.NoteKindUnlistedCommand,
			Path: ".",
			Message: "configuration " + c.ID + " does not read the command in " + strings.Join(dirs, ", the command in ") +
				": the toolchain links a binary of " + c.OS + "/" + c.Arch + " only through an external linker, which needs cgo, " +
				"so it lists none of the command's imports, and a declaration only configurations that leave a command unread declare is possible",
		})
	}
	return notes
}

// droppedNotes is one note per module directory some configuration dropped,
// naming the first failure that dropped it. A module below the target root, where
// both resolve ([load.Topology.Holds]), is named by its directory; a workspace
// reader outside it is named at the root, and only where its module file cannot be
// read. A module whose module or workspace file cannot be read makes every export
// of the target possible, and any other an export of a module it builds against.
func (l *Loaded) droppedNotes() []report.Note {
	var notes []report.Note
	seen := make(map[string]bool)
	for i := range l.loads.outlines {
		for _, dropped := range l.loads.outlines[i].dropped {
			directory := l.Topology.Rel(dropped.Dir)
			below := l.Topology.Holds(dropped.Dir)
			if seen[directory] || !below && !dropped.Unreadable {
				continue
			}
			seen[directory] = true
			possible := "an export of a module it builds against is possible"
			if dropped.Unreadable {
				possible = "every export of the target is possible"
			}
			note := report.Note{
				Kind: report.NoteKindModuleNotLoaded,
				Path: directory,
				Message: "module " + directory + " is below the target and does not load, so the run does not analyze it, " +
					"and " + possible + ": " + firstLine(dropped.Err.Error()),
			}
			if !below {
				note.Path = "."
				note.Message = "module " + directory + " the workspace lists has a module file the run cannot read, " +
					"so the run does not count its references, and every export of the target is possible"
			}
			notes = append(notes, note)
		}
	}
	return notes
}

// unfinishedNotes is one narrowing-incomplete note per configuration whose walk from
// the configured roots stopped on its budget ([findings.Result.Unfinished]).
func (f *Findings) unfinishedNotes() []report.Note {
	notes := make([]report.Note, 0, len(f.Result.Unfinished))
	for _, i := range f.Result.Unfinished {
		notes = append(notes, report.Note{
			Kind: report.NoteKindNarrowingIncomplete,
			Path: ".",
			Message: "configuration " + f.Configurations[i].ID + " stopped its walk from the configured roots at its bound, " +
				"so no DS1501 or DS1502 finding about a declaration it declares is reported, and a record naming one is dormant",
		})
	}
	return notes
}

// unreadNotes is one unread-entry note per entry of the tree the run could not
// read, named where its directory resolves ([load.Topology.Rel]), saying what
// follows: code the load could not read may use any export of the target, and an
// entry rule N could not read keeps every function and variable.
func (p *Prepared) unreadNotes() []report.Note {
	var entries []string
	unloaded, unscanned := make(map[string]bool), make(map[string]bool)
	for _, held := range []struct {
		by    map[string]bool
		paths []string
	}{{unloaded, p.Topology.Unread}, {unscanned, p.unread}} {
		for _, path := range held.paths {
			entry := p.Topology.Rel(path)
			if !unloaded[entry] && !unscanned[entry] {
				entries = append(entries, entry)
			}
			held.by[entry] = true
		}
	}
	notes := make([]report.Note, 0, len(entries))
	for _, entry := range entries {
		var effects []string
		if unloaded[entry] {
			effects = append(effects, "the run does not analyze code there, which may use any export of the target, so every export is possible")
		}
		if unscanned[entry] {
			effects = append(effects, "it may be a source in another language than Go naming any function or variable of the target, so every one is kept")
		}
		notes = append(notes, report.Note{
			Kind:    report.NoteKindUnreadEntry,
			Path:    entry,
			Message: entry + " cannot be read: " + strings.Join(effects, ", and ") + ", until the run can read it",
		})
	}
	return slices.Concat(notes, p.hiddenNotes(), p.leftOutNotes())
}

// leftOutNotes is one unread-entry note per package directory some configuration
// left out ([load.Result.LeftOut]), named where its directory resolves
// ([load.Topology.Rel]) and at the root where that lies outside it, its message
// naming the package's import path, or saying its packages did not load, and the
// directory ([leftOutMessage]).
func (p *Prepared) leftOutNotes() []report.Note {
	var notes []report.Note
	for i := range p.loads.outlines {
		for j := range p.loads.outlines[i].leftOut {
			left := &p.loads.outlines[i].leftOut[j]
			if left.Reason == load.LeftOutUnlisted {
				continue // its configuration's unlisted-command note names it
			}
			entry, at := p.notedAt(left.Dir)
			note := report.Note{Kind: report.NoteKindUnreadEntry, Path: at, Message: leftOutMessage(left, entry)}
			if !slices.Contains(notes, note) {
				notes = append(notes, note)
			}
		}
	}
	return notes
}

// leftOutMessage is the message of the note on left, whose directory is entry,
// saying why the run does not load it where it did not ([load.LeftOutReason]).
func leftOutMessage(left *load.LeftOutPackage, entry string) string {
	switch left.Reason {
	case load.LeftOutLoaded:
	case load.LeftOutConsumer, load.LeftOutRenamed, load.LeftOutUnanswered:
		why := map[load.LeftOutReason]string{
			load.LeftOutConsumer:   "builds against the target and the run does not load it",
			load.LeftOutRenamed:    "builds the target under another module path, which names none of its declarations",
			load.LeftOutUnanswered: "may build against the target, under its own path or another, since the run cannot list its module graph",
		}[left.Reason]
		return "the module at " + entry + " " + why + ", so it may use any export of the target, and every export is possible"
	default:
		why := map[load.LeftOutReason]string{
			load.LeftOutUnbounded:  "the run does not walk the link, whose tree has no bound",
			load.LeftOutUnlistable: "the run cannot list the directory",
			load.LeftOutUnloadable: "the run does not count the Go files there that no load of the run compiles",
		}[left.Reason]
		return "the packages below " + entry + " are compiled by a build that names them and " + why +
			", so they may use any export of the target and any module the module file requires, and every export is possible"
	}
	message := "package " + left.Path + " in " + entry + " is compiled by a build, and the run does not count its files that no build whose references it counts compiles, " +
		"which may use any export of each package of the target it imports, so every one is possible"
	if len(left.Modules) > 0 {
		message += ", and each module it imports a package of stays required"
	}
	return message
}

// hiddenNotes is one unread-entry note per entry some configuration's toolchain
// read as absent where code may hide ([load.Result.Hidden]), named at the root
// where it lies outside it, and one per go env file the toolchain runs without.
// Each entry is named where its directory resolves ([load.Topology.Rel]), so two
// spellings of one entry, the root's and one through a link inside the root or
// one a replace directive or a consumer names, make one note.
func (p *Prepared) hiddenNotes() []report.Note {
	var hidden []string
	for i := range p.loads.outlines {
		hidden = append(hidden, p.loads.outlines[i].hidden...)
	}
	slices.Sort(hidden)
	var notes []report.Note
	for _, path := range slices.Compact(hidden) {
		entry, at := p.notedAt(path)
		note := report.Note{
			Kind: report.NoteKindUnreadEntry,
			Path: at,
			Message: entry + " is a pipe, a device or a socket, which the go command may block on, so the run hides it from the go command " +
				"and does not analyze code there, which may use any export of the target and any declaration of its package, so every one is possible, " +
				"until it is a regular file or gone",
		}
		if !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	for _, file := range p.Topology.EnvFiles {
		which := "the go env file in the user's configuration directory"
		if file.Named {
			which = "the go env file GOENV names"
		}
		// One outside the root is the user's, whose path the report does not name.
		if entry, at := p.notedAt(file.Path); at != "." {
			which += ", " + entry + ","
		}
		note := report.Note{
			Kind:    report.NoteKindUnreadEntry,
			Path:    ".",
			Message: which + " is no regular file, so every toolchain the run starts where it would read it runs with GOENV=off, without the settings it holds, until it is a regular file",
		}
		if !slices.Contains(notes, note) {
			notes = append(notes, note)
		}
	}
	return notes
}

// notedAt is path relative to the root where both resolve ([load.Topology.Rel]),
// and the path a note about it names: that one where the root holds path
// ([load.Topology.Holds]), else the root.
func (p *Prepared) notedAt(path string) (entry, at string) {
	entry = p.Topology.Rel(path)
	if !p.Topology.Holds(path) {
		return entry, "."
	}
	return entry, entry
}

// imports is every package the target's own packages, its programs and its nested
// consumers import: by identity where the load resolved the import, and by path
// where it did not or where a program names it.
type imports struct {
	ids   map[load.PackageID]bool
	paths map[string]bool
	idOf  func(*packages.Package) load.PackageID
}

// holds reports whether the package of id is imported.
func (in *imports) holds(id load.PackageID) bool { return in.ids[id] || in.paths[id.Path] }

// add records every package one package's files import, other than the package
// itself and its external test package's subject.
func (in *imports) add(p *packages.Package) {
	for _, f := range p.Syntax {
		for _, spec := range f.Imports {
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil || path == p.PkgPath || path+"_test" == p.PkgPath {
				continue
			}
			if dep := p.Imports[path]; dep != nil {
				in.ids[in.idOf(dep)] = true
			} else {
				in.paths[path] = true
			}
		}
	}
}

// addReaders records every package a nested consumer, a program or a left-out
// package of result imports.
func (in *imports) addReaders(result *load.Result) {
	for i := range result.LeftOut {
		for _, id := range result.LeftOut[i].Imports {
			in.ids[id] = true
		}
	}
	for _, consumer := range result.Nested {
		for _, p := range consumer.Packages {
			in.add(p)
		}
	}
	for _, program := range result.Programs {
		for _, path := range program.Imports {
			in.paths[path] = true
		}
	}
}

// addPublishable records the target-relative directory of one published package
// with source files that is neither a test variant nor test support, below the
// root where both resolve.
func addPublishable(directories map[load.PackageID]string, top *load.Topology, result *load.Result, p *packages.Package, tests *roots.TestClasses) {
	if p.ForTest != "" || len(p.GoFiles) == 0 || tests.Support[result.ID(p)] || !load.Published(p.PkgPath, p.Name == "main") {
		return
	}
	if relative, inside := top.Place(filepath.Dir(p.GoFiles[0])); inside {
		directories[result.ID(p)] = relative
	}
}
