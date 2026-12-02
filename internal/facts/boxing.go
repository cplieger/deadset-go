package facts

import (
	"go/ast"
	"go/token"
	"go/types"
	"strconv"

	"github.com/cplieger/deadset-go/v2/internal/load"
)

// ConversionOptions are what [Conversions] reads beyond the syntax to make a site of
// a value whose type is or holds a type parameter converted to an interface: such a
// value may be of any type, so every type of Types counts as converted there.
type ConversionOptions struct {
	// Sources reads a generic declared outside the program, whose body may convert
	// such a value to an interface.
	Sources *load.Sources

	// Program is the program's packages, the target's and every loaded consumer's.
	Program map[*types.Package]bool

	// Types is every type such a value may be: a pointer to each defined type that is
	// no interface the target declares, whose method set holds the type's own, a
	// generic type's origin included.
	Types []types.Type
}

// boxed is one conversion of a value whose type is or holds a type parameter to an
// interface, written in the program or in the body of a generic outside it.
type boxed struct {
	dst    types.Type
	iface  *types.Interface
	callee *types.Package
	pos    token.Pos
	holder token.Pos
}

// holdsTypeParam reports whether t is a type parameter or is built from one.
func holdsTypeParam(t types.Type) bool {
	return t != nil && len(TypeParamsIn(t)) > 0
}

// outsideInstance is one instantiation, written in the program, of a generic a
// package outside the program declares, or one method selection on an instance of
// such a generic type.
type outsideInstance struct {
	obj    types.Object
	pos    token.Pos
	holder token.Pos
}

// boxedSites appends, for each such conversion the program writes, a site converting
// every type of the options to the interface, held by the declaration holding the
// conversion. For each generic outside the program that the program instantiates, it
// does the same for every such conversion the generic's body writes, or the body of
// any generic outside the program it reaches ([bodyReach]), at the instantiation and
// held by the declaration holding it, the package whose body converts being the
// callee whose source's assertions the value meets, as is an argument's callee. No
// binding is derived: whatever an instantiation binds the parameter to, it is one of
// the types converted.
func (s *conversionScan) boxedSites() {
	if s.options == nil {
		return
	}
	seen := make(map[string]bool)
	for i := range s.boxes {
		s.everyType(&s.boxes[i], seen)
	}
	reach := bodyReach{sources: s.options.Sources, program: s.options.Program, nodes: make(map[reachKey]*reachNode), roots: make(map[reachKey][]bodyBox)}
	for i := range s.outside {
		o := &s.outside[i]
		for _, box := range reach.boxes(o.obj) {
			b := boxed{dst: box.dst, iface: interfaceOf(box.dst), callee: box.pkg, pos: o.pos, holder: o.holder}
			s.everyType(&b, seen)
			if box.callee != nil && box.callee != box.pkg && !s.options.Program[box.callee] {
				b.callee = box.callee
				s.everyType(&b, seen)
			}
		}
	}
}

// everyType adds the sites one conversion makes: every type of the options converted
// to its interface, once per interface, callee and holder.
func (s *conversionScan) everyType(b *boxed, seen map[string]bool) {
	if b.iface == nil {
		return
	}
	callee := ""
	if b.callee != nil {
		callee = b.callee.Path()
	}
	key := spell(b.dst) + "\x00" + callee + "\x00" + strconv.Itoa(int(b.holder))
	if seen[key] {
		return
	}
	seen[key] = true
	name := spell(b.dst)
	for _, t := range s.options.Types {
		s.sites = append(s.sites, Conversion{From: t, Interface: b.dst, To: b.iface, Name: name, Site: b.pos, Callee: b.callee, Outside: true})
		s.holders = append(s.holders, b.holder)
	}
}

// bodyBox is one conversion a generic body outside the program writes of a value
// whose type holds a type parameter: the interface, the empty one where the
// interface itself holds a type parameter, the package whose body converts, and the
// callee where the value is an argument.
type bodyBox struct {
	dst    types.Type
	pkg    *types.Package
	callee *types.Package
}

// reachKey names one generic function or type outside the program by the package
// the load holds, its receiver's type name and its name.
type reachKey struct {
	pkg  *types.Package
	recv string
	name string
}

// reachNode is what one generic's own declarations write: the conversions, and the
// generics outside the program they instantiate or select a method of.
type reachNode struct {
	boxes []bodyBox
	next  []reachTarget
}

// reachTarget is one generic a declaration reaches, with the package the reaching
// code's own package is held as.
type reachTarget struct {
	obj    types.Object
	within *types.Package
}

// bodyReach answers, for a generic outside the program, every conversion of a value
// whose type holds a type parameter that its declarations write, or those of any
// generic outside the program they reach, at any depth: a generic it instantiates, a
// generic type a method of which it selects on an instance reached by inference
// included, and a generic type its signature names. Each generic's own declarations
// are read once from its package's source ([load.Sources.Read]); one whose source the
// load cannot read whole converts a value of every type to the empty interface.
type bodyReach struct {
	sources *load.Sources
	program map[*types.Package]bool
	nodes   map[reachKey]*reachNode
	roots   map[reachKey][]bodyBox
}

// key names obj, read within the package within where obj is one of a reading of it.
func (r *bodyReach) key(obj types.Object, within *types.Package) (reachKey, bool) {
	pkg := obj.Pkg()
	if pkg == nil {
		return reachKey{}, false
	}
	switch {
	case within != nil && pkg.Path() == within.Path():
		pkg = within
	case r.sources != nil:
		if loaded := r.sources.Loaded(pkg); loaded != nil {
			pkg = loaded
		}
	}
	if r.program[pkg] {
		return reachKey{}, false
	}
	recv := ""
	if fn, isFunc := obj.(*types.Func); isFunc && fn.Signature().Recv() != nil {
		recv = receiverTypeName(fn.Signature().Recv().Type())
	}
	return reachKey{pkg: pkg, recv: recv, name: obj.Name()}, true
}

// boxes is every conversion the generic obj reaches, each once.
func (r *bodyReach) boxes(obj types.Object) []bodyBox {
	root, outside := r.key(obj, nil)
	if !outside {
		return nil
	}
	if held, known := r.roots[root]; known {
		return held
	}
	seen := map[reachKey]bool{root: true}
	held := make(map[bodyBox]bool)
	var found []bodyBox
	queue := []reachTarget{{obj: obj}}
	keys := []reachKey{root}
	for len(queue) > 0 {
		target, key := queue[0], keys[0]
		queue, keys = queue[1:], keys[1:]
		node := r.node(key, target.obj)
		for _, box := range node.boxes {
			if !held[box] {
				held[box] = true
				found = append(found, box)
			}
		}
		for _, next := range node.next {
			if k, out := r.key(next.obj, next.within); out && !seen[k] {
				seen[k] = true
				queue = append(queue, next)
				keys = append(keys, k)
			}
		}
	}
	r.roots[root] = found
	return found
}

// node reads what the declarations of the generic obj, named key, write, once.
func (r *bodyReach) node(key reachKey, obj types.Object) *reachNode {
	if held, known := r.nodes[key]; known {
		return held
	}
	node := &reachNode{}
	r.nodes[key] = node
	var source *load.Source
	read := false
	if r.sources != nil {
		source, read = r.sources.Read(key.pkg)
	}
	if !read || !source.Complete {
		node.boxes = []bodyBox{{dst: types.NewInterfaceType(nil, nil).Complete(), pkg: key.pkg}}
		return node
	}
	for _, body := range genericBodies(source, obj) {
		r.declaration(node, source, body, key.pkg)
	}
	return node
}

// declaration adds what one declaration of a generic writes to its node: each
// conversion of a value whose type holds a type parameter, and each generic its
// signature or its body instantiates or selects a method of.
func (r *bodyReach) declaration(node *reachNode, source *load.Source, body genericBody, pkg *types.Package) {
	scan := &conversionScan{info: source.Info, collect: true}
	ast.Inspect(body.decl, scan.visit)
	for _, b := range scan.boxes {
		dst := b.dst
		if holdsTypeParam(dst) {
			dst = types.NewInterfaceType(nil, nil).Complete()
		}
		callee := b.callee
		if callee != nil && callee.Path() == pkg.Path() {
			callee = pkg
		}
		node.boxes = append(node.boxes, bodyBox{dst: dst, pkg: pkg, callee: callee})
	}
	ast.Inspect(body.decl, func(n ast.Node) bool {
		if generic, reaches := reachedGeneric(source.Info, n); reaches {
			node.next = append(node.next, reachTarget{obj: generic, within: pkg})
		}
		return true
	})
}

// reachedGeneric is the generic one node of a declaration reaches: the generic type
// whose method a selector names ([selectedGeneric]), and the generic an identifier
// instantiates.
func reachedGeneric(info *types.Info, n ast.Node) (types.Object, bool) {
	switch n := n.(type) {
	case *ast.SelectorExpr:
		return selectedGeneric(info, n)
	case *ast.Ident:
		if _, instantiated := info.Instances[n]; instantiated {
			if obj := info.Uses[n]; obj != nil && typeParamsOf(obj).Len() > 0 {
				return obj, true
			}
		}
	}
	return nil, false
}

// receiverTypeName is the name of the defined type a receiver of type t is, or points to.
func receiverTypeName(t types.Type) string {
	if pointer, isPointer := types.Unalias(t).(*types.Pointer); isPointer {
		t = pointer.Elem()
	}
	if named, isNamed := types.Unalias(t).(*types.Named); isNamed {
		return named.Obj().Name()
	}
	return ""
}

// genericBody is one declaration a generic's code stands in.
type genericBody struct {
	decl *ast.FuncDecl
}

// genericBodies is the declaration of a generic function, or every method of a
// generic type, in a source reading of its package.
func genericBodies(source *load.Source, obj types.Object) []genericBody {
	_, isType := obj.(*types.TypeName)
	var found []genericBody
	for _, f := range source.Files {
		for _, d := range f.Decls {
			decl, isFunc := d.(*ast.FuncDecl)
			if !isFunc || decl.Body == nil {
				continue
			}
			declared, _ := source.Info.Defs[decl.Name].(*types.Func)
			if declared == nil {
				continue
			}
			sig := declared.Signature()
			switch {
			case isType && sig.Recv() != nil && receiverTypeName(sig.Recv().Type()) == obj.Name():
				found = append(found, genericBody{decl: decl})
			case !isType && decl.Name.Name == obj.Name() && sameReceiver(sig, obj):
				found = append(found, genericBody{decl: decl})
			}
		}
	}
	return found
}

// sameReceiver reports whether a declared signature has the receiver obj has, none
// for a function.
func sameReceiver(sig *types.Signature, obj types.Object) bool {
	fn, _ := obj.(*types.Func)
	want := ""
	if fn != nil && fn.Signature().Recv() != nil {
		want = receiverTypeName(fn.Signature().Recv().Type())
	}
	got := ""
	if sig.Recv() != nil {
		got = receiverTypeName(sig.Recv().Type())
	}
	return got == want
}

// selectedGeneric is the generic type whose method a selector names: the method's
// receiver, followed through a pointer and through the embedding that promotes it,
// so an instance the code reaches by inference, a constructor's result or a field's
// type, and never spells is found too.
func selectedGeneric(info *types.Info, sel *ast.SelectorExpr) (types.Object, bool) {
	selection := info.Selections[sel]
	if selection == nil || selection.Kind() == types.FieldVal {
		return nil, false
	}
	method, isMethod := selection.Obj().(*types.Func)
	if !isMethod || method.Signature().Recv() == nil {
		return nil, false
	}
	recv := types.Unalias(method.Signature().Recv().Type())
	if pointer, isPointer := recv.(*types.Pointer); isPointer {
		recv = types.Unalias(pointer.Elem())
	}
	named, isNamed := recv.(*types.Named)
	if !isNamed || named.Origin().TypeParams().Len() == 0 || named.Obj().Pkg() == nil {
		return nil, false
	}
	if _, isInterface := named.Underlying().(*types.Interface); isInterface {
		return nil, false
	}
	return named.Origin().Obj(), true
}
