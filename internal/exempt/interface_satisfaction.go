package exempt

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-go/v2/internal/resolve"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// InterfaceSatisfactionDetector retains every method that satisfies an interface
// a value of the method's receiver type reaches, as types.Implements decides at each
// conversion site of the target or of a loaded consumer, and what code outside the
// program can assert on the value ([outsideAssertions]). Each retention is a use by
// the declaration holding the site, and an assertion's is a use by the asserted
// type, so the assertion and the methods fall with a type only dead code builds. A
// method satisfying two interfaces at two sites is retained once per site.
func InterfaceSatisfactionDetector(in *Program) ([]Exemption, error) {
	sites := slices.Concat(in.programConversions, in.published)
	scan := &satisfactionScan{outside: newOutsideAssertions(in)}

	var retained []Exemption
	var err error
	for i := range sites {
		retained, err = scan.retain(in, &sites[i], retained)
		if err != nil {
			return nil, err
		}
	}

	if a, found := typeParamAssertionOf(in); found {
		if retained, err = retainEveryMethod(in, a, retained); err != nil {
			return nil, err
		}
	}

	slices.SortFunc(retained, byHeldSymbol)
	return slices.CompactFunc(retained, sameExemption), nil
}

// span is one satisfaction assertion's value range and the blank variable the
// inventory holds for it.
type span struct {
	id       inventory.SymbolID
	from, to token.Pos
}

// satisfactionAssertions is the value range of every satisfaction assertion of the
// configuration's files: a blank variable declared with a type and one value.
func satisfactionAssertions(in *Program) []span {
	var held []span
	for _, p := range in.Facts.Packages() {
		for _, f := range in.Facts.Files(p) {
			for _, one := range valueSpecs(f) {
				if len(one.Names) != 1 || one.Names[0].Name != "_" || one.Type == nil || len(one.Values) != 1 {
					continue
				}
				if id, ok := in.Resolve.At(one.Names[0].Pos()); ok {
					held = append(held, span{from: one.Values[0].Pos(), to: one.Values[0].End(), id: id})
				}
			}
		}
	}
	return held
}

// valueSpecs is every value specification of one file's top-level declarations.
func valueSpecs(f *ast.File) []*ast.ValueSpec {
	var held []*ast.ValueSpec
	for _, decl := range f.Decls {
		if group, isGroup := decl.(*ast.GenDecl); isGroup {
			for _, spec := range group.Specs {
				if one, isValue := spec.(*ast.ValueSpec); isValue {
					held = append(held, one)
				}
			}
		}
	}
	return held
}

// satisfactionScan is the interface-satisfaction class over one configuration.
type satisfactionScan struct {
	outside *outsideAssertions
}

// holderOf is the declaration whose use one conversion is: the asserted type for a
// satisfaction assertion, with the assertion itself, and otherwise the declaration
// that holds the site ([resolve.Resolver.Holder]). A site derived from others is
// held by the declaration of each [facts.Conversion.Held] position
// ([Program.holdersAt]). Empty where no declaration of the inventory does.
func (in *Program) holderOf(c *facts.Conversion) (holder inventory.SymbolID, coHolders []inventory.SymbolID, asserted inventory.SymbolID) {
	if len(c.Held) == 0 {
		holder, asserted = in.declarationAt(c, c.Site)
		return holder, nil, asserted
	}
	holder, coHolders = in.holdersAt(c, c.Held)
	return holder, coHolders, ""
}

// holdersAt is the declaration holding each of several positions of one conversion,
// each once: the first the holder, the rest its co-holders, sorted.
func (in *Program) holdersAt(c *facts.Conversion, positions []token.Pos) (holder inventory.SymbolID, coHolders []inventory.SymbolID) {
	for _, at := range positions {
		one, _ := in.declarationAt(c, at)
		switch {
		case one == "", one == holder, slices.Contains(coHolders, one):
		case holder == "":
			holder = one
		default:
			coHolders = append(coHolders, one)
		}
	}
	slices.Sort(coHolders)
	return holder, coHolders
}

// declarationAt is the declaration holding one position of a conversion, and the
// satisfaction assertion where the position is in one.
func (in *Program) declarationAt(c *facts.Conversion, at token.Pos) (holder, asserted inventory.SymbolID) {
	for _, a := range in.assertions {
		if a.from <= at && at < a.to {
			return typeDeclaration(in, c.From), a.id
		}
	}
	holder, _ = in.Resolve.Holder(at)
	return holder, ""
}

// retain appends what one conversion site retains: the methods of the concrete type
// that answer the interface, the satisfaction assertion the site is, if it is one,
// and the methods by which the type implements an interface the source of an outside
// package asserts: the interface's own package, and for an argument the callee's. A
// site of a value whose type holds a type parameter ([facts.Conversion.Outside])
// meets its callee's assertions even where the interface it converts to has no
// method, and a generic type's origin converted there answers them by its methods'
// names ([satisfactionScan.retainOutsideGeneric]).
func (s *satisfactionScan) retain(in *Program, c *facts.Conversion, retained []Exemption) ([]Exemption, error) {
	if !facts.Satisfies(c.From, c.To) {
		return retained, nil
	}
	methods := satisfying(c.From, c.To)
	if len(methods) == 0 && !c.Outside {
		return retained, nil
	}
	consumer, site, err := in.Resolve.Site(c.Site)
	if err != nil {
		return nil, err
	}
	file, build := in.Resolve.File(c.Site), in.Resolve.Build(c.Site)
	holder, coHolders, asserted := in.holderOf(c)
	if asserted != "" && holder != "" && len(methods) > 0 {
		retained = append(retained, Exemption{
			ID: asserted, Class: string(vocab.InterfaceSatisfaction), Consumer: consumer, Build: build, File: file, Site: site,
			Detail: "asserts " + c.Name, Holder: holder,
		})
	}
	held := Exemption{
		Class: string(vocab.InterfaceSatisfaction), Consumer: consumer, Build: build, File: file, Site: site,
		Detail: "satisfies " + c.Name, Holder: holder, CoHolders: coHolders,
	}
	for _, m := range methods {
		retained = retainAnswer(in, &m, &held, retained)
	}
	held.Detail = ""
	for _, pkg := range s.outsidePackages(c) {
		if facts.Uninstantiated(c.From) {
			retained = s.retainOutsideGeneric(in, c, pkg, &held, retained)
			continue
		}
		retained = s.retainOutside(in, c, pkg, methods, &held, retained)
	}
	if facts.Uninstantiated(c.From) {
		return retained, nil
	}
	if types.Identical(c.To, errorInterface) && !types.IsInterface(c.From) {
		retained = s.retainErrorAssertions(in, c, methods, &held, retained)
	}
	return retained, nil
}

// retainAnswer appends what one answering method retains as base states it: the
// method, and each embedded field it is promoted through.
func retainAnswer(in *Program, m *answer, base *Exemption, retained []Exemption) []Exemption {
	held := *base
	held.Via, _ = in.Resolve.Object(m.answers)
	for _, member := range append([]types.Object{m.method}, fieldObjects(m.through)...) {
		if id, inventoried := in.Resolve.Object(member); inventoried {
			held.ID = id
			retained = append(retained, held)
		}
	}
	return retained
}

// fieldObjects is each field as an object.
func fieldObjects(fields []*types.Var) []types.Object {
	objects := make([]types.Object, len(fields))
	for i, field := range fields {
		objects[i] = field
	}
	return objects
}

// errorInterface is the method set of the predeclared error type.
var errorInterface, _ = types.Universe.Lookup("error").Type().Underlying().(*types.Interface)

// retainErrorAssertions appends, for a site converting a type to error, each method
// by which the type implements an interface holding error's method that a package
// outside the program declares and its own source asserts ([outsideAssertions.ofError]),
// the methods error already retained excepted.
func (s *satisfactionScan) retainErrorAssertions(in *Program, c *facts.Conversion, methods []answer, held *Exemption, retained []Exemption) []Exemption {
	for _, one := range s.outside.ofError(c.From) {
		if slices.ContainsFunc(methods, func(m answer) bool { return m.method == one.method }) {
			continue
		}
		if id, inventoried := in.Resolve.Object(one.method); inventoried {
			retention := *held
			retention.ID = id
			retention.Detail = "satisfies what " + one.asserted.Obj().Pkg().Path() + " asserts through " + c.Name +
				" as " + one.asserted.Obj().Name()
			retained = append(retained, retention)
		}
	}
	return retained
}

// outsidePackages are the packages outside the program whose assertions one site
// answers: the interface's own package, and an argument's callee's, one hop, since a
// package the callee hands the value on to is not read.
func (s *satisfactionScan) outsidePackages(c *facts.Conversion) []*types.Package {
	pkg, asserts := s.outside.of(c.Interface)
	var pkgs []*types.Package
	if asserts {
		pkgs = append(pkgs, pkg)
	}
	if c.Callee != nil && !s.outside.program[c.Callee.Path()] && (pkg == nil || c.Callee.Path() != pkg.Path()) {
		pkgs = append(pkgs, c.Callee)
	}
	return pkgs
}

// retainOutside appends each method by which the converted type implements an
// interface the source of one outside package asserts ([outsideAssertions]), the
// methods the converted-to interface already retained excepted, each recorded as
// held records it.
func (s *satisfactionScan) retainOutside(in *Program, c *facts.Conversion, pkg *types.Package, methods []answer, held *Exemption, retained []Exemption) []Exemption {
	detail := "satisfies what " + pkg.Path() + " asserts through " + c.Name
	for _, method := range s.outside.methods(c.From, pkg) {
		if slices.ContainsFunc(methods, func(m answer) bool { return m.method == method }) {
			continue
		}
		if id, inventoried := in.Resolve.Object(method); inventoried {
			one := *held
			one.ID, one.Detail = id, detail
			retained = append(retained, one)
		}
	}
	return retained
}

// retainOutsideGeneric appends, for a generic type's origin converted where its type
// arguments are unknown, each method, and each embedded field it is promoted through,
// by whose name and arity the origin answers an interface the source of one outside
// package asserts ([facts.Satisfies]): an instantiation may implement it, and which
// one the site converts is not known.
func (s *satisfactionScan) retainOutsideGeneric(in *Program, c *facts.Conversion, pkg *types.Package, held *Exemption, retained []Exemption) []Exemption {
	named, isNamed := definedType(c.From)
	if !isNamed {
		return retained
	}
	one := *held
	one.Detail = "satisfies what " + pkg.Path() + " asserts through " + c.Name
	readings := in.Facts.Readings()
	for _, iface := range s.outside.assert.asserted(readings.Of(named.Obj().Pkg(), pkg)) {
		if !facts.Satisfies(c.From, iface) {
			continue
		}
		for _, m := range satisfying(c.From, iface) {
			retained = retainAnswer(in, &m, &one, retained)
		}
	}
	return retained
}

// outsideAssertions answers what code outside the program asserts on a value it
// holds through a defined interface its own package declares: every interface a type
// assertion or a type switch case of that package's source names
// ([assertable.asserted]); and on an error, the interfaces holding error's method
// that a package declares and asserts itself ([outsideAssertions.ofError]).
type outsideAssertions struct {
	resolve   *resolve.Resolver
	program   map[string]bool
	assert    *assertable
	methodsOf map[outsideKey][]types.Object    // the methods retained, by type and package
	ids       map[*types.Named]map[string]bool // [declaredMethodIDs], by type
	errorsOf  map[string][]errorAnswer         // [outsideAssertions.ofError], by exact type
	holding   *[]*types.Named                  // [outsideAssertions.errorHolders], on first use
}

// errorAnswer is one method of a type and the interface holding error's method
// whose assertion retains it.
type errorAnswer struct {
	method   types.Object
	asserted *types.Named
}

// outsideKey is one converted type and one package outside the program holding it.
type outsideKey struct {
	t   string
	pkg string
}

// newOutsideAssertions answers over one program.
func newOutsideAssertions(in *Program) *outsideAssertions {
	return &outsideAssertions{
		resolve:   in.Resolve,
		program:   programPaths(in),
		assert:    in.assert,
		methodsOf: make(map[outsideKey][]types.Object),
		ids:       make(map[*types.Named]map[string]bool),
		errorsOf:  make(map[string][]errorAnswer),
	}
}

// ofError is every method by which t, exactly as a site converts it to error,
// implements a defined interface holding error's method that a package outside the
// program declares and asserts in its own source, as code there may assert it on
// the error the program hands it. Only the source of a package declaring such an
// interface that t implements is read, and an interface declaring no method beyond
// Error is skipped, since the error site already retains Error.
func (o *outsideAssertions) ofError(t types.Type) []errorAnswer {
	named, isNamed := definedType(t)
	if !isNamed {
		return nil
	}
	key := o.resolve.TypeKey(t)
	if held, known := o.errorsOf[key]; known {
		return held
	}
	ids, known := o.ids[named]
	if !known {
		ids = declaredMethodIDs(named)
		o.ids[named] = ids
	}
	var held []errorAnswer
	for _, holder := range o.errorHolders() {
		iface, _ := holder.Underlying().(*types.Interface)
		if iface.NumMethods() <= 1 || !declaresEvery(ids, iface) || !o.assert.in.Facts.Readings().Implements(t, iface) || !o.assert.assertsOwn(holder) {
			continue
		}
		for _, one := range satisfying(t, iface) {
			held = append(held, errorAnswer{method: one.method, asserted: holder})
		}
	}
	o.errorsOf[key] = held
	return held
}

// errorHolders is every non-generic defined interface whose method set holds
// error's that a package of the program's import closure outside the program
// declares, by package path and name.
func (o *outsideAssertions) errorHolders() []*types.Named {
	if o.holding != nil {
		return *o.holding
	}
	var found []*types.Named
	for _, pkg := range o.assert.in.outside {
		for _, named := range facts.DeclaredInterfaces(pkg) {
			if iface, _ := named.Underlying().(*types.Interface); iface.IsMethodSet() && types.Implements(iface, errorInterface) {
				found = append(found, named)
			}
		}
	}
	o.holding = &found
	return found
}

// of is the package that declares one interface a site names, where that interface
// is a defined type of a package that is neither the target nor a loaded consumer.
func (o *outsideAssertions) of(iface types.Type) (*types.Package, bool) {
	named, isNamed := types.Unalias(iface).(*types.Named)
	if !isNamed || named.Obj().Pkg() == nil || o.program[named.Obj().Pkg().Path()] {
		return nil, false
	}
	return named.Obj().Pkg(), true
}

// methods is every method by which a value of t, or a pointer to it, implements an
// interface code of pkg asserts, each the declaration a deletion would remove.
func (o *outsideAssertions) methods(t types.Type, pkg *types.Package) []types.Object {
	named, isNamed := definedType(t)
	if !isNamed {
		return nil
	}
	key := outsideKey{t: o.resolve.TypeKey(named), pkg: pkg.Path()}
	if held, known := o.methodsOf[key]; known {
		return held
	}
	ids, known := o.ids[named]
	if !known {
		ids = declaredMethodIDs(named)
		o.ids[named] = ids
	}
	readings := o.assert.in.Facts.Readings()
	satisfied := satisfiedMethods(readings, named, ids, o.assert.asserted(readings.Of(named.Obj().Pkg(), pkg)))
	var held []types.Object
	for selection := range types.NewMethodSet(types.NewPointer(named)).Methods() {
		if satisfied[selection.Obj().Id()] {
			held = append(held, selection.Obj())
		}
	}
	o.methodsOf[key] = held
	return held
}

// definedType is the defined type a value of t is, or a pointer to it points to.
func definedType(t types.Type) (*types.Named, bool) {
	if pointer, isPointer := types.Unalias(t).(*types.Pointer); isPointer {
		t = pointer.Elem()
	}
	named, isNamed := types.Unalias(t).(*types.Named)
	return named, isNamed
}

// typeDeclaration is the declaration of a defined type, or of the type a pointer
// points to.
func typeDeclaration(in *Program, t types.Type) inventory.SymbolID {
	if pointer, ok := t.(*types.Pointer); ok {
		t = pointer.Elem()
	}
	named, ok := types.Unalias(t).(*types.Named)
	if !ok {
		return ""
	}
	id, _ := in.Resolve.Object(named.Origin().Obj())
	return id
}

// answer is one method of a type and the interface method it answers, and the
// embedded fields the method is promoted through, outermost first.
type answer struct {
	method  types.Object
	answers types.Object
	through []*types.Var
}

// satisfying returns the method of from that answers each method to requires, in
// the order to declares them. A method promoted from an embedded field is the
// method of the type embedded, which is the declaration a deletion would remove.
func satisfying(from types.Type, to *types.Interface) []answer {
	set := types.NewMethodSet(from)
	methods := make([]answer, 0, to.NumMethods())
	for m := range to.Methods() {
		sel := set.Lookup(m.Pkg(), m.Name())
		if sel == nil {
			continue
		}
		methods = append(methods, answer{method: sel.Obj(), answers: m, through: embeddedPath(from, sel.Index())})
	}
	return methods
}

// embeddedPath is the embedded field each index of a promoted selection but the last
// selects, starting at from.
func embeddedPath(from types.Type, index []int) []*types.Var {
	path := make([]*types.Var, 0, max(len(index)-1, 0))
	at := from
	for _, i := range index[:max(len(index)-1, 0)] {
		if pointer, isPointer := types.Unalias(at).Underlying().(*types.Pointer); isPointer {
			at = pointer.Elem()
		}
		st, isStruct := types.Unalias(at).Underlying().(*types.Struct)
		if !isStruct || i >= st.NumFields() {
			return path
		}
		path = append(path, st.Field(i))
		at = st.Field(i).Type()
	}
	return path
}

// byHeldSymbol orders two exemptions by site, then by the symbol retained, the
// detail recorded and the holder.
//
//nolint:gocritic // slices.SortFunc fixes a comparator's parameters to values.
func byHeldSymbol(a, b Exemption) int {
	if c := bySite(&a, &b); c != 0 {
		return c
	}
	if c := strings.Compare(string(a.ID), string(b.ID)); c != 0 {
		return c
	}
	if c := strings.Compare(a.Detail, b.Detail); c != 0 {
		return c
	}
	if c := strings.Compare(string(a.Holder), string(b.Holder)); c != 0 {
		return c
	}
	return slices.Compare(a.CoHolders, b.CoHolders)
}

// sameExemption reports whether two exemptions state the same fact.
//
//nolint:gocritic // slices.CompactFunc fixes a comparator's parameters to values.
func sameExemption(a, b Exemption) bool {
	return a.ID == b.ID && a.Class == b.Class && a.Consumer == b.Consumer && a.Site == b.Site && a.Detail == b.Detail &&
		a.Holder == b.Holder && slices.Equal(a.CoHolders, b.CoHolders) && a.Via == b.Via
}

// Uncalled is interface satisfaction's rule for an interface method no reference
// calls or selects through the interface: where the method is implemented, of a
// production file and not fixed whatever calls it ([facts.InterfaceMethod.Fixed]),
// it holds none of its implementations, each of which is instead a use by the method
// and falls with the method's dead component. A method a test calls keeps its
// implementations, which the test reaches through it.
type Uncalled struct {
	methods map[inventory.SymbolID]bool

	// Uses is a use of each declaration implementing an uncalled method by the
	// method, ordered by method, then by implementor.
	Uses []Use
}

// Use is one use the rule states: To falls with From.
type Use struct {
	From, To inventory.SymbolID
}

// UncalledMethods decides the rule over one matrix: what every configuration holds
// about each interface method, every reference, and whether a declaration is one of
// a production file the matrix holds.
func UncalledMethods(methods map[inventory.SymbolID]*facts.InterfaceMethod, refs []facts.Reference, production func(inventory.SymbolID) bool) Uncalled {
	called := make(map[inventory.SymbolID]bool)
	for i := range refs {
		if refs[i].Kind.Selects() {
			called[refs[i].To] = true
		}
	}
	u := Uncalled{methods: make(map[inventory.SymbolID]bool)}
	for id, m := range methods {
		if !production(id) || called[id] || !m.Implemented() || m.Fixed() {
			continue
		}
		u.methods[id] = true
		for _, implementor := range m.Implementors {
			u.Uses = append(u.Uses, Use{From: id, To: implementor})
		}
	}
	slices.SortFunc(u.Uses, func(a, b Use) int {
		return cmp.Or(strings.Compare(string(a.From), string(b.From)), strings.Compare(string(a.To), string(b.To)))
	})
	return u
}

// Withdrawn is the exemptions with every interface-satisfaction retention through an
// uncalled method removed: the implementation falls with that method rather than
// being held by it.
func (u Uncalled) Withdrawn(exemptions []Exemption) []Exemption {
	return slices.DeleteFunc(slices.Clone(exemptions), func(e Exemption) bool {
		return e.Class == string(vocab.InterfaceSatisfaction) && e.Via != "" && u.methods[e.Via]
	})
}
