package exempt

import (
	"go/types"
	"slices"

	"github.com/cplieger/deadset-go/v2/internal/facts"
)

// concrete is the sites of a conversion set that convert a value of a concrete type.
func concrete(sites []facts.Conversion) []facts.Conversion {
	return slices.DeleteFunc(slices.Clone(sites), func(c facts.Conversion) bool { return types.IsInterface(c.From) })
}

// conversionOptions is what a value whose type holds a type parameter converts in
// the program: a pointer to every defined type the target declares that is no
// interface, read against the program's packages and the sources of the generics
// outside it.
func conversionOptions(in *Program) *facts.ConversionOptions {
	options := &facts.ConversionOptions{Sources: in.sources, Program: make(map[*types.Package]bool)}
	for _, p := range in.Facts.Program() {
		if p.Types != nil {
			options.Program[p.Types] = true
		}
	}
	for _, p := range in.Facts.Packages() {
		if p.Types != nil {
			options.Types = definedPointers(p.Types.Scope(), options.Types)
		}
	}
	return options
}

// definedPointers appends a pointer to every defined type that is no interface one
// package scope declares.
func definedPointers(scope *types.Scope, held []types.Type) []types.Type {
	for _, name := range scope.Names() {
		obj, declared := scope.Lookup(name).(*types.TypeName)
		if !declared || obj.IsAlias() {
			continue
		}
		if named, isNamed := obj.Type().(*types.Named); isNamed && !types.IsInterface(named) {
			held = append(held, types.NewPointer(named))
		}
	}
	return held
}
