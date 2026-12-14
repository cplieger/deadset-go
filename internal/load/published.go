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

// ImportableFrom reports whether a package of the module at module may import the
// package at pkgPath by Go's import rules: one [Published] reports, or one below an
// internal element that the module's tree may hold a package of the tree rooted at
// the parent of, where the parent of the last such element and the module path
// are one path or one lies below the other. An empty module is code of any path,
// which may import every package but a main or an external test package.
func ImportableFrom(pkgPath, module string, main bool) bool {
	switch {
	case main || strings.HasSuffix(pkgPath, "_test"):
		return false
	case module == "" || Published(pkgPath, main):
		return true
	}
	elements, last := strings.Split(pkgPath, "/"), 0
	for i, element := range elements {
		if element == "internal" {
			last = i
		}
	}
	parent := strings.Join(elements[:last], "/")
	_, below := scope.UnderName(parent, module)
	_, above := scope.UnderName(module, parent)
	return parent == "" || below || above
}
