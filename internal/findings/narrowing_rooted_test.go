package findings

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/config"
	"github.com/cplieger/deadset-go/v2/internal/edges"
	"github.com/cplieger/deadset-go/v2/internal/load"
	core "github.com/cplieger/deadset-spec/v8/suppress"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// A configuration that roots anything of this analyzer's scheme, a pattern or an
// exact reference and whether or not it matches a declaration, opens the consumer
// set: no narrowing finding is reported, every narrowing record is dormant whatever
// it matches (staleRooted), and every other kind reports as before. Without a root,
// or with an entry of another scheme only, one record is in effect and the others
// are stale (staleUnrooted). An entry with no scheme or a wildcard scheme is one the
// Go analysis reads, so it roots the run too.
// The stale records of narrowing-rooted.txtar. Without a root, every narrowing
// record but the one in effect is stale: a duplicate, one on a declaration that is
// gone, and one on each declaration that produces no narrowing finding. Under a
// root each is dormant, and only the DS1002 record on the live Local is stale.
var (
	staleUnrooted = []staleAt{
		{path: "internal/store/store.go", line: 6, mechanism: "inline", message: "inline directive for DS1501 on <symbol> matches no current finding"},
		{path: "deadset-ignore.json", line: 10, mechanism: "ignore", message: "ignore entry for DS1501 on <symbol> matches no current finding"},
		{path: "deadset-ignore.json", line: 16, mechanism: "ignore", message: "ignore entry for DS1501 on <symbol> matches no current finding"},
		{path: "deadset-ignore.json", line: 22, mechanism: "ignore", message: staleLocal + reportsDS1501 + ", withheld by an ignore entry"},
		{path: "deadset-baseline.json", line: 4, mechanism: "baseline", message: "baseline row for DS1501 on <symbol> matches no current finding"},
	}
	staleRooted = []staleAt{
		{path: "deadset-ignore.json", line: 22, mechanism: "ignore", message: staleLocal + reportsDS1501 + ", withheld by a configured root"},
	}
)

// The stale record on Local and the narrowing finding its message names beside it.
const (
	staleLocal    = "ignore entry for DS1002 on <symbol> matches no current finding"
	reportsDS1501 = ", and its declaration reports DS1501 at certain"
)

func TestAConfiguredRootWithholdsEveryNarrowingFinding(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		patterns []string
		want     []string
		stale    []staleAt
		inEffect int
	}{
		{name: "no_configured_root", want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleUnrooted, inEffect: 1},
		{name: "another_schemes_root", patterns: []string{"ts://src/a.ts#A"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleUnrooted, inEffect: 1},
		{name: "a_pattern_root", patterns: []string{"go://example.com/rooted/internal/store#Re*"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleRooted},
		{name: "a_root_with_no_scheme", patterns: []string{"example.com/elsewhere#Gone"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleRooted},
		{name: "a_root_with_a_wildcard_scheme", patterns: []string{"g?://example.com/elsewhere#Gone"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleRooted},
		{name: "an_exact_root_matching_nothing", patterns: []string{"go://example.com/elsewhere#Gone"}, want: []string{"DS1002 go://example.com/rooted/internal/store#unused"}, stale: staleRooted},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolved := applicationConfig()
			resolved.Roots.Patterns = tc.patterns
			result := computed(t, suppressed(t, "narrowing-rooted.txtar", resolved), packageEmitters())

			var got []string
			for i := range result.Findings {
				if f := &result.Findings[i]; f.Code != vocab.StaleSuppression && f.Code.Subject() == vocab.SubjectDeclaration {
					got = append(got, string(f.Code)+" "+f.Symbol.Ref)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, tc.want) {
				t.Errorf("the findings under roots %v = %v, want %v", tc.patterns, got, tc.want)
			}
			if got := staleOf(result.Stale); !slices.Equal(got, tc.stale) {
				t.Errorf("the stale suppressions under roots %v = %+v, want %+v", tc.patterns, got, tc.stale)
			}
			if result.InEffect != tc.inEffect {
				t.Errorf("the records in effect under roots %v = %d, want %d", tc.patterns, result.InEffect, tc.inEffect)
			}
		})
	}
}

// A narrowing record a configured root holds dormant keeps seeding liveness as it
// does with no root: the dead function it names, and the helper only that function
// calls, stay live either way. Without a root the record is stale, since the
// unexported function never reports DS1501; under a root it is dormant, neither
// stale nor in effect. A record of another code keeps its declaration live and is
// in effect either way.
func TestARootHeldNarrowingRecordKeepsItsMarks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		patterns []string
		stale    int
	}{
		{name: "no_configured_root", stale: 1},
		{name: "a_configured_root", patterns: []string{"go://example.com/elsewhere#Gone"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolved := applicationConfig()
			resolved.Roots.Patterns = tc.patterns
			result := computed(t, suppressed(t, "narrowing-rooted-marks.txtar", resolved), packageEmitters())
			var got []string
			for i := range result.Findings {
				if f := &result.Findings[i]; f.Code != vocab.StaleSuppression && f.Code.Subject() == vocab.SubjectDeclaration {
					got = append(got, string(f.Code)+" "+f.Symbol.Ref)
				}
			}
			if len(got) != 0 {
				t.Errorf("the findings under roots %v = %v, want none: the records keep unused, helper and kept live", tc.patterns, got)
			}
			if len(result.Stale) != tc.stale || result.InEffect != 1 {
				t.Errorf("under roots %v: %d stale and %d in effect, want %d stale and 1 in effect (the record on kept)",
					tc.patterns, len(result.Stale), result.InEffect, tc.stale)
			}
		})
	}
}

// A configured root changes what the pass publishes and nothing it computes: one
// rooted target computed with [pass.publish] on and forced off, root matching, records
// and dials unchanged, has the same edge evaluations, their pending findings and
// component identifiers included, the same withheld findings less the narrowing
// kinds', the same stale records, dormant records and counts, and the same listing
// of every component a remaining finding names. Published, the findings are the
// unpublished ones less the narrowing kinds', which the root withheld.
func TestPublicationIsTheOnlyThingAConfiguredRootChanges(t *testing.T) {
	t.Parallel()
	rooted := []string{"go://example.com/elsewhere#Gone"}
	for _, tc := range []struct {
		name, archive string
		input         func(t *testing.T, archive string, resolved config.Config) *Input
	}{
		{name: "a_narrowing_candidate_on_an_edge", archive: "selfcheck-edges.txtar", input: edgedInput},
		{name: "a_reference_declared_per_platform", archive: "selfcheck-edges-per-platform.txtar", input: perPlatformInput},
		{name: "an_effective_record_and_a_certain_control", archive: "narrowing-rooted.txtar", input: suppressed},
		{name: "a_record_on_a_dead_declaration", archive: "narrowing-rooted-marks.txtar", input: suppressed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolved := applicationConfig()
			resolved.Roots.Patterns = rooted
			resolved.Reporters.CascadeFull = true
			off := publishing(t, tc.input(t, tc.archive, resolved), false)
			on := publishing(t, tc.input(t, tc.archive, resolved), true)

			if !reflect.DeepEqual(on.Evaluations, off.Evaluations) {
				t.Errorf("the edge evaluations published = %v, want the unpublished %v", pendingOf(on.Evaluations), pendingOf(off.Evaluations))
			}
			if want := withoutNarrowing(off.Findings); !reflect.DeepEqual(on.Findings, want) {
				t.Errorf("the findings published = %v, want the unpublished less the narrowing kinds' %v", summary(on.Findings), summary(want))
			}
			if want := withoutNarrowing(off.Withheld); !reflect.DeepEqual(on.Withheld, want) {
				t.Errorf("the withheld findings published = %v, want the unpublished less the narrowing kinds' %v", summary(on.Withheld), summary(want))
			}
			removed := slices.Concat(narrowingOf(off.Findings), narrowingOf(off.Withheld))
			if !reflect.DeepEqual(on.RootWithheld, removed) {
				t.Errorf("the root withheld %v, want the unpublished narrowing findings %v", summary(on.RootWithheld), summary(removed))
			}
			if !reflect.DeepEqual(on.Stale, off.Stale) || !reflect.DeepEqual(on.Dormant, off.Dormant) || on.InEffect != off.InEffect || on.Reasons != off.Reasons {
				t.Errorf("the ledger published differs from the unpublished one: stale %+v and %+v, dormant %+v and %+v, in effect %d and %d",
					on.Stale, off.Stale, on.Dormant, off.Dormant, on.InEffect, off.InEffect)
			}
			for id, members := range on.Members {
				if !reflect.DeepEqual(members, off.Members[id]) {
					t.Errorf("component %s lists %v published and %v unpublished", id, members, off.Members[id])
				}
			}
			for i := range on.Findings {
				if id := on.Findings[i].Component.ID; on.Members[id] == nil {
					t.Errorf("the published listing drops component %s, which %s names", id, on.Findings[i].Symbol.Ref)
				}
			}
		})
	}
}

// publishing is [Compute] over in with [pass.publish] on or forced off.
func publishing(t *testing.T, in *Input, publish bool) Result {
	t.Helper()

	a, err := newPass(in)
	if err != nil {
		t.Fatalf("Setup: newPass() = %v", err)
	}
	a.unpublished = !publish
	result, err := a.compute(packageEmitters())
	if err != nil {
		t.Fatalf("compute() = error %v, want the findings of the pass", err)
	}
	return result
}

// edgedInput is the input of an archive carrying its own edges document.
func edgedInput(t *testing.T, archive string, resolved config.Config) *Input {
	t.Helper()

	dir := extract(t, archive)
	in := inputOfDir(t, dir, resolved, Consumers{})
	declared, err := edges.Read(t.Context(), dir)
	if err != nil {
		t.Fatalf("Setup: edges.Read: %v", err)
	}
	in.Edges = declared
	return in
}

// perPlatformInput is the input of selfcheck-edges-per-platform.txtar on linux and
// windows, with edges on Generated and Other, each declared once per platform.
func perPlatformInput(t *testing.T, archive string, resolved config.Config) *Input {
	t.Helper()

	dir := extract(t, archive)
	const document = `{"description": "Two edges on functions declared per platform.", "edges": {
  "wire/Generated": {"because": "generated", "provides": "go://example.com/perplatform#Generated", "used_by": "ts://@example/web/src/wire.ts#Generated"},
  "wire/Other": {"because": "generated", "provides": "go://example.com/perplatform#Other", "used_by": "ts://@example/web/src/wire.ts#Other"}}}`
	if err := os.WriteFile(filepath.Join(dir, "deadset-edges.json"), []byte(document), 0o600); err != nil {
		t.Fatalf("Setup: write the edges document: %v", err)
	}
	in := inputOfDir(t, dir, resolved, Consumers{},
		load.Configuration{ID: "linux-amd64", OS: "linux", Arch: "amd64"},
		load.Configuration{ID: "windows-amd64", OS: "windows", Arch: "amd64"})
	declared, err := edges.Read(t.Context(), dir)
	if err != nil {
		t.Fatalf("Setup: edges.Read: %v", err)
	}
	in.Edges = declared
	return in
}

// withoutNarrowing is every finding of found but the narrowing kinds', in order.
func withoutNarrowing(found []Finding) []Finding {
	return slices.DeleteFunc(slices.Clone(found), func(f Finding) bool { return narrowingCode(f.Code) })
}

// narrowingOf is every finding of found of a narrowing kind, in order.
func narrowingOf(found []Finding) []Finding {
	return slices.DeleteFunc(slices.Clone(found), func(f Finding) bool { return !narrowingCode(f.Code) })
}

// The root hold is per language: a go:// narrowing record is dormant exactly when the
// configuration names a root the Go analysis reads, and a ts:// record of the same
// code is never decided here, whichever languages are rooted. Unrooted for Go, the
// record of Local's finding is in effect, and its duplicate, the record on Read and
// the record on Gone are stale; rooted, all four are dormant. The DS1002 control on
// the live Local is stale either way.
func TestTheRootHoldIsPerLanguage(t *testing.T) {
	t.Parallel()
	const (
		ignore  = "deadset-ignore.json"
		control = 9
	)
	goStale := []int{5, 6, 7, control}
	for _, tc := range []struct {
		name     string
		patterns []string
		stale    []int
		inEffect int
	}{
		{name: "neither_rooted", stale: goStale, inEffect: 1},
		{name: "ts_rooted", patterns: []string{"ts://@example/web/src/a.ts#A"}, stale: goStale, inEffect: 1},
		{name: "go_rooted", patterns: []string{"go://example.com/elsewhere#Gone"}, stale: []int{control}},
		{name: "both_rooted", patterns: []string{"go://example.com/elsewhere#Gone", "ts://@example/web/src/a.ts#A"}, stale: []int{control}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resolved := applicationConfig()
			resolved.Roots.Patterns = tc.patterns
			result := computed(t, suppressed(t, "narrowing-rooted-schemes.txtar", resolved), packageEmitters())
			var lines []int
			for i := range result.Stale {
				if stale := &result.Stale[i]; stale.Position.Path == ignore {
					lines = append(lines, stale.Position.Line)
				}
				if strings.HasPrefix(result.Stale[i].Entry.Symbol, "ts://") {
					t.Errorf("the ts:// record is reported stale under roots %v, want it left to its own analyzer", tc.patterns)
				}
			}
			if !slices.Equal(lines, tc.stale) || result.InEffect != tc.inEffect {
				t.Errorf("under roots %v: stale at lines %v and %d in effect, want %v and %d", tc.patterns, lines, result.InEffect, tc.stale, tc.inEffect)
			}
			for i := range result.Dormant {
				if strings.HasPrefix(result.Dormant[i].Symbol, "ts://") {
					t.Errorf("the ts:// record is dormant under roots %v, want it left to its own analyzer", tc.patterns)
				}
			}
			if rooted := len(tc.stale) == 1; rooted != (len(result.Dormant) == 4) {
				t.Errorf("under roots %v: %d dormant records %+v, want the four go:// narrowing records dormant exactly when Go is rooted",
					tc.patterns, len(result.Dormant), result.Dormant)
			}
		})
	}
}

// A dormant record names what holds it as the ledger's own decision found it: the
// configured root for a code the root holds, the withholding of the finding it
// claims, or the severity of its code. Two declarations share one reference at
// two paths, so the record bound to the one with no finding is held by severity,
// not by the other declaration's withholding.
func TestADormantRecordNamesWhatHoldsIt(t *testing.T) {
	t.Parallel()
	const ref = "go://example.com/app#F"
	would := []core.Finding{
		{Code: vocab.UnusedExported, SymbolKind: "function", Ref: ref, Path: "f_linux.go", Decl: "f_linux.go:3:6", ID: "f_linux.go:3:6", Withheld: core.WithheldByTypeError},
		{Code: vocab.UnnecessaryExport, SymbolKind: "function", Ref: "go://example.com/app#G", Path: "g.go", Decl: "g.go:3:6", ID: "g.go:3:6", Withheld: core.WithheldByConfiguredRoot},
	}
	entry := func(code vocab.Code, symbol, path, bound string, line int) core.Record {
		return core.Record{Code: code, Symbol: symbol, Path: path, Reason: "kept", Bound: bound, Mechanism: core.Ignore, Site: core.Site{Path: "deadset-ignore.json", Line: line, Column: 3}}
	}
	in := &pass{Input: &Input{Marks: []core.Record{
		entry(vocab.UnusedExported, ref, "f_windows.go", "f_windows.go:3:6", 2),
		entry(vocab.UnusedExported, ref, "f_linux.go", "f_linux.go:3:6", 3),
		entry(vocab.UnnecessaryExport, "go://example.com/app#G", "g.go", "g.go:3:6", 4),
	}}, openConsumers: true}
	ledger := core.Decide(in.Marks, would, &core.Dials{
		Allows: func(code vocab.Code) bool { return code == vocab.UnusedExported },
		Holds:  in.holdsCode,
	})
	var got []core.Withholding
	for _, record := range in.dormant(ledger) {
		got = append(got, record.Held)
	}
	if want := []core.Withholding{core.WithheldBySeverity, core.WithheldByTypeError, core.WithheldByConfiguredRoot}; !slices.Equal(got, want) {
		t.Errorf("the dormant records are held by %q, want %q", got, want)
	}
}
