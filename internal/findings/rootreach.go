package findings

import (
	"go/types"
	"slices"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
)

// readRootReach adds to in.rootReached every declaration of the target that the
// values of a configured root reach in one configuration ([rootWalk]). A configured
// root names a declaration code outside the analysis uses, so whatever that code can
// hold, select or call through it reaches outside the module as well, every
// declaration the root is declared inside included. A walk that passes
// rootWalkBudget stops and adds config to in.rootWalkStopped: the narrowing kinds
// then report nothing about a declaration that configuration declares.
func (in *pass) readRootReach(config int, one *Configured) {
	if in.Merged == nil || one.Facts == nil || one.Resolve == nil {
		return
	}
	rooted := make(map[inventory.SymbolID]bool)
	for i := range in.Merged.Roots {
		if root := &in.Merged.Roots[i]; configuredRoot(root.Kind) {
			rooted[root.ID] = true
		}
	}
	if len(rooted) == 0 {
		return
	}
	w := newRootWalk(one, in.rootReached)
	for _, object := range w.seeds(in, rooted) {
		w.root(object)
	}
	if w.stopped {
		in.rootWalkStopped = in.rootWalkStopped.With(config)
	}
}

// rootWalk is one configuration's walk of the type graph from its configured roots.
// It reaches, through each type once: every exported or embedded field of a struct;
// the methods a defined type declares, value and pointer receivers alike, and the
// methods an interface declares, with what each one's declared signature names, so a
// method an embedded field promotes is reached through the embedded type; a
// signature's receiver, parameters, results and type parameters; a type parameter's
// constraint and a constraint's terms; the type arguments, the declaration and the
// type parameters of an instantiated defined type or alias, and an alias's
// right-hand side; and the element, key and pointer types of a composite. A type
// declared outside the target is walked the same way where its package imports a
// package of the target, directly or through others, and passes on its type
// arguments alone otherwise, since nothing it reaches is then the target's. Where it
// reaches an interface as the type of a value, it reaches every type the
// configuration converts to that interface ([rootWalk.valued]), and where it reaches
// a reflect.Type or a reflect.Value, every type the configuration hands to the
// reflect package or names as reflect.TypeFor's type argument ([rootWalk.reflected]).
// Where such a type is or holds a type parameter, the concrete type is unknown, and
// the walk reaches every exported declaration of the target ([rootWalk.unknown]).
type rootWalk struct {
	one     *Configured
	reached map[inventory.SymbolID]bool
	seen    map[types.Type]bool

	// target is the path of every package of the configuration's target, and
	// leads whether a package outside it imports one, by path ([rootWalk.leadsBack]).
	target map[string]bool
	leads  map[string]bool

	// converted is the configuration's conversion sites, and parameters those whose
	// value's type is a type parameter, read on the first interface the walk reaches
	// as a value's type once readSites is set, and valuedSeen every interface it read
	// them for; reflectSeen is set once the reflect package's types are reached, and
	// everything once the walk reached every exported declaration ([rootWalk.unknown]).
	converted  []facts.Conversion
	parameters []facts.Conversion
	valuedSeen []types.Type

	// constraint counts the constraints being walked: a type a constraint names is
	// no value's type, so an interface it names stores nothing.
	constraint int

	stopped     bool // the walk passed rootWalkBudget
	readSites   bool
	reflectSeen bool
	everything  bool
}

// reflectPath is the import path of the reflect package.
const reflectPath = "reflect"

// rootWalkBudget is how many distinct types one configuration's walk from its
// configured roots visits before it stops: ten times the 7,868 the largest
// configured target measured needs, rounded up. A walk that stops makes the narrowing
// kinds report nothing about a declaration its configuration declares
// ([pass.readRootReach]).
var rootWalkBudget = 80_000

func newRootWalk(one *Configured, reached map[inventory.SymbolID]bool) *rootWalk {
	w := &rootWalk{
		one:     one,
		reached: reached,
		seen:    make(map[types.Type]bool),
		target:  make(map[string]bool),
		leads:   make(map[string]bool),
	}
	for p := range one.Facts.Typed() {
		w.target[p.Types.Path()] = true
	}
	return w
}

// seeds is every object the walk starts at: each object a definition of the
// configuration declares whose declaration a configured root names, and the object
// of every declaration it is declared inside, by the inventory's parents, because
// code that holds the root holds a value of each. Every definition counts, a member
// of a type with no name of its own, a field of an alias's struct and a type
// parameter included.
func (w *rootWalk) seeds(in *pass, rooted map[inventory.SymbolID]bool) []types.Object {
	objects, order := w.definitions()
	s := &seeding{in: in, objects: objects, visited: make(map[inventory.SymbolID]bool)}
	for _, id := range order {
		if rooted[id] {
			s.withParents(id)
		}
	}
	return s.seeded
}

// definitions is the object of every declaration of the inventory a definition of
// the configuration declares, and their identifiers in the order first defined.
func (w *rootWalk) definitions() (map[inventory.SymbolID]types.Object, []inventory.SymbolID) {
	objects := make(map[inventory.SymbolID]types.Object)
	var order []inventory.SymbolID
	for p := range w.one.Facts.Typed() {
		if p.TypesInfo == nil {
			continue
		}
		for _, object := range p.TypesInfo.Defs {
			id, held := w.one.Resolve.Object(object)
			if _, known := objects[id]; held && !known {
				objects[id] = object
				order = append(order, id)
			}
		}
	}
	return objects, order
}

// seeding collects the seeds of one walk ([rootWalk.seeds]).
type seeding struct {
	in      *pass
	objects map[inventory.SymbolID]types.Object
	visited map[inventory.SymbolID]bool
	seeded  []types.Object
}

// withParents adds the object of id and of every declaration it is declared inside.
func (s *seeding) withParents(id inventory.SymbolID) {
	if s.visited[id] {
		return
	}
	s.visited[id] = true
	if object, known := s.objects[id]; known {
		s.seeded = append(s.seeded, object)
	}
	if symbol := s.in.symbol(id); symbol != nil {
		for _, parent := range symbol.Parents {
			s.withParents(parent)
		}
	}
}

// root walks from one seed: its declaration, and its type.
func (w *rootWalk) root(object types.Object) {
	w.keep(object)
	w.walk(object.Type())
}

// keep records the declaration of object as reached, where the inventory holds it
// and the walk has not stopped, and reports whether the inventory holds it.
func (w *rootWalk) keep(object types.Object) bool {
	id, held := w.one.Resolve.Object(object)
	if held && !w.stopped {
		w.reached[id] = true
	}
	return held
}

// walk reaches every declaration t names, once per type. An instance passes on its
// type arguments and its generic declaration, whose own walk reaches what the
// declaration names, so a method that instantiates its own receiver anew never makes
// the walk endless.
func (w *rootWalk) walk(t types.Type) {
	if t == nil || w.stopped {
		return
	}
	if w.constraint == 0 {
		w.valueOf(t)
	}
	if w.seen[t] {
		return
	}
	if len(w.seen) >= rootWalkBudget {
		w.stopped = true
		return
	}
	w.seen[t] = true
	switch t := t.(type) {
	case *types.Named:
		w.named(t)
	case *types.Alias:
		w.alias(t)
	case *types.Struct:
		w.fields(t)
	case *types.Interface:
		w.interfaceMembers(t)
	case *types.Signature:
		w.signature(t)
	default:
		w.composite(t)
	}
}

// opens reports whether the walk follows what a type declared in pkg declares: pkg
// is the target's, or imports a package of the target ([rootWalk.leadsBack]).
func (w *rootWalk) opens(object types.Object) bool {
	if _, held := w.one.Resolve.Object(object); held {
		return true
	}
	return object.Pkg() != nil && w.leadsBack(object.Pkg())
}

// leadsBack reports whether pkg, a package outside the target, imports a package of
// the target directly or through other packages.
func (w *rootWalk) leadsBack(pkg *types.Package) bool {
	path := pkg.Path()
	if w.target[path] {
		return true
	}
	if leads, known := w.leads[path]; known {
		return leads
	}
	w.leads[path] = false
	leads := slices.ContainsFunc(pkg.Imports(), w.leadsBack)
	w.leads[path] = leads
	return leads
}

func (w *rootWalk) alias(t *types.Alias) {
	w.keep(t.Obj())
	if !w.opens(t.Obj()) {
		w.list(t.TypeArgs())
		return
	}
	if origin := t.Origin(); origin != t {
		w.list(t.TypeArgs())
		w.walk(origin)
		return
	}
	w.params(t.TypeParams())
	w.walk(t.Rhs())
}

// fields reaches each exported or embedded field of a struct and its type: an
// unexported field that is no embedding is out of reach of code outside the package.
func (w *rootWalk) fields(st *types.Struct) {
	for field := range st.Fields() {
		if w.stopped {
			return
		}
		if field.Exported() || field.Embedded() {
			w.keep(field)
			w.walk(field.Type())
		}
	}
}

// interfaceMembers reaches the exported methods an interface declares, with what
// their signatures name, and every interface it embeds.
func (w *rootWalk) interfaceMembers(t *types.Interface) {
	for method := range t.ExplicitMethods() {
		if w.stopped {
			return
		}
		if method.Exported() {
			w.keep(method)
			w.declared(method.Signature())
		}
	}
	for embedded := range t.EmbeddedTypes() {
		w.walk(embedded)
	}
}

func (w *rootWalk) named(t *types.Named) {
	w.keep(t.Obj())
	if !w.opens(t.Obj()) {
		w.list(t.TypeArgs())
		return
	}
	if origin := t.Origin(); origin != t {
		w.list(t.TypeArgs())
		w.walk(origin)
		return
	}
	w.params(t.TypeParams())
	w.walk(t.Underlying())
	w.methods(t)
}

// methods reaches every exported method a defined type declares, value and pointer
// receivers alike, and what each one's declared signature names, its receiver left
// out. The declared signature names type parameters where an instantiated one names
// type arguments, and the walk reaches every type argument from the instance that
// holds it, so it loses nothing; an instantiated signature can name a new instance
// on every step, which would never end.
func (w *rootWalk) methods(t *types.Named) {
	for method := range t.Methods() {
		if w.stopped {
			return
		}
		if method.Exported() {
			w.keep(method)
			w.declared(method.Origin().Signature())
		}
	}
}

// declared reaches what a method's signature names, its receiver left out.
func (w *rootWalk) declared(sig *types.Signature) {
	w.params(sig.TypeParams())
	w.walk(sig.Params())
	w.walk(sig.Results())
}

func (w *rootWalk) signature(t *types.Signature) {
	if recv := t.Recv(); recv != nil {
		w.walk(recv.Type())
	}
	w.params(t.RecvTypeParams())
	w.params(t.TypeParams())
	w.walk(t.Params())
	w.walk(t.Results())
}

// composite reaches the parts of a type with no declaration of its own: a
// constraint's terms, a type parameter's constraint, a tuple's types, and a
// composite's element and key types.
func (w *rootWalk) composite(t types.Type) {
	switch t := t.(type) {
	case *types.Union:
		for term := range t.Terms() {
			w.walk(term.Type())
		}
	case *types.TypeParam:
		w.constrained(t.Constraint())
	case *types.Tuple:
		for v := range t.Variables() {
			w.walk(v.Type())
		}
	case *types.Pointer:
		w.walk(t.Elem())
	case *types.Slice:
		w.walk(t.Elem())
	case *types.Array:
		w.walk(t.Elem())
	case *types.Chan:
		w.walk(t.Elem())
	case *types.Map:
		w.walk(t.Key())
		w.walk(t.Elem())
	}
}

func (w *rootWalk) params(list *types.TypeParamList) {
	for param := range list.TypeParams() {
		w.constrained(param.Constraint())
	}
}

// constrained walks a constraint, whose interfaces hold no value.
func (w *rootWalk) constrained(t types.Type) {
	w.constraint++
	w.walk(t)
	w.constraint--
}

func (w *rootWalk) list(args *types.TypeList) {
	for arg := range args.Types() {
		w.walk(arg)
	}
}

// valueOf reaches, for a type the walk reaches as a value's, the concrete types its
// values can hold that the type does not name: those the configuration converts to
// an interface ([rootWalk.valued]), and those a reflect.Type or a reflect.Value can
// describe ([rootWalk.reflected]).
func (w *rootWalk) valueOf(t types.Type) {
	if isReflectDescriptor(t) {
		w.reflected()
		return
	}
	if types.IsInterface(t) {
		w.valued(t)
	}
}

// isReflectDescriptor reports whether t is reflect.Type or reflect.Value.
func isReflectDescriptor(t types.Type) bool {
	named, isNamed := types.Unalias(t).(*types.Named)
	if !isNamed || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != reflectPath {
		return false
	}
	name := named.Obj().Name()
	return name == "Type" || name == "Value"
}

// valued reaches every type the configuration converts to the interface iface, once
// per interface: the values outside code holds through iface are of those types, and
// an interface converted to iface passes on the types converted to it.
func (w *rootWalk) valued(iface types.Type) {
	for _, seen := range w.valuedSeen {
		if types.Identical(seen, iface) {
			return
		}
	}
	w.valuedSeen = append(w.valuedSeen, iface)
	for _, site := range w.sites() {
		if w.stopped {
			return
		}
		if types.Identical(site.Interface, iface) {
			w.converts(site.From)
		}
	}
	for _, site := range w.parameters {
		if types.Identical(site.Interface, iface) {
			w.unknown()
			return
		}
	}
}

// converts reaches the concrete type a site converts, or every exported declaration
// of the target where the type holds a type parameter: the concrete type is then the
// type argument of an instantiation the site does not name ([rootWalk.unknown]).
func (w *rootWalk) converts(from types.Type) {
	if holdsTypeParam(from) {
		w.unknown()
		return
	}
	w.walk(from)
}

// unknown reaches, once, every exported package-level declaration of the
// configuration's target and what its type names: a value the walk cannot follow to
// its concrete type may be of any of them.
func (w *rootWalk) unknown() {
	if w.everything {
		return
	}
	w.everything = true
	for p := range w.one.Facts.Typed() {
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			if w.stopped {
				return
			}
			if object := scope.Lookup(name); object.Exported() {
				w.root(object)
			}
		}
	}
}

// holdsTypeParam reports whether t is or spells a type parameter, through a
// composite, a signature, a struct's fields and an instance's type arguments.
func holdsTypeParam(t types.Type) bool {
	return slices.ContainsFunc(partsOf(t), func(part types.Type) bool {
		_, isParam := part.(*types.TypeParam)
		return isParam || part != t && holdsTypeParam(part)
	})
}

// partsOf is t itself and the types t spells directly: a composite's element and
// key, a signature's parameter and result types, a struct's field types, and the
// type arguments of an instance and an alias's right-hand side.
func partsOf(t types.Type) []types.Type {
	parts := []types.Type{t}
	switch t := t.(type) {
	case *types.Named:
		parts = slices.AppendSeq(parts, t.TypeArgs().Types())
	case *types.Alias:
		parts = append(slices.AppendSeq(parts, t.TypeArgs().Types()), t.Rhs())
	case interface{ Elem() types.Type }:
		parts = append(parts, t.Elem())
	case *types.Signature:
		parts = append(parts, t.Params(), t.Results())
	case *types.Tuple:
		for v := range t.Variables() {
			parts = append(parts, v.Type())
		}
	case *types.Struct:
		for field := range t.Fields() {
			parts = append(parts, field.Type())
		}
	}
	if m, isMap := t.(*types.Map); isMap {
		parts = append(parts, m.Key())
	}
	return parts
}

// reflected reaches, once, every type the configuration hands to a function of the
// reflect package, as reflect.TypeOf and reflect.ValueOf take it, and every type
// argument of reflect.TypeFor: what a reflect.Type or a reflect.Value outside code
// holds can describe any of them.
func (w *rootWalk) reflected() {
	if w.reflectSeen {
		return
	}
	w.reflectSeen = true
	for _, site := range w.sites() {
		if site.Callee != nil && site.Callee.Path() == reflectPath {
			w.converts(site.From)
		}
	}
	if slices.ContainsFunc(w.parameters, func(site facts.Conversion) bool {
		return site.Callee != nil && site.Callee.Path() == reflectPath
	}) {
		w.unknown()
		return
	}
	for p := range w.one.Facts.Typed() {
		if p.TypesInfo != nil {
			w.typeForArguments(p.TypesInfo)
		}
	}
}

// typeForArguments reaches the type argument of every instance of reflect.TypeFor
// one package's type information records.
func (w *rootWalk) typeForArguments(info *types.Info) {
	for id, instance := range info.Instances {
		fn, isFunc := info.Uses[id].(*types.Func)
		if isFunc && fn.Pkg() != nil && fn.Pkg().Path() == reflectPath && fn.Name() == "TypeFor" {
			for arg := range instance.TypeArgs.Types() {
				w.converts(arg)
			}
		}
	}
}

// sites is the configuration's conversion sites, read once with the sites whose
// value's type is a type parameter.
func (w *rootWalk) sites() []facts.Conversion {
	if !w.readSites {
		w.readSites = true
		if w.one.Result != nil {
			w.converted = facts.Conversions(w.one.Resolve.Positions(), w.one.Result.Packages)
			w.parameters = facts.ParameterConversions(w.one.Resolve.Positions(), w.one.Result.Packages)
		}
	}
	return w.converted
}
