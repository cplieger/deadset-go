package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/exempt"
	"github.com/cplieger/deadset-go/v2/internal/findings"
	spec "github.com/cplieger/deadset-spec/v8"
	"github.com/cplieger/deadset-spec/v8/corpus"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// The shape a documentation entry takes, pinned here so that a page and this test
// agree on one form rather than on whatever prose happens to mention a code.
//
// A kind's entry is a section heading opening with the code, or a table row whose
// first cell is the code and nothing else: a kind a run reports carries a section,
// and a kind another product reports carries a row saying which product. A class's
// entry is a section heading naming the class. The contract version is the one a
// sentence states in bold beside the words that name it.
//
// No form reads the prose under it, so a page is reorganised, rewritten or split
// without touching this test, and only the removal of an entry fails it.
var (
	docsKindHeading     = regexp.MustCompile(`(?m)^### (DS[0-9]{4})\b`)
	docsKindRow         = regexp.MustCompile("(?m)^\\| `(DS[0-9]{4})` \\|")
	docsClassHeading    = regexp.MustCompile(`(?m)^### ([a-z][a-z0-9]*(?:-[a-z0-9]+)*)$`)
	docsContractVersion = regexp.MustCompile(`(?is)contract version\s+([0-9]+\.[0-9]+\.[0-9]+)`)
	docsCorpusVersion   = regexp.MustCompile(`(?is)corpus version this analyzer answers is\s+([0-9]+\.[0-9]+\.[0-9]+)`)
	docsFixtureCount    = regexp.MustCompile(`(?is)the run answers the\s+([0-9]+) fixtures`)
	readmeFixtureCount  = regexp.MustCompile(`(?is)answers all\s+([0-9]+) of the contract's conformance fixtures`)
	docsPublishedCount  = regexp.MustCompile(`(?is)which publishes\s+([0-9]+) fixtures`)
	docsPassCount       = regexp.MustCompile(`(?is)([0-9]+) of them pass,`)
	docsPendingCount    = regexp.MustCompile(`(?is)([0-9]+) are pending,`)
	docsGapCount        = regexp.MustCompile(`(?is)([0-9]+) meets? a declared gap`)
	readmePassCount     = regexp.MustCompile(`(?is)Go rendering:\s+([0-9]+) pass,`)
	readmePendingCount  = regexp.MustCompile(`(?is)pass,\s+([0-9]+) are pending`)
	readmeGapCount      = regexp.MustCompile(`(?is)([0-9]+) meets? a \[declared gap\]`)
	docsSpecLink        = regexp.MustCompile(`github\.com/cplieger/deadset-spec/(?:blob|tree)/([^/)\s]+)/`)
)

// reports reports whether this analyzer reports one code: an emitter's, or the stale
// suppression the findings pass's ledger reports as a record of its own.
func reports(code vocab.Code) bool {
	return findings.Emitters[code] != nil || code == vocab.StaleSuppression
}

// TestEveryReportedKindHasADocumentationEntry reads the kinds page and refuses a
// code this command answers that the page says nothing about.
//
// The population is the codes [reports] answers plus the other live Go kinds,
// which another product reports, which is every code a reader of this analyzer's
// documentation can meet: one in a report it wrote, and one in a merged report the
// edge evaluations it published produced.
//
// A code this analyzer reports needs a section, because what a run does under it is
// what the page exists to state; a code another product reports needs an entry of
// either form, a row saying which product being the whole answer.
func TestEveryReportedKindHasADocumentationEntry(t *testing.T) {
	t.Parallel()

	page := docPage(t, "kinds.md")
	sections := matched(docsKindHeading, page)
	for _, row := range vocab.Kinds() {
		if code := row.Code; reports(code) && !slices.Contains(sections, string(code)) {
			t.Errorf("docs/kinds.md carries %d kind sections and none for %s, which this analyzer reports",
				len(sections), code)
		}
	}
	entries := docsKindEntries(page)
	for _, row := range vocab.Kinds() {
		code := row.Code
		if !row.AppliesTo(vocab.Go) || reports(code) {
			continue
		}
		if !slices.Contains(entries, string(code)) {
			t.Errorf("docs/kinds.md carries %d kind entries and none for %s, which another product reports",
				len(entries), code)
		}
	}
}

// TestEveryDocumentedKindSectionIsOneThisAnalyzerReports is the other direction: a
// section of the kinds page states what a run does under one code, so a section for
// a code [reports] does not answer documents a kind this analyzer does not report.
//
// A code this analyzer does not report is a table row instead, which carries which
// product reports it or why it is absent, so the two forms are what separates the
// two claims.
func TestEveryDocumentedKindSectionIsOneThisAnalyzerReports(t *testing.T) {
	t.Parallel()

	sections := matched(docsKindHeading, docPage(t, "kinds.md"))
	for _, code := range sections {
		if !reports(vocab.Code(code)) {
			t.Errorf("docs/kinds.md carries a section for %s, want a section only for a code this analyzer reports", code)
		}
	}
}

// TestEveryExemptionClassHasADocumentationEntry reads the exemptions page and
// refuses any difference from the classes this command computes.
//
// The two directions are one assertion because exempt.Detectors is the whole of
// what this analyzer computes: a class absent from the page is an exemption a
// maintainer cannot look up, and a class the page describes that the table does not
// hold is a page promising an exemption no run applies.
func TestEveryExemptionClassHasADocumentationEntry(t *testing.T) {
	t.Parallel()

	documented := matched(docsClassHeading, docPage(t, "exemptions.md"))
	computed := slices.Sorted(maps.Keys(exempt.Detectors))
	want := make([]string, 0, len(computed))
	for _, class := range computed {
		want = append(want, string(class))
	}
	if !slices.Equal(documented, want) {
		t.Errorf("docs/exemptions.md documents the classes %v, want the %d exempt.Detectors computes: %v",
			documented, len(want), want)
	}
}

// TestEveryConfigurationKeyHasADocumentationEntry reads the configuration page and
// refuses a key the configuration schema declares that the page never names.
//
// A key's entry is its dotted path in backticks, wherever on the page it sits: the
// page names the keys this analyzer reads and the keys it reads nothing from, so
// every key a document may carry is one a reader can look up.
func TestEveryConfigurationKeyHasADocumentationEntry(t *testing.T) {
	t.Parallel()

	page := docPage(t, "configuration.md")
	keys := configurationKeys(t)
	for _, key := range keys {
		if !strings.Contains(page, "`"+key+"`") {
			t.Errorf("docs/configuration.md names none of %s, which contract/config.schema.json declares among its %d keys",
				key, len(keys))
		}
	}
}

// schemaNode is the part of one configuration schema node the key walk reads: the
// members it declares, and whether it is one setting written as an object.
type schemaNode struct {
	Properties map[string]schemaNode `json:"properties"`
	Type       string                `json:"type"`
	Setting    bool                  `json:"x-setting"`
}

// configurationKeys is every key the configuration schema declares, as a dotted
// path, in ascending order. An object declaring members is a section and its members
// are the keys, except an object that is one setting; a section declaring no member
// is a key of its own.
func configurationKeys(t *testing.T) []string {
	t.Helper()

	body, err := spec.Contract.ReadFile("contract/config.schema.json")
	if err != nil {
		t.Fatalf("Setup: read contract/config.schema.json: %v", err)
	}
	var root schemaNode
	if err := json.Unmarshal(body, &root); err != nil {
		t.Fatalf("Setup: decode contract/config.schema.json: %v", err)
	}
	var keys []string
	var walk func(prefix string, node schemaNode)
	walk = func(prefix string, node schemaNode) {
		for name, member := range node.Properties {
			key := prefix + name
			if member.Type != "object" || member.Setting || len(member.Properties) == 0 {
				keys = append(keys, key)
				continue
			}
			walk(key+".", member)
		}
	}
	walk("", root)
	if len(keys) == 0 {
		t.Fatal("Setup: contract/config.schema.json declares no key, so this test pins nothing")
	}
	slices.Sort(keys)
	return keys
}

// TestEveryDeclaredGapIsDocumented reads the committed declared-gap file and
// refuses a capability the conformance page does not name.
//
// A gap is a capability this analyzer declines, so it is the one thing about the
// corpus run a reader needs and the page cannot derive: the file is the run's
// answer and the page is what is read instead of it.
func TestEveryDeclaredGapIsDocumented(t *testing.T) {
	t.Parallel()

	gaps, declared := docsDeclaredGaps(t)
	if !declared {
		t.Log("no declared-gap file is committed yet, so no gap is asserted against docs/conformance.md")
		return
	}
	page := docPage(t, "conformance.md")
	for _, gap := range gaps {
		if !strings.Contains(page, gap.Capability) {
			t.Errorf("docs/conformance.md names no gap %s, which conformance.json declares for the fixture %s",
				gap.Capability, gap.Fixture)
		}
	}
}

// TestTheDocumentedContractVersionIsTheOneImplemented refuses a conformance page
// stating a contract version other than the one this analyzer implements.
//
// The version is what a reader of the page pins against, and it is stated in two
// places that move at different times: a resolved configuration names the one the
// code implements, and the page names the one it was written for.
func TestTheDocumentedContractVersionIsTheOneImplemented(t *testing.T) {
	t.Parallel()

	stated := matched(docsContractVersion, docPage(t, "conformance.md"))
	if len(stated) != 1 {
		t.Fatalf("docs/conformance.md states the contract version %v, want exactly one statement of it", stated)
	}
	if stated[0] != vocab.ContractVersion {
		t.Errorf("docs/conformance.md states contract version %s, want %s, which this analyzer implements",
			stated[0], vocab.ContractVersion)
	}
}

// TestEveryContractLinkNamesTheImplementedRelease refuses a link into the
// contract's repository pinned to any tag but the release of the contract
// version this analyzer implements, so a page never sends a reader to the rules
// of another version.
func TestEveryContractLinkNamesTheImplementedRelease(t *testing.T) {
	t.Parallel()

	pages, err := filepath.Glob(filepath.Join("..", "..", "docs", "*.md"))
	if err != nil || len(pages) == 0 {
		t.Fatalf("Setup: glob docs/*.md = %v, %v", pages, err)
	}
	linked := 0
	for _, page := range pages {
		for _, tag := range matched(docsSpecLink, docPage(t, filepath.Base(page))) {
			linked++
			if want := "v" + vocab.ContractVersion; tag != want {
				t.Errorf("docs/%s links the contract at %s, want %s, the release this analyzer implements", filepath.Base(page), tag, want)
			}
		}
	}
	if linked == 0 {
		t.Fatal("no page links the contract's repository, so this test pins nothing")
	}
}

// TestTheDocumentedCorpusVersionIsTheOneAnswered refuses a conformance page stating
// a corpus version other than the one this analyzer answers.
//
// It is the second version the page carries, and the one a reader compares a
// published corpus against: a gap declared against one major says nothing about
// another, so a page naming the wrong one misdescribes every gap under it.
func TestTheDocumentedCorpusVersionIsTheOneAnswered(t *testing.T) {
	t.Parallel()

	stated := matched(docsCorpusVersion, docPage(t, "conformance.md"))
	if len(stated) != 1 {
		t.Fatalf("docs/conformance.md states the corpus version %v, want exactly one statement of it", stated)
	}
	if stated[0] != vocab.CorpusVersion {
		t.Errorf("docs/conformance.md states corpus version %s, want %s, which this analyzer answers",
			stated[0], vocab.CorpusVersion)
	}
}

// TestTheDocumentedCorpusCountsAreTheOnesAnswered refuses a conformance page or a
// README stating a count other than the one it names: the fixtures the pinned
// corpus publishes, and the fixtures, passes and pending rows the committed
// results document records.
//
// The counts are what a reader compares a published corpus against, and they move
// with every corpus release and every rule the analyzer comes to meet, which the
// pages and the record move in together.
func TestTheDocumentedCorpusCountsAreTheOnesAnswered(t *testing.T) {
	t.Parallel()

	var document struct {
		Totals struct {
			Fixtures int `json:"fixtures"`
			Pass     int `json:"pass"`
			Pending  int `json:"pending"`
			Gap      int `json:"gap"`
		} `json:"totals"`
	}
	path := filepath.Join("..", "..", conformanceResultsFile)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Setup: read %s: %v", path, err)
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("Setup: decode %s: %v", path, err)
	}
	published, err := corpus.Names(spec.Corpus)
	if err != nil {
		t.Fatalf("Setup: corpus.Names: %v", err)
	}
	readme, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	if err != nil {
		t.Fatalf("Setup: read README.md: %v", err)
	}
	conformance := docPage(t, "conformance.md")
	counts := []struct {
		page, text, count string
		expression        *regexp.Regexp
		want              int
	}{
		{"docs/conformance.md", conformance, "published fixtures", docsPublishedCount, len(published)},
		{"docs/conformance.md", conformance, "fixtures", docsFixtureCount, document.Totals.Fixtures},
		{"docs/conformance.md", conformance, "passing fixtures", docsPassCount, document.Totals.Pass},
		{"docs/conformance.md", conformance, "pending fixtures", docsPendingCount, document.Totals.Pending},
		{"docs/conformance.md", conformance, "fixtures with a declared gap", docsGapCount, document.Totals.Gap},
		{"README.md", string(readme), "fixtures", readmeFixtureCount, document.Totals.Fixtures},
		{"README.md", string(readme), "passing fixtures", readmePassCount, document.Totals.Pass},
		{"README.md", string(readme), "pending fixtures", readmePendingCount, document.Totals.Pending},
		{"README.md", string(readme), "fixtures with a declared gap", readmeGapCount, document.Totals.Gap},
	}
	for _, c := range counts {
		stated := matched(c.expression, c.text)
		if len(stated) != 1 {
			t.Errorf("%s states the count of %s %v, want exactly one statement of it", c.page, c.count, stated)
			continue
		}
		if want := strconv.Itoa(c.want); stated[0] != want {
			t.Errorf("%s states %s %s, want %s, which the pinned corpus and %s record",
				c.page, stated[0], c.count, want, conformanceResultsFile)
		}
	}
}

// docPage is the text of one page under docs. A test binary runs in its own
// package's directory, so the pages sit two levels above this one.
func docPage(t *testing.T, name string) string {
	t.Helper()

	path := filepath.Join("..", "..", "docs", name)
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("Setup: read %s: %v", path, err)
	}
	return string(body)
}

// docsKindEntries is every code the kinds page carries an entry for, in ascending
// order and once each, whichever of the two forms the entry takes.
func docsKindEntries(page string) []string {
	found := append(matched(docsKindHeading, page), matched(docsKindRow, page)...)
	slices.Sort(found)
	return slices.Compact(found)
}

// matched is the first capture of every match of one expression, in ascending order
// and once each, so a caller compares sets rather than the order a page happens to
// write them in.
func matched(expression *regexp.Regexp, page string) []string {
	var found []string
	for _, match := range expression.FindAllStringSubmatch(page, -1) {
		found = append(found, match[1])
	}
	slices.Sort(found)
	return slices.Compact(found)
}

// declaredGap is one row of the committed declared-gap file: the capability this
// analyzer declines, and the fixture it is declined for.
type declaredGap struct {
	Capability string `json:"capability"`
	Fixture    string `json:"fixture"`
}

// docsDeclaredGaps reads the declared-gap file at the repository root and returns
// its rows, and whether the file is there at all.
//
// The file is the conformance run's to write and this page's to describe, and the
// two land in either order, so an absent file answers false rather than failing: the
// assertion above binds from the moment the file exists.
func docsDeclaredGaps(t *testing.T) ([]declaredGap, bool) {
	t.Helper()

	// The name the run commits the declarations under, at the repository root
	// beside the module file.
	path := filepath.Join("..", "..", "conformance.json")
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("Setup: read %s: %v", path, err)
	}
	var document struct {
		Gaps []declaredGap `json:"gaps"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("Setup: decode %s: %v", path, err)
	}
	return document.Gaps, true
}
