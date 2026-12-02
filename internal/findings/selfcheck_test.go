package findings

import (
	"errors"
	"go/token"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/config"
	"github.com/cplieger/deadset-go/v2/internal/facts"
	"github.com/cplieger/deadset-go/v2/internal/liveness"
	"github.com/cplieger/deadset-go/v2/internal/roots"
	"github.com/cplieger/deadset-go/v2/internal/suppress"
	"github.com/cplieger/deadset-spec/v8/report"
	core "github.com/cplieger/deadset-spec/v8/suppress"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// suppressed is the harness input over one archive with the target's three
// suppression documents read and the sweep run again with their marks, which is the
// pipeline a suppression needs: a mark makes its symbol live before the sweep, so
// the sweep the self-check kinds read is not the one a run with no suppression makes.
func suppressed(t *testing.T, archive string, resolved config.Config) *Input {
	t.Helper()

	dir := extract(t, archive)
	in := inputOfDir(t, dir, resolved, Consumers{})
	one := in.Per.(configs)[0]

	inline, inlineRefused, err := suppress.Inline(1, func(int) (*suppress.Configuration, error) {
		return &suppress.Configuration{Result: one.Result, Resolve: one.Resolve, Symbols: one.Symbols}, nil
	})
	if err != nil {
		t.Fatalf("Setup: suppress.Inline(%s): %v", archive, err)
	}
	entries, entryRefused, err := suppress.IgnoreFile(filepath.Join(dir, core.IgnoreFileName), one.Symbols)
	if err != nil {
		t.Fatalf("Setup: suppress.IgnoreFile(%s): %v", archive, err)
	}
	rows, rowRefused, err := suppress.Baseline(filepath.Join(dir, core.BaselineFileName), one.Symbols)
	if err != nil {
		t.Fatalf("Setup: suppress.Baseline(%s): %v", archive, err)
	}

	in.Marks = slices.Concat(inline, entries, rows)
	in.Refusals = slices.Concat(inlineRefused, entryRefused, rowRefused)
	swept, unmarked := liveness.Of(in.Merged).Sweeps(&liveness.SweepPolicy{
		Exempt: in.Exempt,
		Marked: suppress.Marked(Seeding(in.Config, in.Marks)),
		Mode:   facts.Mode{Production: true},
	})
	in.Sweep, in.Unmarked = &swept, unmarked
	return in
}

// The sentences a stale record of these fixtures reports, one per mechanism, and
// for a record whose declaration reports another code, one naming that code, each
// with the record's own subject at <symbol> ([staleMessage]).
const (
	staleInline          = "inline directive for DS1002 on <symbol> matches no current finding"
	staleIgnore          = "ignore entry for DS1001 on <symbol> matches no current finding"
	staleIgnoreReports   = staleIgnore + ", and its declaration reports DS1501 at certain"
	staleBaseline        = "baseline row for DS1001 on <symbol> matches no current finding"
	staleBaselineReports = staleBaseline + ", and its declaration reports DS1501 at certain"
)

// staleAt is one stale-suppression finding as a test names it: where it is, which
// mechanism held the record, and the sentence it reports.
type staleAt struct {
	path      string
	mechanism string
	message   string
	line      int
}

// staleFindings is every stale suppression one pass over in with emitters reports, in
// the order reported.
func staleFindings(t *testing.T, in *Input, emitters map[vocab.Code]Emitter) []staleAt {
	t.Helper()

	return staleOf(computed(t, in, orPackage(emitters)).Stale)
}

// staleOf names every stale suppression of a list as a test names it.
func staleOf(stale []report.StaleSuppression) []staleAt {
	named := make([]staleAt, 0, len(stale))
	for i := range stale {
		named = append(named, staleAt{
			path:      stale[i].Position.Path,
			line:      stale[i].Position.Line,
			mechanism: stale[i].Mechanism,
			message:   staleMessage(&stale[i]),
		})
	}
	return named
}

// staleMessage is the message of one stale suppression with the subject it names,
// which must be its own, written <symbol>.
func staleMessage(stale *report.StaleSuppression) string {
	return strings.Replace(stale.Message, " on "+stale.Symbol+" ", " on <symbol> ", 1)
}

// staleAtSite is the stale suppression reported at one site.
func staleAtSite(t *testing.T, stale []report.StaleSuppression, path string, line int) report.StaleSuppression {
	t.Helper()

	for i := range stale {
		if stale[i].Position.Path == path && stale[i].Position.Line == line {
			return stale[i]
		}
	}
	t.Fatalf("the pass reports no stale suppression at %s:%d: it reports %+v", path, line, stale)
	return report.StaleSuppression{}
}

// totalsOf is the two suppression counts of one pass over in with emitters.
func totalsOf(t *testing.T, in *Input, emitters map[vocab.Code]Emitter) (inEffect, reasons int) {
	t.Helper()

	result := computed(t, in, orPackage(emitters))
	return result.InEffect, result.Reasons
}

// orPackage is emitters, or every kind of the package where it names none: a record
// is decided against the findings the kinds produce.
func orPackage(emitters map[vocab.Code]Emitter) map[vocab.Code]Emitter {
	if emitters == nil {
		return packageEmitters()
	}
	return emitters
}

func TestStaleSuppressionsReportsEveryRecordAtEveryMechanismTheMarkHeldNothingBackFor(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-stale.txtar", applicationConfig())

	want := []staleAt{
		{path: "main.go", line: 5, mechanism: "inline", message: staleInline},
		{path: "main.go", line: 11, mechanism: "inline", message: staleInline},
		{path: core.IgnoreFileName, line: 10, mechanism: "ignore", message: staleIgnoreReports},
		{path: core.IgnoreFileName, line: 16, mechanism: "ignore", message: staleIgnore},
		{path: core.BaselineFileName, line: 10, mechanism: "baseline", message: staleBaselineReports},
	}
	if got := staleFindings(t, in, nil); !slices.Equal(got, want) {
		t.Errorf("StaleSuppressions() = %+v, want %+v", got, want)
	}
}

func TestStaleSuppressionsCarriesTheRecordAsWritten(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-stale.txtar", applicationConfig())

	stale := computed(t, in, packageEmitters()).Stale
	if len(stale) == 0 {
		t.Fatal("the pass reports no stale suppression, want the fixture's stale records")
	}
	for i := range stale {
		if stale[i].Code != vocab.StaleSuppression {
			t.Errorf("the pass reports a stale suppression under %s, want %s", stale[i].Code, vocab.StaleSuppression)
		}
	}

	// The record of the entry no declaration answers names the reference the entry
	// spells, and the record of the directive that bound nothing names the file that
	// holds it, because no declaration answered either.
	entry := staleAtSite(t, stale, core.IgnoreFileName, 16)
	if entry.Symbol != "go://example.com/selfcheck#Vanished" {
		t.Errorf("the record of the unanswered entry names %q, want the reference the entry spells", entry.Symbol)
	}
	if want := (report.SuppressionEntry{
		Code:   "DS1001",
		Symbol: "go://example.com/selfcheck#Vanished",
		Path:   "main.go",
		Reason: "stale: no declaration answers this reference",
	}); entry.Entry != want {
		t.Errorf("the record of the unanswered entry carries %+v, want %+v", entry.Entry, want)
	}
	directive := staleAtSite(t, stale, "main.go", 11)
	if directive.Symbol != "go://example.com/selfcheck#main.go:file" {
		t.Errorf("the record of the directive that bound nothing names %q, want the file form of main.go",
			directive.Symbol)
	}
}

func TestTotalsCountsBoundRecordsInEffectAndEveryReasonOnce(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-stale.txtar", applicationConfig())

	// In effect: the directive above quiet, the entry naming Dropped and the row
	// naming gap, each bound to a declaration the sweep would otherwise report.
	// Reasons: three directives, three entries and two rows, each carrying one
	// reason whatever the number of records it produced.
	inEffect, reasons := totalsOf(t, in, nil)
	if inEffect != 3 || reasons != 8 {
		t.Errorf("Totals() = %d in effect and %d reasons, want 3 and 8", inEffect, reasons)
	}
}

func TestStaleSuppressionsLeavesARecordDormantWhoseCodeTheConfigurationSilences(t *testing.T) {
	t.Parallel()
	resolved := applicationConfig()
	resolved.Severity = map[string]vocab.Severity{"DS1002": vocab.Allow}
	in := suppressed(t, "selfcheck-stale.txtar", resolved)

	// The three records naming DS1002 that bound a declaration are dormant: the two
	// inline ones above loud and quiet, and the baseline row naming gap. The
	// directive above a blank line bound nothing, so nothing silenced it and it is
	// stale whatever the severity map holds.
	want := []staleAt{
		{path: "main.go", line: 11, mechanism: "inline", message: staleInline},
		{path: core.IgnoreFileName, line: 10, mechanism: "ignore", message: staleIgnoreReports},
		{path: core.IgnoreFileName, line: 16, mechanism: "ignore", message: staleIgnore},
		{path: core.BaselineFileName, line: 10, mechanism: "baseline", message: staleBaselineReports},
	}
	if got := staleFindings(t, in, nil); !slices.Equal(got, want) {
		t.Errorf("StaleSuppressions() with DS1002 allowed = %+v, want %+v", got, want)
	}
	if inEffect, _ := totalsOf(t, in, nil); inEffect != 1 {
		t.Errorf("Totals() with DS1002 allowed = %d in effect, want 1: a dormant record is in effect for nothing",
			inEffect)
	}
}

func TestStaleSuppressionsLeavesARecordDormantBelowTheConfiguredMinimumConfidence(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]struct {
		minimum  vocab.Class
		inEffect int
	}{
		"a minimum the finding reaches":      {minimum: vocab.Possible, inEffect: 1},
		"a minimum the finding cannot reach": {minimum: vocab.Probable, inEffect: 0},
		"the highest minimum there is":       {minimum: vocab.Certain, inEffect: 0},
	} {
		t.Run(name, func(t *testing.T) {
			resolved := libraryConfig()
			resolved.Analysis.MinConfidence = held.minimum
			in := suppressed(t, "selfcheck-dormant.txtar", resolved)

			if got := staleFindings(t, in, nil); len(got) != 0 {
				t.Errorf("StaleSuppressions() under %s = %+v, want no finding: the record bound a candidate",
					name, got)
			}
			if inEffect, reasons := totalsOf(t, in, nil); inEffect != held.inEffect || reasons != 1 {
				t.Errorf("Totals() under %s = %d in effect and %d reasons, want %d and 1",
					name, inEffect, reasons, held.inEffect)
			}
		})
	}
}

func TestStaleSuppressionsKeepsARecordNamingARetiredCodeStale(t *testing.T) {
	t.Parallel()
	resolved := applicationConfig()
	// DS1499 is a code no live kind carries, so nothing reports under it and no
	// severity key can name it: a record naming one is silenced by nothing and can
	// match nothing.
	in := suppressed(t, "selfcheck-dormant.txtar", resolved)
	for i := range in.Marks {
		in.Marks[i].Code = "DS1499"
	}
	if got := staleFindings(t, in, nil); len(got) != 1 {
		t.Errorf("StaleSuppressions() over a record naming a code no live kind carries = %+v, want one stale record", got)
	}
}

func TestStaleSuppressionsCollapsesTheRecordsAtOneSiteIntoOneFindingNamingEveryCode(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-collapse.txtar", applicationConfig())
	const collapsedCodes = "inline directive for DS1001 and DS1501 on <symbol> matches no current finding"

	want := []staleAt{
		{path: "main.go", line: 5, mechanism: "inline", message: collapsedCodes},
		{path: "main.go", line: 9, mechanism: "inline", message: staleInline},
	}
	if got := staleFindings(t, in, nil); !slices.Equal(got, want) {
		t.Errorf("StaleSuppressions() = %+v, want %+v: four records at two sites are two findings", got, want)
	}
	// A reason is written once per directive whatever the number of records the
	// directive produced, so the four records of this fixture are two reasons.
	if _, reasons := totalsOf(t, in, nil); reasons != 2 {
		t.Errorf("Totals() = %d reasons over four records at two sites, want 2", reasons)
	}
}

func TestTheRefusalKindsReportEachRefusalAsTheSuppressionWasWritten(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-stale.txtar", applicationConfig())
	in.Refusals = []core.Refusal{
		{
			Reported:  vocab.SuppressionWithoutReason,
			Code:      "DS1001",
			Path:      "main.go",
			Site:      directiveSite(position("main.go", 21, 1)),
			Mechanism: core.Inline,
		},
		{
			Reported:  vocab.UnscopedIgnoreEntry,
			Code:      "DS1002",
			Symbol:    "go://example.com/selfcheck#Dropped",
			Reason:    "an entry naming a symbol and no path",
			Site:      siteOf(position(core.IgnoreFileName, 4, 5)),
			Mechanism: core.Ignore,
		},
	}

	// Each kind reports the refusals of its own code and no other, which is what
	// lets both stand in the emitters table.
	reasonless := oneRefusal(t, suppressionsWithoutReason, in, vocab.SuppressionWithoutReason)
	switch {
	case reasonless.Message != "inline directive for DS1001 on go://example.com/selfcheck#main.go:file carries no reason":
		t.Errorf("SuppressionsWithoutReason() reports %q, want the sentence naming the mechanism, the code and the subject",
			reasonless.Message)
	case reasonless.Details.Mechanism != "inline":
		t.Errorf("SuppressionsWithoutReason() names mechanism %q, want inline", reasonless.Details.Mechanism)
	case reasonless.Details.Entry == nil || reasonless.Details.Entry.Reason != "":
		t.Errorf("SuppressionsWithoutReason() carries %+v, want the record with its reason empty", reasonless.Details.Entry)
	case reasonless.Symbol.Ref != "go://example.com/selfcheck#main.go:file":
		t.Errorf("SuppressionsWithoutReason() names %q, want the file form of the file that holds the directive",
			reasonless.Symbol.Ref)
	}

	unscoped := oneRefusal(t, unscopedEntries, in, vocab.UnscopedIgnoreEntry)
	switch {
	case unscoped.Message != "ignore entry for DS1002 on go://example.com/selfcheck#Dropped names a symbol and no path":
		t.Errorf("UnscopedEntries() reports %q, want the sentence naming the mechanism, the code and the subject",
			unscoped.Message)
	case unscoped.Details.Entry == nil || unscoped.Details.Entry.Path != "":
		t.Errorf("UnscopedEntries() carries %+v, want the record with its path empty", unscoped.Details.Entry)
	case unscoped.Symbol.Ref != "go://example.com/selfcheck#Dropped":
		t.Errorf("UnscopedEntries() names %q, want the reference the entry spells", unscoped.Symbol.Ref)
	}
}

// oneRefusal is the one finding a refusal kind reports about an input holding one
// refusal of its code, and fails the test where it reports anything else.
func oneRefusal(t *testing.T, emit Emitter, in *Input, code vocab.Code) draft {
	t.Helper()

	found, err := emit(mustPass(t, in))
	if err != nil {
		t.Fatalf("the %s emitter = _, %v, want one finding per refusal of its code", code, err)
	}
	if len(found) != 1 {
		t.Fatalf("the %s emitter reported %d findings, want 1: %+v", code, len(found), draftSummary(found))
	}
	if found[0].Code != code {
		t.Fatalf("the %s emitter reports %s", code, found[0].Code)
	}
	return found[0]
}

func TestAnEntryLackingBothItsReasonAndItsPathIsTwoFindingsAtOnePosition(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-stale.txtar", applicationConfig())
	site := position(core.IgnoreFileName, 4, 5)
	refusal := core.Refusal{
		Code:      "DS1002",
		Symbol:    "go://example.com/selfcheck#Dropped",
		Site:      siteOf(site),
		Mechanism: core.Ignore,
	}
	refusal.Reported = vocab.SuppressionWithoutReason
	in.Refusals = []core.Refusal{refusal}
	refusal.Reported = vocab.UnscopedIgnoreEntry
	in.Refusals = append(in.Refusals, refusal)

	result := computed(t, in, map[vocab.Code]Emitter{
		vocab.SuppressionWithoutReason: suppressionsWithoutReason,
		vocab.UnscopedIgnoreEntry:      unscopedEntries,
	})

	want := []vocab.Code{vocab.SuppressionWithoutReason, vocab.UnscopedIgnoreEntry}
	if got := codesOf(result.Findings); !slices.Equal(got, want) {
		t.Fatalf("the pass over one entry breaking two rules of the grammar reports %v, want %v: the two checks are separate and both run",
			got, want)
	}
	for i := range result.Findings {
		if at := result.Findings[i].Position; at.Path != site.Filename || at.Line != site.Line || at.Column != site.Column {
			t.Errorf("%s reports at %s:%d:%d, want %s:%d:%d: both findings are about the one record",
				result.Findings[i].Code, at.Path, at.Line, at.Column, site.Filename, site.Line, site.Column)
		}
	}
}

func TestADirectiveNamingTwoCodesAndNoReasonIsOneFindingPerCodeAtOnePosition(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-stale.txtar", applicationConfig())
	site := position("main.go", 21, 1)
	refusal := core.Refusal{
		Reported:  vocab.SuppressionWithoutReason,
		Path:      "main.go",
		Site:      directiveSite(site),
		Mechanism: core.Inline,
	}
	refusal.Code = "DS1001"
	in.Refusals = []core.Refusal{refusal}
	refusal.Code = "DS1002"
	in.Refusals = append(in.Refusals, refusal)

	result := computed(t, in, map[vocab.Code]Emitter{vocab.SuppressionWithoutReason: suppressionsWithoutReason})

	// One directive is one record per code it names, and a reader is told which of
	// them is now unsuppressed, so the two records are two findings at the one
	// position the directive is written on.
	want := []string{"DS1001", "DS1002"}
	got := make([]string, 0, len(result.Findings))
	for i := range result.Findings {
		one := &result.Findings[i]
		if one.Details.Entry == nil {
			t.Fatalf("%s at %s:%d carries no record, want the record the directive names",
				one.Code, one.Position.Path, one.Position.Line)
		}
		got = append(got, string(one.Details.Entry.Code))
		switch {
		case one.Code != vocab.SuppressionWithoutReason:
			t.Errorf("the pass reports %s, want every record under %s", one.Code, vocab.SuppressionWithoutReason)
		case one.Position.Path != site.Filename || one.Position.Line != site.Line ||
			one.Position.Column != site.Column:
			t.Errorf("the record of %s is sited at %s:%d:%d, want %s:%d:%d, the position the directive is written on",
				one.Details.Entry.Code, one.Position.Path, one.Position.Line, one.Position.Column,
				site.Filename, site.Line, site.Column)
		case one.Message != written(core.Inline)+" for "+string(one.Details.Entry.Code)+" on "+one.Symbol.Ref+" carries no reason":
			t.Errorf("the record of %s reports %q, want the sentence naming the mechanism, that code and the subject",
				one.Details.Entry.Code, one.Message)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("the pass over one reasonless directive naming two codes reports the records %v, want %v: each code the directive names is a record of its own",
			got, want)
	}
}

func TestTheRefusalKindsRefuseARefusalUnderACodeTheGrammarDoesNotReport(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-stale.txtar", applicationConfig())
	in.Refusals = []core.Refusal{{
		Reported:  vocab.StaleSuppression,
		Code:      "DS1001",
		Path:      "main.go",
		Site:      directiveSite(position("main.go", 5, 1)),
		Mechanism: core.Inline,
	}}

	if _, err := suppressionsWithoutReason(mustPass(t, in)); !errors.Is(err, errEmitter) {
		t.Errorf("SuppressionsWithoutReason() over a refusal reported under %s = %v, want an error satisfying errors.Is(err, errEmitter)",
			vocab.StaleSuppression, err)
	}
}

func TestUnmatchedRootsReportsEveryConfiguredStringAsTheConfigurationSpellsIt(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-stale.txtar", applicationConfig())
	in.Unmatched = []roots.Unmatched{
		{Source: "go://example.com/selfcheck#Vanished"},
		{Source: "go://example.com/selfcheck#Vanish*"},
	}

	// Through the framework, and two strings the configuration spells at one document
	// position are two findings: the run cannot name the line a root is written on,
	// and a row is identified by the record it reports rather than by that position.
	found := computed(t, in, map[vocab.Code]Emitter{vocab.UnmatchedRoot: unmatchedRoots}).Findings
	if len(found) != 2 {
		t.Fatalf("the unmatched-root kind reported %d findings, want 2: %+v", len(found), summary(found))
	}
	for i, want := range []struct {
		ref     string
		message string
	}{
		// The canonical key orders two findings at one position by the reference each
		// names, which is what tells the rows of one document apart.
		{ref: "go://example.com/selfcheck#Vanish*", message: "configured root pattern go://example.com/selfcheck#Vanish* matches no symbol of the inventory"},
		{ref: "go://example.com/selfcheck#Vanished", message: "configured root go://example.com/selfcheck#Vanished matches no symbol of the inventory"},
	} {
		one := found[i]
		switch {
		case one.Code != vocab.UnmatchedRoot:
			t.Errorf("UnmatchedRoots() reports %s, want %s", one.Code, vocab.UnmatchedRoot)
		case one.Symbol.Ref != want.ref || one.Symbol.Name != want.ref:
			t.Errorf("UnmatchedRoots() names %q and %q, want the configured string %q twice",
				one.Symbol.Ref, one.Symbol.Name, want.ref)
		case one.Symbol.Kind != rootSubject:
			t.Errorf("UnmatchedRoots() names the subject %q, want %q", one.Symbol.Kind, rootSubject)
		case one.Message != want.message:
			t.Errorf("UnmatchedRoots() reports %q, want %q", one.Message, want.message)
		case one.Severity != vocab.Deny:
			t.Errorf("UnmatchedRoots() reports at %s, want %s: the kind is fixed on at deny", one.Severity, vocab.Deny)
		case one.Position.Path != configurationDocument || one.Position.Line != 1 || one.Position.Column != 1:
			t.Errorf("UnmatchedRoots() sites the finding at %s:%d:%d, want %s:1:1",
				one.Position.Path, one.Position.Line, one.Position.Column, configurationDocument)
		}
	}
}

// A configured string holding a line break or a colon and a space keeps its
// reference as written and is named as a text line can carry it.
func TestUnmatchedRootsNamesAStringATextLineCannotCarryAsItCan(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-stale.txtar", applicationConfig())
	source := "go://example.com/selfcheck#Gone:\n  then: lost"
	in.Unmatched = []roots.Unmatched{{Source: source}}

	found := computed(t, in, map[vocab.Code]Emitter{vocab.UnmatchedRoot: unmatchedRoots}).Findings
	const name = "go://example.com/selfcheck#Gone:then:lost"
	if len(found) != 1 || found[0].Symbol.Ref != source || found[0].Symbol.Name != name ||
		found[0].Message != "configured root "+name+" matches no symbol of the inventory" {
		t.Errorf("the unmatched-root kind over %q reported %+v, want one finding with that reference, named %q", source, summary(found), name)
	}
}

func TestCheckMessageRefusesANameATextLineCannotCarry(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"a\nb", "a\r\nb", "a: b", "1 of 1 ([len(`a\n\tb`)]int)"} {
		found := &Finding{Code: vocab.UnusedResult, Symbol: Subject{Name: name}, Message: "result " + name + " of function f is discarded"}
		if err := checkMessage(found); !errors.Is(err, errEmitter) {
			t.Errorf("checkMessage(name %q) = %v, want an errEmitter refusal", name, err)
		}
	}
}

func TestAMarkOnADeadComponentsRootLeavesTheSymbolsOnlyThatRootReferencesUnreported(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-seed.txtar", applicationConfig())
	result := computed(t, in, declarationEmitters())

	for _, name := range []string{"root", "helper", "deeper"} {
		if slices.Contains(namesUnder(result.Findings, vocab.UnusedUnexported), name) {
			t.Errorf("the pass reports %s, want nothing: the mark on root seeds the closure through it", name)
		}
	}
	if got := staleFindings(t, in, declarationEmitters()); len(got) != 0 {
		t.Errorf("StaleSuppressions() = %+v, want nothing: the mark held the component back", got)
	}
	if inEffect, _ := result.InEffect, result.Reasons; inEffect != 1 {
		t.Errorf("Totals() = %d in effect, want 1", inEffect)
	}
}

func TestWithoutTheMarkTheDeadComponentsRootIsReportedAndTheComponentFalls(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-seed.txtar", applicationConfig())
	// The same input with the mark withdrawn, which is the run a maintainer makes
	// after deleting the directive.
	in.Marks = nil
	swept := liveness.Of(in.Merged).Sweep(&liveness.SweepPolicy{Exempt: in.Exempt, Mode: facts.Mode{Production: true}})
	in.Sweep = &swept

	result := computed(t, in, declarationEmitters())
	root := findingOf(t, result.Findings, vocab.UnusedUnexported, "root")
	if !root.Component.Root {
		t.Errorf("the pass reports root outside its component's roots, want it at the root")
	}
	if root.Component.SymbolCount != 3 {
		t.Errorf("the component of root counts %d symbols, want 3: helper and deeper fall with it",
			root.Component.SymbolCount)
	}
}

// siteOf is a finding's position as the site an entry or a row carries.
func siteOf(at token.Position) core.Site {
	return core.Site{Path: at.Filename, Line: at.Line, Column: at.Column}
}

// directiveSite is the site of a directive written where no line directive
// renders it elsewhere.
func directiveSite(at token.Position) core.Site {
	site := siteOf(at)
	site.File = at.Filename
	return site
}

// position is one rendered site, spelled the way a reader returns it.

func position(path string, line, column int) token.Position {
	return token.Position{Filename: path, Line: line, Column: column}
}

func TestASuppressionWithholdsTheFindingItsCodeWouldHaveProducedWhateverTheKind(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-withheld.txtar", applicationConfig())
	if len(in.Marks) != 4 {
		t.Fatalf("Setup: the fixture's directives read as %d records, want 4: %+v", len(in.Marks), in.Marks)
	}
	for i := range in.Marks {
		if in.Marks[i].Bound == "" {
			t.Fatalf("Setup: the record for %s at %+v bound no declaration",
				in.Marks[i].Code, in.Marks[i].Site)
		}
	}

	// The pass with the fixture's directives withdrawn, which is the run a maintainer
	// makes after deleting them: it is what says the two withheld findings exist.
	bare := suppressed(t, "selfcheck-withheld.txtar", applicationConfig())
	bare.Marks = nil
	swept := liveness.Of(bare.Merged).Sweep(&liveness.SweepPolicy{Exempt: bare.Exempt, Mode: facts.Mode{Production: true}})
	bare.Sweep, bare.Unmarked = &swept, nil
	want := []string{
		"DS1501 Narrowed",
		"DS1401 tag",
	}
	if got := summary(computed(t, bare, packageEmitters()).Findings); !slices.Equal(got, want) {
		t.Fatalf("the pass with no suppression reports %v, want %v", got, want)
	}

	// The same pass with the records: each of the two withholds the finding its code
	// names, the record over a declaration no narrowing reports withheld nothing, and
	// the record naming the stale-suppression code withheld nothing either, because
	// no record binds to a row of a document. The two stale findings are in the
	// canonical order, which is the line each directive is written on.
	result := computed(t, in, packageEmitters())
	if got := summary(result.Findings); len(got) != 0 {
		t.Errorf("the pass with the fixture's directives reports %v, want nothing", got)
	}
	var stale []string
	for i := range result.Stale {
		stale = append(stale, result.Stale[i].Symbol)
	}
	if want := []string{
		"go://example.com/app/internal/store#Shared",
		"go://example.com/app/internal/store#Rowless",
	}; !slices.Equal(stale, want) {
		t.Errorf("the pass with the fixture's directives reports %v stale, want %v", stale, want)
	}
	if inEffect, reasons := result.InEffect, result.Reasons; inEffect != 2 || reasons != 4 {
		t.Errorf("Totals() = %d in effect and %d reasons, want 2 and 4", inEffect, reasons)
	}
}

func TestTheStaleSuppressionKindReadsWhatTheSamePassWithheldWhateverTheVocabularysOrder(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-withheld.txtar", applicationConfig())

	// The unused-parameter kind runs after the stale-suppression kind in the
	// vocabulary's order, so a pass that answered staleness in that order would call
	// the record over tagged stale. Only these two kinds run, so the pass has nothing
	// else that could withhold a finding.
	result := computed(t, in, map[vocab.Code]Emitter{vocab.UnusedParameter: unusedParameter})

	stale := make([]string, 0, len(result.Stale))
	for i := range result.Stale {
		stale = append(stale, result.Stale[i].Symbol)
	}
	// The narrowing kind does not run in this pass, so the record over Narrowed
	// withheld nothing here and is stale beside the records over Shared and Rowless.
	want := []string{
		"go://example.com/app/internal/store#Narrowed",
		"go://example.com/app/internal/store#Shared",
		"go://example.com/app/internal/store#Rowless",
	}
	if !slices.Equal(stale, want) {
		t.Errorf("the pass reports %v stale, want %v: the record over tagged withheld an unused-parameter finding",
			stale, want)
	}
}

func TestARecordIsDormantRatherThanInEffectWhereTheMinimumConfidenceWithholdsItsFindingToo(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]struct {
		minimum  vocab.Class
		inEffect int
	}{
		"a minimum the withheld finding reaches":      {minimum: vocab.Possible, inEffect: 1},
		"a minimum the withheld finding cannot reach": {minimum: vocab.Certain, inEffect: 0},
	} {
		t.Run(name, func(t *testing.T) {
			resolved := libraryConfig()
			resolved.Consumers.Complete = true
			resolved.Analysis.MinConfidence = held.minimum
			in := suppressed(t, "selfcheck-withheld-dormant.txtar", resolved)
			// The narrowing kinds need the declaration the configuration makes and
			// the run's own consumer knowledge, which the harness carries beside the
			// resolved configuration the way the composition root hands both on.
			in.Consumers.Complete = true

			// The narrowing finding is withheld either way, so what the two runs
			// differ in is whether the record that withheld it is counted.
			result := computed(t, in, packageEmitters())
			if len(result.Stale) != 0 {
				t.Errorf("the pass under %s reports %+v stale, want none: the record withheld the narrowing finding", name, result.Stale)
			}
			for _, found := range result.Findings {
				if found.Code == vocab.UnnecessaryExport {
					t.Errorf("the pass under %s reports %s about %s, want neither: the record withheld the narrowing finding",
						name, found.Code, found.Symbol.Name)
				}
			}
			if inEffect, reasons := totalsOf(t, in, packageEmitters()); inEffect != held.inEffect || reasons != 1 {
				t.Errorf("Totals() under %s = %d in effect and %d reasons, want %d and 1",
					name, inEffect, reasons, held.inEffect)
			}
		})
	}
}

func TestTheFirstRecordOfTheReadingOrderIsInEffectAndALaterOneIsStale(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-two-mechanisms.txtar", applicationConfig())
	if len(in.Marks) != 4 {
		t.Fatalf("Setup: the fixture's documents read as %d records, want 4: two directives and two entries", len(in.Marks))
	}

	// The two declarations are adjudicated twice each, so nothing is reported about
	// either, and the record in effect is the directive whatever the file the
	// directive is written in: the order is the run's reading order, which reads every
	// inline directive before the ignore document.
	result := computed(t, in, packageEmitters())
	found := result.Findings
	want := []staleAt{
		{path: core.IgnoreFileName, line: 4, mechanism: "ignore", message: "ignore entry for DS1002 on <symbol> matches no current finding"},
		{path: core.IgnoreFileName, line: 10, mechanism: "ignore", message: "ignore entry for DS1002 on <symbol> matches no current finding"},
	}
	if got := staleFindings(t, in, packageEmitters()); !slices.Equal(got, want) {
		t.Errorf("StaleSuppressions() = %+v, want %+v: the entry naming a code a directive already named is the later record",
			got, want)
	}
	if len(found) != 0 {
		t.Errorf("the pass reports %v, want nothing: both declarations are adjudicated", summary(found))
	}

	// Each stale record carries the entry as the document writes it, so a reader is
	// told which of the two records to delete.
	entry := staleAtSite(t, result.Stale, core.IgnoreFileName, 10)
	if entry.Mechanism != "ignore" {
		t.Errorf("the stale record names the mechanism %q, want ignore", entry.Mechanism)
	}
	if want := (report.SuppressionEntry{
		Code:   "DS1002",
		Symbol: "go://example.com/selfcheck#late",
		Path:   "zz.go",
		Reason: "the second record naming DS1002 at late",
	}); entry.Entry != want {
		t.Errorf("the stale record carries %+v, want %+v", entry.Entry, want)
	}

	// Two records bound each declaration and one of each pair is in effect, which is
	// what the envelope counts; every directive and entry carries a reason.
	if inEffect, reasons := result.InEffect, result.Reasons; inEffect != 2 || reasons != 4 {
		t.Errorf("Totals() = %d in effect and %d reasons, want 2 and 4", inEffect, reasons)
	}
}

func TestTheRecordInEffectIsTheFirstOfTheReadingOrderAndNotOfAnyFileOrder(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-two-mechanisms.txtar", applicationConfig())

	// The declaration in zz.go is the one no file order reads first: its directive is
	// written in the last file of the target and on a line below every entry of the
	// ignore document. The record in effect is that directive all the same, because a
	// directive is read before the ignore file whatever either is written in.
	result := computed(t, in, packageEmitters())
	var stale []string
	for i := range result.Stale {
		stale = append(stale, result.Stale[i].Mechanism+" "+result.Stale[i].Entry.Path)
	}
	if want := []string{"ignore app.go", "ignore zz.go"}; !slices.Equal(stale, want) || result.InEffect != 2 {
		t.Errorf("the pass reports %v stale and %d in effect, want %v and 2: the directives are in effect", stale, result.InEffect, want)
	}
}

func TestOneFindingIsWithheldByTheFirstRecordThatNamesItAndTheSecondIsStale(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-withheld.txtar", applicationConfig())

	// The adjudication a maintainer copied out of the report into the ignore file,
	// beside the directive that was already there: the same code, the same
	// declaration and the same file, read after every directive. The narrowing kind's
	// finding is the one it names, which the pass withholds rather than the sweep.
	directive := recordNaming(t, in.Marks, vocab.UnnecessaryExport, "go://example.com/app/internal/store#Narrowed")
	entry := directive
	entry.Mechanism = core.Ignore
	entry.Site = siteOf(position(core.IgnoreFileName, 4, 5))
	entry.Reason = "the same adjudication, written a second time"
	in.Marks = append(in.Marks, entry)

	result := computed(t, in, packageEmitters())
	found := result.Findings
	for i := range found {
		if found[i].Code == vocab.UnnecessaryExport {
			t.Errorf("the pass reports %s about %s, want it withheld: two records name it",
				found[i].Code, found[i].Symbol.Name)
		}
	}
	if got := staleAtSite(t, result.Stale, core.IgnoreFileName, 4); got.Mechanism != "ignore" {
		t.Errorf("the second record is reported as a %s record, want ignore", got.Mechanism)
	}
}

// recordNaming is the record of one code over one reference, which is how a test
// names a record the target's own documents produced.
func recordNaming(t *testing.T, marks []core.Record, code vocab.Code, ref string) core.Record {
	t.Helper()

	for i := range marks {
		if marks[i].Code == code && marks[i].Symbol == ref {
			return marks[i]
		}
	}
	t.Fatalf("the run read no %s record naming %s: it read %+v", code, ref, marks)
	return core.Record{}
}

func TestUnmatchedRootsIsPositionedInTheDocumentThatDeclaredTheRoot(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]struct {
		document string
		want     string
	}{
		"a document the invocation named":            {document: "sub/other.json", want: "sub/other.json"},
		"the repository document at the target root": {document: "deadset.json", want: "deadset.json"},
		"no document of the target":                  {document: "", want: configurationDocument},
	} {
		t.Run(name, func(t *testing.T) {
			in := suppressed(t, "selfcheck-stale.txtar", applicationConfig())
			in.Unmatched = []roots.Unmatched{{Source: "go://example.com/selfcheck#Vanished"}}
			in.RootsDocument = held.document
			want := held.want

			found := computed(t, in, map[vocab.Code]Emitter{vocab.UnmatchedRoot: unmatchedRoots}).Findings
			if len(found) != 1 {
				t.Fatalf("the unmatched-root kind reported %d findings, want 1: %+v", len(found), summary(found))
			}
			if got := found[0].Position; got.Path != want || got.Line != 1 || got.Column != 1 {
				t.Errorf("UnmatchedRoots() sites the finding at %s:%d:%d, want %s:1:1",
					got.Path, got.Line, got.Column, want)
			}
		})
	}
}

func TestStaleSuppressionsReadsDormancyFromTheFindingsARecordMatches(t *testing.T) {
	t.Parallel()
	bothStale := []string{
		"inline directive for DS1001 on <symbol> matches no current finding, and its declaration reports DS1002 at certain",
		"inline directive for DS1401 on <symbol> matches no current finding, and its declaration reports DS1002 at certain",
	}
	bothAllowed := []string{
		bothStale[0] + ", withheld by severity allow",
		bothStale[1] + ", withheld by severity allow",
	}
	cases := map[string]struct {
		severity map[string]vocab.Severity
		stale    []string
		inEffect int
	}{
		"every code at its default": {
			stale:    []string{bothStale[0], bothStale[1], bothStale[1] + ", withheld by an inline directive"},
			inEffect: 3,
		},
		"the dead caller's code set to allow, which withholds the helper's component": {
			severity: map[string]vocab.Severity{"DS1002": vocab.Allow},
			stale:    []string{bothAllowed[0], bothAllowed[1], bothAllowed[1]},
			inEffect: 2,
		},
		"the helper record's own code set to allow": {
			severity: map[string]vocab.Severity{"DS1401": vocab.Allow},
			stale:    []string{bothStale[0]},
			inEffect: 1,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			resolved := defaultConfig()
			resolved.Target.Kind = report.TargetKindLibrary
			resolved.Severity = tc.severity
			in := suppressed(t, "selfcheck-match.txtar", resolved)
			emitters := intraFuncEmitters()
			maps.Copy(emitters, declarationEmitters())

			result := computed(t, in, emitters)

			var stale []string
			for i := range result.Stale {
				stale = append(stale, staleMessage(&result.Stale[i]))
			}
			for i := range result.Findings {
				if found := &result.Findings[i]; found.Code == vocab.UnusedParameter {
					t.Errorf("the pass reports %s %s, which a record in effect withholds", found.Code, found.Symbol.Name)
				}
			}
			if !slices.Equal(stale, tc.stale) {
				t.Errorf("StaleSuppressions() = %v, want %v", stale, tc.stale)
			}
			if inEffect, _ := result.InEffect, result.Reasons; inEffect != tc.inEffect {
				t.Errorf("Totals() = %d in effect, want %d", inEffect, tc.inEffect)
			}
		})
	}
}

func TestStaleSuppressionsLeavesARecordDormantWhoseFindingANameLiteralLowers(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-name-literal.txtar", applicationConfig())

	if got := staleFindings(t, in, nil); len(got) != 0 {
		t.Errorf("StaleSuppressions() = %+v, want no finding: the record bound the constant", got)
	}
	if inEffect, reasons := totalsOf(t, in, nil); inEffect != 0 || reasons != 1 {
		t.Errorf("Totals() = %d in effect and %d reasons, want 0 and 1: the finding the record holds back is possible, below the default minimum", inEffect, reasons)
	}
}

func TestAnIgnoreEntryNamingAParameterHoldsThatParameterAlone(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-parameter-entries.txtar", applicationConfig())
	result := computed(t, in, intraFuncEmitters())

	want := []string{"main.go:3:22 parameter second of go://example.com/app#pair(second)"}
	if got := subjectsOf(result.Findings, vocab.UnusedParameter); !slices.Equal(got, want) {
		t.Errorf("the pass reports %v under %s, want %v: an entry naming a parameter holds that one, "+
			"one naming the declaration holds each, and two literals' parameters of one name share a reference",
			got, vocab.UnusedParameter, want)
	}
	var stale []string
	for i := range result.Stale {
		stale = append(stale, result.Stale[i].Symbol)
	}
	if wantStale := []string{"go://example.com/app#reads(v)"}; !slices.Equal(stale, wantStale) {
		t.Errorf("StaleSuppressions() names %v, want %v: an entry naming a read parameter matches nothing", stale, wantStale)
	}
	if inEffect, _ := result.InEffect, result.Reasons; inEffect != 3 {
		t.Errorf("Totals() = %d in effect, want 3", inEffect)
	}
}

func TestAnIgnoreEntryNamingAParameterIsDormantUnderAllow(t *testing.T) {
	t.Parallel()
	resolved := applicationConfig()
	resolved.Severity = map[string]vocab.Severity{"DS1401": vocab.Allow}
	in := suppressed(t, "selfcheck-parameter-entries.txtar", resolved)

	if got := staleFindings(t, in, nil); len(got) != 0 {
		t.Errorf("StaleSuppressions() = %+v, want no finding: an entry naming a parameter binds its holder, "+
			"so under allow it is dormant", got)
	}
}

// A record holding a test-only use of production code only tests reach holds a
// finding the default minimum withholds, so it is dormant: neither stale nor in effect.
func TestARecordOnProductionCodeOnlyTestsReachIsDormantByDefault(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-test-reached.txtar", applicationConfig())

	if got := staleFindings(t, in, nil); len(got) != 0 {
		t.Errorf("StaleSuppressions() = %+v, want no finding: the record bound Sample", got)
	}
	if inEffect, reasons := totalsOf(t, in, nil); inEffect != 0 || reasons != 1 {
		t.Errorf("Totals() = %d in effect and %d reasons, want 0 and 1: the finding the record holds back is possible", inEffect, reasons)
	}
}

// A record holding a declaration only production code only tests reach calls holds a
// finding the default minimum withholds, so it is dormant: neither stale nor in effect.
func TestARecordOnACalleeOfProductionCodeOnlyTestsReachIsDormantByDefault(t *testing.T) {
	t.Parallel()
	in := suppressed(t, "selfcheck-test-reached-callee.txtar", applicationConfig())
	computed(t, in, declarationEmitters())

	if got := staleFindings(t, in, declarationEmitters()); len(got) != 0 {
		t.Errorf("StaleSuppressions() = %+v, want no finding: the record bound seed", got)
	}
	if inEffect, reasons := totalsOf(t, in, declarationEmitters()); inEffect != 0 || reasons != 1 {
		t.Errorf("Totals() = %d in effect and %d reasons, want 0 and 1: the finding the record holds back is possible", inEffect, reasons)
	}
}
