package load

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"

	"github.com/cplieger/deadset-go/v2/internal/scope"
	"golang.org/x/tools/go/packages"
)

// unlistedCommand is one command a configuration leaves unread ([Result.Unlisted]):
// its import path and directory, its module, and the import paths each Go file
// of it and of its test variants names, by the file's path, nil for a file whose
// imports cannot be read.
type unlistedCommand struct {
	imports map[string][]string
	id      PackageID
	module  string
}

// unlistedCommandsOf groups unlisted, the commands and test variants a load left
// unread, by command, each file's imports read by the name names gives it.
func unlistedCommandsOf(names scope.Root, unlisted []*packages.Package) []unlistedCommand {
	var commands []unlistedCommand
	at := make(map[string]int)
	for _, p := range unlisted {
		path := p.PkgPath
		if p.ForTest != "" {
			path = p.ForTest
		}
		i, held := at[path]
		if !held {
			i = len(commands)
			at[path] = i
			commands = append(commands, unlistedCommand{id: PackageID{Path: path, Dir: p.Dir}, module: moduleOf(p), imports: make(map[string][]string)})
		}
		for _, file := range p.GoFiles {
			if _, read := commands[i].imports[file]; !read {
				commands[i].imports[file] = importsOf(names, file)
			}
		}
	}
	return commands
}

// importsOf is the import paths the Go file at path names, and nil where it
// cannot be read.
func importsOf(names scope.Root, path string) []string {
	f, err := names.Parse(token.NewFileSet(), path, nil, parser.ImportsOnly|parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	imports := make([]string, 0, len(f.Imports))
	for _, imp := range f.Imports {
		if unquoted, err := strconv.Unquote(imp.Path.Value); err == nil {
			imports = append(imports, unquoted)
		}
	}
	return imports
}

// leftOut is the [LeftOutUnlisted] entry of c where counted holds the files whose
// references the run counts, and false where every file of c is counted: a file
// no counted build compiles names references the run never reads, so every
// package of targets it imports may have any export used, and every one of
// targets where its imports cannot be read ([matrix.1]).
func (c *unlistedCommand) leftOut(counted readFiles, targets []PackageID) (LeftOutPackage, bool) {
	ids := make(dirIDs)
	imported := make(map[string]bool)
	every, uncounted := false, false
	for file, imports := range c.imports {
		if id := ids.of(file); id != nil && counted.holds(*id, filepath.Base(file)) {
			continue
		}
		uncounted = true
		every = every || imports == nil
		for _, path := range imports {
			imported[path] = true
		}
	}
	if !uncounted {
		return LeftOutPackage{}, false
	}
	reached := slices.DeleteFunc(slices.Clone(targets), func(id PackageID) bool { return !every && !imported[id.Path] })
	return LeftOutPackage{Dir: c.id.Dir, Path: c.id.Path, Module: c.module, Imports: reached, Reaches: slices.Clone(reached), Reason: LeftOutUnlisted}, true
}
