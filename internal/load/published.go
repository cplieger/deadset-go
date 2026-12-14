package load

import (
	"slices"
	"strings"

	"github.com/cplieger/deadset-go/v2/internal/scope"
)

// Published reports whether a program outside the module can import the package at
// pkgPath: not a main package, not an external test package, and not below an
// internal element.
func Published(pkgPath string, main bool) bool {
	return !main && !strings.HasSuffix(pkgPath, "_test") && !slices.Contains(strings.Split(pkgPath, "/"), "internal")
}

// Importer is code the run does not analyze that may import a package of the
// target: a package of the module at Path, or with Package the package at Path
// itself. An empty Path is code of any path.
type Importer struct {
	Path    string
	Package bool
}

// ImportableFrom reports whether code of from may import the package at pkgPath
// by Go's import rules: one [Published] reports, or one below an internal element
// whose tree rooted at the parent of the last such element holds the importer.
// That is the package path at or below that parent, or a module path that is the
// parent or lies above or below it, since the module's tree may hold such a
// package. Code of any path may import every package but a main or an external
// test package.
func ImportableFrom(pkgPath string, from Importer, main bool) bool {
	switch {
	case main || strings.HasSuffix(pkgPath, "_test"):
		return false
	case from.Path == "" || Published(pkgPath, main):
		return true
	}
	elements, last := strings.Split(pkgPath, "/"), 0
	for i, element := range elements {
		if element == "internal" {
			last = i
		}
	}
	parent := strings.Join(elements[:last], "/")
	_, below := scope.UnderName(parent, from.Path)
	_, above := scope.UnderName(from.Path, parent)
	return parent == "" || below || above && !from.Package
}
