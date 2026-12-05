package run

import (
	"slices"

	"github.com/cplieger/deadset-go/v2/internal/failure"
	"github.com/cplieger/deadset-go/v2/internal/findings"
	"github.com/cplieger/deadset-spec/v8/report"
)

// unreportablePaths is the run failure unreportable-path over every path below the
// root a report or the facts document could name that holds a character the path
// form refuses ([failure.UnreportablePaths]), or nil where none does: each listed,
// compiled and test source of every configuration, each file
// [vocab.FileNeverBuilt] reports ([findings.NeverBuiltPaths]), each file excluded
// by cgo, the directory of each module file, each note's path and each finding's position,
// which for a configuration finding names the configuration document the invocation
// named. It runs before the report is built, so nothing is written beside it.
func (f *Findings) unreportablePaths(notes []report.Note) error {
	paths, err := f.sourcePaths()
	if err != nil {
		return err
	}
	never, err := findings.NeverBuiltPaths(&findings.Input{Config: &f.req.Config, Root: f.Root, Per: f.loads})
	if err != nil {
		return err
	}
	paths = append(paths, never...)
	for i := range f.loads.outlines {
		paths = append(paths, f.loads.outlines[i].excludedByCgo...)
	}
	modules, err := f.moduleFiles()
	if err != nil {
		return err
	}
	for i := range modules {
		if f.Topology.Holds(modules[i].Dir) {
			paths = append(paths, f.Topology.Rel(modules[i].Dir))
		}
	}
	for i := range notes {
		paths = append(paths, notes[i].Path)
	}
	for i := range f.Result.Findings {
		paths = append(paths, f.Result.Findings[i].Document().Position.Path)
	}
	if refused := failure.UnreportablePaths(paths); refused != nil {
		return refused
	}
	return nil
}

// sourcePaths is the target-relative path of every listed, compiled and test
// source of every configuration that lies below the root.
func (f *Findings) sourcePaths() ([]string, error) {
	var paths []string
	for i := range f.loads.Len() {
		one, err := f.loads.At(i)
		if err != nil {
			return nil, err
		}
		for _, p := range one.Result.Packages {
			for _, path := range slices.Concat(p.GoFiles, p.CompiledGoFiles) {
				if f.Topology.Holds(path) {
					paths = append(paths, f.Topology.Rel(path))
				}
			}
		}
	}
	return paths, nil
}
