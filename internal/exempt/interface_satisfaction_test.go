package exempt

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/inventory"
	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-go/v2/internal/roots"
	spec "github.com/cplieger/deadset-spec/v8"
	"github.com/cplieger/deadset-spec/v8/vocab"
	"golang.org/x/tools/txtar"
)

// retainedBy runs the class over one input and returns the exemptions it produced.
func retainedBy(t *testing.T, in *Program, subject string) []Exemption {
	t.Helper()
	found, err := InterfaceSatisfactionDetector(in)
	if err != nil {
		t.Fatalf("InterfaceSatisfactionDetector(%s) error: %v", subject, err)
	}
	return found
}

// retainedSet is the set of symbols one exemption slice names.
func retainedSet(exemptions []Exemption) map[inventory.SymbolID]bool {
	set := make(map[inventory.SymbolID]bool, len(exemptions))
	for i := range exemptions {
		set[exemptions[i].ID] = true
	}
	return set
}

// refsOf names each symbol of a set by its stable reference, sorted, for a
// failure message.
func refsOf(in *Program, set map[inventory.SymbolID]bool) []string {
	var named []string
	for i := range in.Symbols {
		if set[in.Symbols[i].ID] {
			named = append(named, in.Symbols[i].Ref)
		}
	}
	slices.Sort(named)
	return named
}

// symbolAtLine returns the symbol of the inventory declared on one line of one
// target-relative file.
func symbolAtLine(t *testing.T, in *Program, file string, line int) inventory.Symbol {
	t.Helper()
	for i := range in.Symbols {
		s := &in.Symbols[i]
		if s.Pos.Filename == file && s.Pos.Line == line {
			return *s
		}
	}
	t.Fatalf("Setup: the inventory holds no symbol at %s:%d", file, line)
	return inventory.Symbol{}
}

// symbolRef returns the symbol of the inventory carrying one stable reference.
// A test names its subject this way rather than by line, so a fixture edit above
// the subject does not move the expectation.
func symbolRef(t *testing.T, in *Program, ref string) inventory.Symbol {
	t.Helper()
	for i := range in.Symbols {
		if in.Symbols[i].Ref == ref {
			return in.Symbols[i]
		}
	}
	t.Fatalf("Setup: the inventory holds no symbol referenced %s", ref)
	return inventory.Symbol{}
}

// sweepWith sweeps the graph of one input once with the given exemptions held
// back. The target of every fixture here is a library, so its published API is
// rooted.
func sweepWith(t *testing.T, in *Program, held []Exemption) []SweptCandidate {
	t.Helper()
	return SweepCandidates(t, in, roots.RootOptions{PublishedAPI: true}, held)
}

// candidateOf returns the candidate one sweep reported for a symbol.
func candidateOf(swept []SweptCandidate, id inventory.SymbolID) (SweptCandidate, bool) {
	for _, c := range swept {
		if c.ID == id {
			return c, true
		}
	}
	return SweptCandidate{}, false
}

func TestInterfaceSatisfactionRetainsTheMethodAConversionReaches(t *testing.T) {
	t.Parallel()
	in := inputOf(t, "unconverted-implementation.txtar", Options{})
	found := retainedBy(t, in, "unconverted-implementation.txtar")

	converted := symbolRef(t, in, "go://example.com/conservative#Converted.Count")
	unconverted := symbolRef(t, in, "go://example.com/conservative#Unconverted.Count")
	set := retainedSet(found)

	if !set[converted.ID] {
		t.Errorf("InterfaceSatisfactionDetector(unconverted-implementation.txtar) retained %v, want it to hold %s",
			refsOf(in, set), converted.Ref)
	}
	if set[unconverted.ID] {
		t.Errorf("InterfaceSatisfactionDetector(unconverted-implementation.txtar) retained %s, want it held back only for a type a conversion reaches",
			unconverted.Ref)
	}
}

func TestInterfaceSatisfactionNamesTheInterfaceAndTheSiteItWasFoundAt(t *testing.T) {
	t.Parallel()
	in := inputOf(t, "unconverted-implementation.txtar", Options{})
	found := retainedBy(t, in, "unconverted-implementation.txtar")

	if len(found) != 1 {
		t.Fatalf("InterfaceSatisfactionDetector(unconverted-implementation.txtar) returned %d exemptions, want 1", len(found))
	}

	// The site is the position of the operand that reaches the parameter, which is
	// the composite literal on the line Sum is declared on.
	got := found[0]
	want := Exemption{
		ID:     symbolRef(t, in, "go://example.com/conservative#Converted.Count").ID,
		Class:  "interface-satisfaction",
		File:   "counters.go",
		Site:   token.Position{Filename: "counters.go", Offset: got.Site.Offset, Line: 24, Column: 31},
		Detail: "satisfies conservative.Counter",
		Holder: symbolRef(t, in, "go://example.com/conservative#Sum").ID,
		Via:    symbolRef(t, in, "go://example.com/conservative#Counter.Count").ID,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("InterfaceSatisfactionDetector(unconverted-implementation.txtar) = %+v, want %+v", got, want)
	}
}

func TestInterfaceSatisfactionRetainsNothingWhereNoConversionReachesTheType(t *testing.T) {
	in := inputOf(t, "no-conversion.txtar", Options{})
	found := retainedBy(t, in, "no-conversion.txtar")
	if len(found) != 0 {
		t.Fatalf("InterfaceSatisfactionDetector(no-conversion.txtar) = %+v, want no exemption", found)
	}

	// With nothing retained, the method the removed conversion used to reach is
	// reported, and so is the exported function nothing references.
	write := symbolRef(t, in, "go://example.com/target#Sink.Write")
	dead := symbolRef(t, in, "go://example.com/target#DeadExport")
	r := sweepWith(t, in, found)
	for _, want := range []inventory.Symbol{write, dead} {
		got, reported := candidateOf(r, want.ID)
		if !reported {
			t.Errorf("Sweep(no-conversion.txtar) reported %v, want it to report %s",
				reportedRefs(in, r), want.Ref)
			continue
		}
		if got.Relation != "reference-counting" {
			t.Errorf("Sweep(no-conversion.txtar) reported %s under %s, want reference-counting",
				want.Ref, got.Relation)
		}
	}
}

func TestInterfaceSatisfactionRetainsEveryMethodOfAMultiMethodInterfaceAtEverySite(t *testing.T) {
	t.Parallel()
	in := inputOf(t, "conversion-shapes.txtar", Options{})
	found := retainedBy(t, in, "conversion-shapes.txtar")

	// Counter declares one method, and two types answer it, so every exemption
	// names one of the two Count methods and each is held at more than one site.
	value := symbolRef(t, in, "go://example.com/shapes#Holder.Count")
	pointer := symbolRef(t, in, "go://example.com/shapes#Pointed.Count")
	sites := make(map[inventory.SymbolID]int)
	for i := range found {
		if strings.HasPrefix(found[i].Detail, "asserts ") {
			continue
		}
		sites[found[i].ID]++
		if found[i].ID != value.ID && found[i].ID != pointer.ID {
			t.Errorf("InterfaceSatisfactionDetector(conversion-shapes.txtar) retained %s, want only the two Count methods",
				found[i].ID)
		}
	}
	for _, want := range []inventory.Symbol{value, pointer} {
		if sites[want.ID] < 2 {
			t.Errorf("InterfaceSatisfactionDetector(conversion-shapes.txtar) retained %s at %d sites, want it retained once per conversion",
				want.Ref, sites[want.ID])
		}
	}
}

func TestInterfaceSatisfactionRetainsStrictlyLessThanTheConservativeRule(t *testing.T) {
	t.Parallel()
	in := inputOf(t, "unconverted-implementation.txtar", Options{})
	narrow := retainedSet(retainedBy(t, in, "unconverted-implementation.txtar"))
	conservative := conservativeRetained(t, in)

	for id := range narrow {
		if !conservative[id] {
			t.Errorf("the conversion set retained %s and the conservative rule did not; want the conversion set to be a subset", id)
		}
	}
	if len(narrow) >= len(conservative) {
		t.Fatalf("the conversion set retained %v and the conservative rule retained %v; want the conversion set to retain strictly less",
			refsOf(in, narrow), refsOf(in, conservative))
	}

	// The difference is the whole point of the class: a type that answers an
	// interface's method set and reaches no position of that interface.
	unconverted := symbolRef(t, in, "go://example.com/conservative#Unconverted.Count")
	if narrow[unconverted.ID] || !conservative[unconverted.ID] {
		t.Errorf("the difference between the two rules is %v, want it to be %s",
			differenceOf(in, conservative, narrow), unconverted.Ref)
	}
}

// reportedRefs names every candidate one sweep reported, for a failure message.
func reportedRefs(in *Program, swept []SweptCandidate) []string {
	set := make(map[inventory.SymbolID]bool, len(swept))
	for _, c := range swept {
		set[c.ID] = true
	}
	return refsOf(in, set)
}

// differenceOf names the symbols the first set holds and the second does not.
func differenceOf(in *Program, wide, narrow map[inventory.SymbolID]bool) []string {
	only := make(map[inventory.SymbolID]bool)
	for id := range wide {
		if !narrow[id] {
			only[id] = true
		}
	}
	return refsOf(in, only)
}

// conservativeRetained is the retained set of the conservative rule this class
// narrows: every method of every named type of the program that answers any
// interface the program mentions, on either method set, whether or not a value of
// the type ever reaches that interface. It is the test's oracle for what the
// conversion set removes and no production code implements it.
func conservativeRetained(t *testing.T, in *Program) map[inventory.SymbolID]bool {
	t.Helper()
	interfaces := mentionedInterfaces(in)
	set := make(map[inventory.SymbolID]bool)
	for _, named := range namedTypes(in) {
		for _, subject := range []types.Type{named, types.NewPointer(named)} {
			methods := types.NewMethodSet(subject)
			for _, iface := range interfaces {
				if iface.NumMethods() == 0 || !types.Implements(subject, iface) {
					continue
				}
				for m := range iface.Methods() {
					sel := methods.Lookup(m.Pkg(), m.Name())
					if sel == nil {
						continue
					}
					if id, held := in.Resolve.Object(sel.Obj()); held {
						set[id] = true
					}
				}
			}
		}
	}
	return set
}

// namedTypes lists every defined non-interface type the loaded packages declare.
func namedTypes(in *Program) []*types.Named {
	var declared []*types.Named
	for _, p := range in.Result.Packages {
		if p.Types == nil {
			continue
		}
		scope := p.Types.Scope()
		for _, name := range scope.Names() {
			tn, ok := scope.Lookup(name).(*types.TypeName)
			if !ok {
				continue
			}
			named, ok := tn.Type().(*types.Named)
			if !ok {
				continue
			}
			if _, iface := named.Underlying().(*types.Interface); !iface {
				declared = append(declared, named)
			}
		}
	}
	return declared
}

// mentionedInterfaces lists every interface type the loaded syntax names, which is
// the population the conservative rule tests every type against.
func mentionedInterfaces(in *Program) []*types.Interface {
	var mentioned []*types.Interface
	for _, p := range in.Result.Packages {
		if p.TypesInfo == nil {
			continue
		}
		for _, f := range p.Syntax {
			ast.Inspect(f, func(n ast.Node) bool {
				e, ok := n.(ast.Expr)
				if !ok {
					return true
				}
				tv, recorded := p.TypesInfo.Types[e]
				if !recorded || !tv.IsType() {
					return true
				}
				if iface, ok := tv.Type.Underlying().(*types.Interface); ok {
					mentioned = append(mentioned, iface)
				}
				return true
			})
		}
	}
	return mentioned
}

// corpusExpectation is the part of one corpus expectation file this test reads.
type corpusExpectation struct {
	Expect []corpusRow `json:"expect"`
}

// corpusRow is one subject of one corpus expectation.
type corpusRow struct {
	Symbol     string   `json:"symbol"`
	Report     string   `json:"report"`
	Relation   string   `json:"liveness_relation"`
	RetainedBy []string `json:"retained_by"`
}

// corpusManifest maps one fixture's logical symbol names to positions.
type corpusManifest struct {
	Symbols map[string]corpusSite `json:"symbols"`
}

// corpusSite is where one logical symbol of a fixture is written.
type corpusSite struct {
	File string `json:"file"`
	Line int    `json:"line"`
}

func TestInterfaceSatisfactionAnswersTheCorpusConversionFixture(t *testing.T) {
	const fixture = "interface-satisfaction-conversion"
	expectation := corpusExpectationOf(t, fixture)
	archive := corpusArchiveOf(t, fixture)
	manifest := corpusManifestOf(t, archive)

	// The fixture declares a consumer module and the loader refuses a scope that
	// names one, so the target section is loaded alone. Every expectation row of
	// this fixture is decided inside the target.
	in := inputForDir(t, writeUnder(t, archive.Files, "target/"), fixture)
	found := retainedBy(t, in, fixture)
	retained := retainedSet(found)
	r := sweepWith(t, in, found)

	for _, row := range expectation.Expect {
		t.Run(row.Symbol, func(t *testing.T) {
			subject := corpusSymbol(t, in, manifest, row.Symbol)
			candidate, reported := candidateOf(r, subject.ID)

			if row.Report == "none" {
				if reported {
					t.Errorf("Sweep(%s) reported %s under %s, want it held back by %v",
						fixture, row.Symbol, candidate.Relation, row.RetainedBy)
				}
				assertRetainedBy(t, fixture, row, found, retained, subject)
				return
			}
			if !reported {
				t.Fatalf("Sweep(%s) reported %v, want it to report %s as %s",
					fixture, reportedRefs(in, r), row.Symbol, row.Report)
			}
			if candidate.Relation != row.Relation {
				t.Errorf("Sweep(%s) reported %s under %s, want %s",
					fixture, row.Symbol, candidate.Relation, row.Relation)
			}
		})
	}
}

// assertRetainedBy checks that one expectation's classes are the classes the
// detector recorded for its subject.
func assertRetainedBy(t *testing.T, fixture string, row corpusRow, found []Exemption,
	retained map[inventory.SymbolID]bool, subject inventory.Symbol,
) {
	t.Helper()
	if !slices.Contains(row.RetainedBy, string(vocab.InterfaceSatisfaction)) {
		return
	}
	if !retained[subject.ID] {
		t.Fatalf("InterfaceSatisfactionDetector(%s) retained nothing at %s, want %s held by %v",
			fixture, subject.Ref, row.Symbol, row.RetainedBy)
	}
	for i := range found {
		if found[i].ID == subject.ID && found[i].Class != string(vocab.InterfaceSatisfaction) {
			t.Errorf("InterfaceSatisfactionDetector(%s) recorded the class %q for %s, want %q",
				fixture, found[i].Class, row.Symbol, vocab.InterfaceSatisfaction)
		}
	}
}

// corpusSymbol resolves one logical symbol name of a corpus fixture to the symbol
// of the inventory at the position the manifest names. A manifest path is relative
// to the rendering root and the target is loaded on its own, so the target
// directory is stripped from it.
func corpusSymbol(t *testing.T, in *Program, manifest corpusManifest, name string) inventory.Symbol {
	t.Helper()
	at, held := manifest.Symbols[name]
	if !held || at.File == "" || at.Line == 0 {
		t.Fatalf("Setup: the fixture manifest carries no file and line for %s", name)
	}
	file, inside := relativeTo(at.File, "target/")
	if !inside {
		t.Fatalf("Setup: %s is outside the target of the fixture", at.File)
	}
	return symbolAtLine(t, in, file, at.Line)
}

// corpusArchiveOf reads one corpus fixture's Go rendering from the pinned corpus.
func corpusArchiveOf(t *testing.T, fixture string) *txtar.Archive {
	t.Helper()
	data, err := spec.Corpus.ReadFile("corpus/fixtures/" + fixture + "/go.txtar")
	if err != nil {
		t.Fatalf("Setup: read the Go rendering of %s: %v", fixture, err)
	}
	return txtar.Parse(data)
}

// corpusExpectationOf reads one corpus fixture's expectation file.
func corpusExpectationOf(t *testing.T, fixture string) corpusExpectation {
	t.Helper()
	data, err := spec.Corpus.ReadFile("corpus/fixtures/" + fixture + "/expect.json")
	if err != nil {
		t.Fatalf("Setup: read the expectation of %s: %v", fixture, err)
	}
	var expectation corpusExpectation
	if err := json.Unmarshal(data, &expectation); err != nil {
		t.Fatalf("Setup: decode the expectation of %s: %v", fixture, err)
	}
	if len(expectation.Expect) == 0 {
		t.Fatalf("Setup: the expectation of %s carries no subject", fixture)
	}
	return expectation
}

// corpusManifestOf reads one fixture rendering's manifest section.
func corpusManifestOf(t *testing.T, archive *txtar.Archive) corpusManifest {
	t.Helper()
	for _, f := range archive.Files {
		if f.Name != "fixture.json" {
			continue
		}
		var manifest corpusManifest
		if err := json.Unmarshal(f.Data, &manifest); err != nil {
			t.Fatalf("Setup: decode the fixture manifest: %v", err)
		}
		return manifest
	}
	t.Fatalf("Setup: the rendering carries no fixture.json")
	return corpusManifest{}
}

// A type argument reaches the methods its parameter's constraint requires at the
// instantiation's arguments, whatever terms the constraint holds, and a value
// boxed into one interface reaches every interface an assertion on that interface
// names, so the methods each requires are retained although no expression converts
// the type to it. A type that reaches no interface keeps nothing retained.
func TestInterfaceSatisfactionRetainsWhatAConstraintAndAnAssertionReach(t *testing.T) {
	t.Parallel()
	in := inputOf(t, "structural-satisfaction.txtar", Options{})
	set := retainedSet(retainedBy(t, in, "structural-satisfaction.txtar"))

	for member, want := range map[string]bool{
		"instantiated.Close": true,
		"asserted.Name":      true,
		"unreached.Name":     false,
		"file.Path":          true,
		"rank.Less":          true,
		"tagged.Label":       true,
		"weight.Heavier":     true,
		"linked.Follow":      true,
		"coin.Boxed":         true,
	} {
		t.Run(member, func(t *testing.T) {
			ref := "go://example.com/structural#" + member
			if got := set[symbolRef(t, in, ref).ID]; got != want {
				t.Errorf("InterfaceSatisfactionDetector(structural-satisfaction.txtar) retains %s = %t, want %t (retained %v)",
					ref, got, want, refsOf(in, set))
			}
		})
	}
}

// A type only a test file converts reaches an asserted interface only while the
// tests run, so a production run holds nothing for it and the plain run holds it.
// A type a source file converts too is held by both, whichever file sorts first.
func TestInterfaceSatisfactionHoldsWhatAnAssertionReachesFromATestFileOutsideAProductionRun(t *testing.T) {
	t.Parallel()
	shared := analysisOf(t, "structural-satisfaction.txtar", Options{})
	in := inputOf(t, "structural-satisfaction.txtar", Options{})

	for _, production := range []bool{false, true} {
		held, err := shared.compute(t, production)
		if err != nil {
			t.Fatalf("Compute(structural-satisfaction.txtar, production %t) error: %v", production, err)
		}
		set := retainedSet(held)
		for member, want := range map[string]bool{"tested.Name": !production, "Shared.Name": true} {
			ref := "go://example.com/structural#" + member
			if got := set[symbolRef(t, in, ref).ID]; got != want {
				t.Errorf("Compute(structural-satisfaction.txtar, production %t) holds %s = %t, want %t",
					production, ref, got, want)
			}
		}
	}
}

// A value converted to an interface a package outside the program declares is held
// by that package, which keeps the methods of every interface a type assertion or a
// type switch case of its source names, whichever package declares it. A case of an
// expression switch asserts nothing. A value converted to the program's own
// interface keeps what that interface requires and nothing more.
func TestInterfaceSatisfactionRetainsWhatAnOutsideHolderCanAssert(t *testing.T) {
	t.Parallel()
	refs := retainedRefs(t, analysisOf(t, "interface-satisfaction-outside.txtar", Options{}), vocab.InterfaceSatisfaction)

	for _, test := range []struct {
		desc     string
		typeName string
		want     []string
	}{
		{desc: "converted by pointer", typeName: "recorder", want: qualify("example.com/assert", "recorder",
			"Accept", "Close", "Flush", "Reset", "SetDeadline", "Stop", "Write")},
		{desc: "converted by value", typeName: "stamp", want: qualify("example.com/assert", "stamp", "Flush", "Write")},
		{desc: "converted to the program's own interface", typeName: "quiet", want: qualify("example.com/assert", "quiet", "Write")},
	} {
		t.Run(test.typeName, func(t *testing.T) {
			if got := membersOf(refs, test.typeName); !slices.Equal(got, test.want) {
				t.Errorf("InterfaceSatisfactionDetector(interface-satisfaction-outside.txtar) retained, for %s (%s),\ngot  %v\nwant %v",
					test.typeName, test.desc, got, test.want)
			}
		})
	}
}

// A conversion written in a loaded consumer's file retains the target's method as
// evidence of that consumer: the record names the consumer and renders the site
// against the consumer's root, never against the target's.
func TestInterfaceSatisfactionRendersAConsumersSiteAgainstTheConsumersRoot(t *testing.T) {
	t.Parallel()
	const archive = "interface-satisfaction-consumer-site.txtar"
	shared := analysisOf(t, archive, Options{})
	found, err := shared.detect(t, vocab.InterfaceSatisfaction)
	if err != nil {
		t.Fatalf("InterfaceSatisfactionDetector(%s) = %v, want the consumer's site recorded", archive, err)
	}
	symbols := shared.inventory(t)
	refs := make(map[inventory.SymbolID]string, len(symbols))
	for i := range symbols {
		refs[symbols[i].ID] = symbols[i].Ref
	}
	var got []string
	for _, e := range found {
		got = append(got, refs[e.ID]+" "+e.Consumer+" "+e.Site.String())
	}

	want := []string{"go://example.com/target#Item.Name example.com/httpwire wire.go:10:16"}
	if !slices.Equal(got, want) {
		t.Errorf("InterfaceSatisfactionDetector(%s) recorded\ngot  %q\nwant %q", archive, got, want)
	}
}

// A type converted to error keeps each method by which it implements an interface
// holding error's method that a package outside the program declares and asserts in
// its own source, through errors.AsType, errors.As or a type switch case, exported
// or not. An interface that package never asserts, one only another package
// asserts, a type that never reaches error, and a value whose pointer alone
// implements the interface keep nothing on that account. A value handed through an
// outside interface keeps what that package asserts through errors.AsType on
// another value.
func TestInterfaceSatisfactionRetainsWhatAnOutsidePackageAssertsOnAnError(t *testing.T) {
	t.Parallel()
	refs := retainedRefs(t, analysisOf(t, "interface-satisfaction-error-assertions.txtar", Options{}), vocab.InterfaceSatisfaction)

	for _, test := range []struct {
		typeName string
		want     []string
	}{
		{typeName: "upstream", want: qualify("example.com/errs", "upstream", "Code", "Delay", "Error", "IsTransient")},
		{typeName: "note", want: qualify("example.com/errs", "note", "Show")},
		{typeName: "flaky", want: qualify("example.com/errs", "flaky", "Error")},
		{typeName: "probe", want: qualify("example.com/errs", "probe", "Error", "Report", "Retry")},
	} {
		t.Run(test.typeName, func(t *testing.T) {
			if got := membersOf(refs, test.typeName); !slices.Equal(got, test.want) {
				t.Errorf("InterfaceSatisfactionDetector(interface-satisfaction-error-assertions.txtar) retained, for %s,\ngot  %v\nwant %v",
					test.typeName, got, test.want)
			}
		})
	}
}

func TestAPublishedParameterOutsideTheTargetIsHeldByTheTypeItConverts(t *testing.T) {
	t.Parallel()
	in := inputOf(t, "published-outside-parameter.txtar", Options{PublishedAPI: true})
	found := retainedBy(t, in, "published-outside-parameter.txtar")

	read := symbolRef(t, in, "go://example.com/published#Source.Read").ID
	source := symbolRef(t, in, "go://example.com/published#Source").ID
	for i := range found {
		if found[i].ID == read && found[i].Holder == source && found[i].Site.Filename == "published.go" {
			return
		}
	}
	t.Errorf("InterfaceSatisfactionDetector(published-outside-parameter.txtar) = %+v, want Source.Read retained at Source by the promoted ReadFrom", found)
}

// A value passed as an interface-typed argument to a function declared outside the
// program keeps each method by which it implements an interface the source of the
// callee's package asserts, the interface's package standing for a call through an
// interface value. A package the callee hands the value on to is not read.
func TestInterfaceSatisfactionRetainsWhatAnOutsideCalleesPackageAsserts(t *testing.T) {
	t.Parallel()
	refs := retainedRefs(t, analysisOf(t, "interface-satisfaction-callee.txtar", Options{}), vocab.InterfaceSatisfaction)

	for _, test := range []struct {
		typeName string
		want     []string
	}{
		{typeName: "direct", want: qualify("example.com/callee", "direct", "Close", "Read")},
		{typeName: "dispatched", want: qualify("example.com/callee", "dispatched", "Close", "Read")},
		{typeName: "forwarded", want: qualify("example.com/callee", "forwarded", "Read")},
		{typeName: "drained", want: qualify("example.com/callee", "drained", "Read")},
	} {
		t.Run(test.typeName, func(t *testing.T) {
			if got := membersOf(refs, test.typeName); !slices.Equal(got, test.want) {
				t.Errorf("InterfaceSatisfactionDetector(interface-satisfaction-callee.txtar) retained, for %s,\ngot  %v\nwant %v",
					test.typeName, got, test.want)
			}
		})
	}
}

func TestUncalledMethodsWithdrawOnlyTheRetentionsThroughAProductionMethodNothingSelects(t *testing.T) {
	t.Parallel()
	const (
		called, uncalled, inTest, marker = "go://m#I.Called", "go://m#I.Uncalled", "go://m#I.InTest", "go://m#I.Marker"
		impl, empty                      = "go://m#T.Uncalled", "go://m#T.Marker"
	)
	methods := facts.InterfaceMethods([][]facts.Interface{{{
		ID:      "go://m#I",
		Methods: []inventory.SymbolID{called, uncalled, inTest, marker},
		Implementations: []facts.Implementation{{
			Concrete:     "go://m#T",
			Implementors: []inventory.SymbolID{"go://m#T.Called", impl, "go://m#T.InTest", empty},
			Empty:        []bool{false, false, false, true},
		}},
	}}})
	refs := []facts.Reference{{To: called, Kind: facts.RefCall}}
	rule := UncalledMethods(methods, refs, func(id inventory.SymbolID) bool { return id != inTest })

	if want := []Use{{From: uncalled, To: impl}}; !slices.Equal(rule.Uses, want) {
		t.Errorf("UncalledMethods().Uses = %v, want %v: only the production method nothing selects and no empty body fixes", rule.Uses, want)
	}
	retained := []Exemption{
		{ID: impl, Class: string(vocab.InterfaceSatisfaction), Via: uncalled},
		{ID: "go://m#T.Called", Class: string(vocab.InterfaceSatisfaction), Via: called},
		{ID: impl, Class: string(vocab.EncodingReflection), Via: uncalled},
	}
	if got := rule.Withdrawn(retained); !reflect.DeepEqual(got, retained[1:]) {
		t.Errorf("Withdrawn() = %v, want %v: an interface-satisfaction retention through the uncalled method alone goes", got, retained[1:])
	}
}

// A site naming net/http as another module's load reads it still retains the
// methods by which the converted type satisfies what net/http asserts, as the
// type's own reading of net/http states it.
func TestOutsideMethodsReadTheConvertedTypesOwnReading(t *testing.T) {
	t.Parallel()
	const archive = "interface-satisfaction-outside-reading.txtar"
	in := inputOf(t, archive, Options{})
	other := inputOf(t, archive, Options{})
	var recorder *types.Named
	for _, p := range in.Result.Packages {
		if obj, ok := p.Types.Scope().Lookup("Recorder").(*types.TypeName); ok && p.PkgPath == "example.com/recording" {
			recorder, _ = obj.Type().(*types.Named)
		}
	}
	foreign := other.outside[slices.IndexFunc(other.outside, func(p *types.Package) bool { return p.Path() == "net/http" })]
	if recorder == nil {
		t.Fatalf("Setup: no Recorder in %s", archive)
	}
	var names []string
	for _, method := range newOutsideAssertions(in).methods(types.NewPointer(recorder), foreign) {
		names = append(names, method.Name())
	}
	if !slices.Contains(names, "SetWriteDeadline") {
		t.Errorf("methods(*Recorder, another load's net/http) = %v, want SetWriteDeadline among them", names)
	}
}

// An interface a source reading asserts or writes, whose method is variadic in a type
// parameter or in a type its function body declares, has no counterpart in the loaded
// program, so the localizer answers false for it rather than building a signature
// without its parameter.
func TestTheLocalizerStatesNoInterfaceVariadicInWhatTheLoadedProgramLacks(t *testing.T) {
	t.Parallel()
	const src = "package lib\n\nfunc F[T any](x any) bool {\n\ttype L struct{}\n" +
		"\t_, a := x.(interface{ M(v ...T) })\n\t_, b := x.(interface{ M(v ...L) })\n\treturn a && b\n}\n"
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "/m/lib/lib.go", src, parser.SkipObjectResolution)
	if err != nil {
		t.Fatalf("Setup: parse: %v", err)
	}
	info := &types.Info{Types: make(map[ast.Expr]types.TypeAndValue)}
	if _, err := new(types.Config).Check("example.com/lib", fset, []*ast.File{file}, info); err != nil {
		t.Fatalf("Setup: check the source reading: %v", err)
	}
	loaded, err := new(types.Config).Check("example.com/lib", fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatalf("Setup: check the loaded reading: %v", err)
	}
	asserted := assertedTypes(file, info)
	if len(asserted) != 2 {
		t.Fatalf("Setup: assertedTypes = %v, want the two literals", asserted)
	}
	local := localizer{pkg: loaded}
	for _, typ := range asserted {
		t.Run(typ.String(), func(t *testing.T) {
			defer func() {
				if p := recover(); p != nil {
					t.Errorf("localizer panicked on %v: %v", typ, p)
				}
			}()
			if iface, ok := local.assertedInterface(typ); ok {
				t.Errorf("assertedInterface(%v) = %v, true, want false", typ, iface)
			}
			if iface, ok := local.iface(typ.(*types.Interface)); ok {
				t.Errorf("iface(%v) = %v, true, want false", typ, iface)
			}
		})
	}
}

// An assertion whose asserted type is a type parameter, or an interface built from
// one (x.(T), a case T, x.(getter[V]), an interface the helper declares), retains
// every method of every defined type the program declares, a type never converted
// to an interface and a generic method included.
func TestAnAssertionToATypeParameterRetainsEveryMethodOfEveryType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ archive, module, reached string }{
		{"assert-type-parameter-helper.txtar", "tpassert", "seq.Range"},
		{"switch-type-parameter-helper.txtar", "tpswitch", "seq.Range"},
		{"assert-interface-of-a-type-parameter.txtar", "tpiface", "cell.Get"},
		{"assert-local-interface-of-a-type-parameter.txtar", "tplocal", "holder.Extra"},
		{"switch-on-an-operand-of-a-type-parameter.txtar", "tpswop", "item.Read"},
		{"errors-as-value-in-a-generic.txtar", "tpasvalue", "failure.Resume"},
		{"errors-as-type-value.txtar", "tpastypevalue", "failure.Resume"},
		{"assert-slice-of-a-type-parameter.txtar", "tpslice", "item.Show"},
		{"assert-type-parameter-bound-to-a-struct-literal.txtar", "tpstructarg", "holder.P.key"},
		{"assert-type-parameter-variable-struct.txtar", "tpvarstruct", "inner.Show"},
		{"assert-type-parameter-interface-method.txtar", "tpifacemethod", "runner.Run"},
	} {
		t.Run(tc.archive, func(t *testing.T) {
			t.Parallel()
			got := retainedRefs(t, analysisOf(t, tc.archive, Options{}), vocab.InterfaceSatisfaction)
			prefix := "go://example.com/" + tc.module + "#"
			for _, want := range []string{tc.reached, "counter.Reset"} {
				if !slices.Contains(got, prefix+want) {
					t.Errorf("InterfaceSatisfactionDetector(%s) retained %v, want %s among them", tc.archive, got, want)
				}
			}
		})
	}
}

// A program that writes no assertion naming a type parameter keeps the per-site
// rule: a method no asserted interface declares stays unretained.
func TestAnAssertionNamingNoTypeParameterRetainsOnlyWhatItAsserts(t *testing.T) {
	t.Parallel()
	got := retainedRefs(t, analysisOf(t, "assert-no-type-parameter.txtar", Options{}), vocab.InterfaceSatisfaction)
	if !slices.Contains(got, "go://example.com/tpnone#seq.Range") {
		t.Errorf("InterfaceSatisfactionDetector(assert-no-type-parameter.txtar) retained %v, want seq.Range among them", got)
	}
	for _, unwanted := range []string{"seq.Spare", "counter.Reset"} {
		if slices.Contains(got, "go://example.com/tpnone#"+unwanted) {
			t.Errorf("InterfaceSatisfactionDetector(assert-no-type-parameter.txtar) retained %v, want no %s", got, unwanted)
		}
	}
}

// An assertion to a type parameter that only a test file writes retains every
// method at the method's own declaration, so the retention is production evidence
// and no method of the program reads as kept by tests alone.
func TestATestFilesAssertionToATypeParameterRetainsAsProductionEvidence(t *testing.T) {
	t.Parallel()
	shared := analysisOf(t, "assert-type-parameter-in-a-test-file.txtar", Options{})
	got := retainedRefs(t, shared, vocab.InterfaceSatisfaction)
	for _, want := range []string{"item.Run", "item.Spare", "counter.Reset"} {
		if !slices.Contains(got, "go://example.com/tptest#"+want) {
			t.Errorf("InterfaceSatisfactionDetector(assert-type-parameter-in-a-test-file.txtar) retained %v, want %s among them", got, want)
		}
	}
	for _, e := range retained(t, shared, vocab.InterfaceSatisfaction) {
		if strings.HasSuffix(e.File, "_test.go") {
			t.Errorf("InterfaceSatisfactionDetector(assert-type-parameter-in-a-test-file.txtar) held %s at %s, a test file, want the member's own declaration", e.ID, e.File)
		}
	}
}

// A generic function of the standard library whose source the load does not hold
// counts as asserting on its type parameter, so the rule fires rather than skips it.
func TestAStandardLibraryGenericWithNoSourceCountsAsAsserting(t *testing.T) {
	t.Parallel()
	std := stdAssertions{sources: (&load.Result{}).Sources(), known: make(map[string]bool)}
	fn := types.NewFunc(token.NoPos, types.NewPackage("encoding/unread", "unread"), "Read", types.NewSignatureType(nil, nil, nil, nil, nil, false))
	if !std.asserts(fn, nil) {
		t.Errorf("stdAssertions.asserts(%s) = false over a load holding no source of it, want true", fn.FullName())
	}
}

// A dependency whose source the load can no longer read whole, here one file gone
// after the load, counts as writing an assertion to a type parameter, whether a
// sibling file is still read or none is.
func TestADependencyWithAnIncompleteSourceCountsAsAsserting(t *testing.T) {
	t.Parallel()
	for _, gone := range [][]string{{"as.go"}, {"as.go", "serve.go"}} {
		t.Run(strings.Join(gone, "+"), func(t *testing.T) {
			t.Parallel()
			in := inputOf(t, "assert-type-parameter-in-a-removed-dependency-file.txtar", Options{})
			for _, name := range gone {
				if err := os.Remove(filepath.Join(in.Root, "dep", name)); err != nil {
					t.Fatalf("Setup: remove dep/%s: %v", name, err)
				}
			}
			found, err := InterfaceSatisfactionDetector(in)
			if err != nil {
				t.Fatalf("InterfaceSatisfactionDetector error: %v", err)
			}
			got := refsOf(in, retainedSet(found))
			if !slices.Contains(got, "go://example.com/tpgone#item.Run") {
				t.Errorf("InterfaceSatisfactionDetector with dep/%v removed retained %v, want item.Run among them", gone, got)
			}
		})
	}
}

// A generic of the standard library that forwards to an asserting method through a
// method value of a generic type it instantiates with its own type parameter counts
// as asserting.
func TestAStandardLibraryGenericForwardingThroughAMethodValueCountsAsAsserting(t *testing.T) {
	t.Parallel()
	const src = `package fakestd

type caster[T any] struct{}

func (caster[T]) Read(x any) T { return x.(T) }

func New[T any]() func(any) T { return caster[T]{}.Read }
`
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "fakestd.go", src, 0)
	if err != nil {
		t.Fatalf("Setup: parse: %v", err)
	}
	info := &types.Info{
		Defs: make(map[*ast.Ident]types.Object), Uses: make(map[*ast.Ident]types.Object),
		Types: make(map[ast.Expr]types.TypeAndValue), Instances: make(map[*ast.Ident]types.Instance),
	}
	pkg, err := new(types.Config).Check("fakestd", fset, []*ast.File{file}, info)
	if err != nil {
		t.Fatalf("Setup: check: %v", err)
	}
	fn, _ := pkg.Scope().Lookup("New").(*types.Func)
	std := stdAssertions{sources: (&load.Result{}).Sources(), known: make(map[string]bool)}
	if !std.asserts(fn, &load.Source{Fset: fset, Info: info, Files: []*ast.File{file}}) {
		t.Errorf("stdAssertions.asserts(%s) = false, want true: New forwards to caster[T].Read, which asserts T", fn.FullName())
	}
}

// A member a test file declares keeps the retention's production standing, so a
// production run holds it rather than counting it as a test's evidence.
func TestATestDeclaredMemberIsHeldUnderAProductionRun(t *testing.T) {
	t.Parallel()
	in := inputOf(t, "assert-type-parameter-test-declared-member.txtar", Options{})
	in.Mode = facts.Mode{Production: true}
	computed, err := Compute(in, goDetectors())
	if err != nil {
		t.Fatalf("Compute error: %v", err)
	}
	const want = "go://example.com/tptestdecl#probe.Spare"
	if got := refsOf(in, retainedSet(computed.Held)); !slices.Contains(got, want) {
		t.Errorf("Compute under a production run held %v, want %s among them", got, want)
	}
	if got := refsOf(in, retainedSet(computed.TestEvidence)); slices.Contains(got, want) {
		t.Errorf("Compute under a production run counted %s as test evidence (%v), want it held", want, got)
	}
}

// A value of a type parameter's type converted to an interface converts each type
// argument the parameter is bound to, directly, through a helper and through a chain
// of generics, so the method an assertion on the interface reaches is retained, and a
// method no assertion reaches, or of a type never converted, is not.
func TestAValueOfATypeParameterConvertedToAnInterfaceConvertsItsBindings(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ archive, module string }{
		{"boxed-in-a-generic-body.txtar", "boxbody"},
		{"boxed-by-a-helper.txtar", "boxhelper"},
		{"boxed-through-a-chain.txtar", "boxchain"},
	} {
		t.Run(tc.archive, func(t *testing.T) {
			t.Parallel()
			got := retainedRefs(t, analysisOf(t, tc.archive, Options{}), vocab.InterfaceSatisfaction)
			prefix := "go://example.com/" + tc.module + "#"
			if !slices.Contains(got, prefix+"item.Run") {
				t.Errorf("InterfaceSatisfactionDetector(%s) retained %v, want item.Run among them", tc.archive, got)
			}
			for _, unwanted := range []string{"item.Spare", "counter.Reset"} {
				if slices.Contains(got, prefix+unwanted) {
					t.Errorf("InterfaceSatisfactionDetector(%s) retained %v, want no %s", tc.archive, got, unwanted)
				}
			}
		})
	}
}

// A standard-library summary follows a generic type a factory names only in its
// result, whose method a caller then calls on the factory's result, and a method a
// generic type promotes from an embedded pointer, read from the source of each: an
// asserting Read makes both assert, and a Read that asserts nothing makes neither.
func TestAStandardLibrarySummaryFollowsInferredReceiversAndPromotedMethods(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, read string
		want       bool
	}{
		{"asserting", "func (caster[T]) Read(x any) T { return x.(T) }", true},
		{"not asserting", "func (caster[T]) Read(x any) (v T) { return }", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			src := "package fakestd\n\ntype caster[T any] struct{}\n\n" + tc.read +
				"\n\nfunc New[T any]() (v caster[T]) { return }\n\ntype Wrapper[T any] struct{ *caster[T] }\n"
			fset := token.NewFileSet()
			file, err := parser.ParseFile(fset, "fakestd.go", src, 0)
			if err != nil {
				t.Fatalf("Setup: parse: %v", err)
			}
			info := &types.Info{
				Defs: make(map[*ast.Ident]types.Object), Uses: make(map[*ast.Ident]types.Object),
				Types: make(map[ast.Expr]types.TypeAndValue), Instances: make(map[*ast.Ident]types.Instance),
				Selections: make(map[*ast.SelectorExpr]*types.Selection),
			}
			pkg, err := new(types.Config).Check("fakestd", fset, []*ast.File{file}, info)
			if err != nil {
				t.Fatalf("Setup: check: %v", err)
			}
			source := &load.Source{Fset: fset, Info: info, Files: []*ast.File{file}, Complete: true}
			std := stdAssertions{sources: (&load.Result{}).Sources(), known: make(map[string]bool)}
			fn, _ := pkg.Scope().Lookup("New").(*types.Func)
			if got := std.asserts(fn, source); got != tc.want {
				t.Errorf("stdAssertions.asserts(%s) = %t, want %t: New names caster[T] in its result", fn.FullName(), got, tc.want)
			}
			wrapper, _ := pkg.Scope().Lookup("Wrapper").Type().(*types.Named)
			if got := std.typeAsserts(wrapper, source); got != tc.want {
				t.Errorf("stdAssertions.typeAsserts(Wrapper) = %t, want %t: it promotes caster[T].Read", got, tc.want)
			}
		})
	}
}

// The member walk visits each type once, so struct aliases that each hold two pointers
// to the one before cost time linear in their number, and the embedded field at the
// leaf is kept once.
func TestTheMemberWalkVisitsEachTypeOnce(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	b.WriteString("package chain\n\ntype impl struct{}\n\ntype a0 = struct{ impl }\n")
	const depth = 48
	for i := 1; i <= depth; i++ {
		fmt.Fprintf(&b, "\ntype a%d = struct{ x, y *a%d }\n", i, i-1)
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "chain.go", b.String(), 0)
	if err != nil {
		t.Fatalf("Setup: parse: %v", err)
	}
	pkg, err := new(types.Config).Check("chain", fset, []*ast.File{file}, nil)
	if err != nil {
		t.Fatalf("Setup: check: %v", err)
	}
	walk := memberWalk{seen: make(map[types.Type]bool), held: make(map[types.Object]bool)}
	walk.structMembers(pkg.Scope().Lookup(fmt.Sprintf("a%d", depth)).Type())
	if len(walk.members) != 1 {
		t.Errorf("memberWalk kept %d members, want 1: the embedded impl field, once", len(walk.members))
	}
}
