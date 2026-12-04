package deadsetgo

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/testsupport/sandbox"
	spec "github.com/cplieger/deadset-spec/v8"
	"github.com/cplieger/deadset-spec/v8/corpus"
)

// The pages that state the corpus result, each between one pair of markers the
// corpus run rewrites with the record it committed, so no page claims more than
// the record holds.
const (
	readmeFile      = "README.md"
	conformancePage = "docs/conformance.md"
	countsOpen      = "<!-- conformance-counts -->"
	countsClose     = "<!-- /conformance-counts -->"
)

var errNoCountsSection = errors.New("no single conformance-counts section")

// conformanceCounts is the text of each page's counts section, written from a
// full run's results document and the number of fixtures the corpus publishes.
func conformanceCounts(results *corpus.Results, published int) (readme, page string) {
	totals := &results.Totals
	tally := fmt.Sprintf("%d pass, %s and %s, and %s", totals.Pass,
		counted(totals.Gap, "none is a gap", "1 is a gap the analyzer declares", "%d are gaps the analyzer declares"),
		counted(totals.Fail, "none fails", "1 fails", "%d fail"),
		counted(totals.Held, "no known false finding is held", "1 known false finding is held", "%d known false findings are held"))
	readme = fmt.Sprintf("It answers all %d of the contract's conformance fixtures that carry a Go rendering, with the result %s: %s. Every report names that result.",
		totals.Fixtures, results.Result, tally)
	page = fmt.Sprintf("The corpus version this analyzer answers is %s, which publishes %d fixtures, and the run answers the %d fixtures of it that carry a Go rendering, with the result %s: %s.",
		results.CorpusVersion, published, totals.Fixtures, results.Result, tally)
	return readme, page
}

// counted is the phrase for n of one count: none, one, or the plural form with
// the number.
func counted(n int, none, one, many string) string {
	switch n {
	case 0:
		return none
	case 1:
		return one
	default:
		return fmt.Sprintf(many, n)
	}
}

// writeConformanceCounts rewrites each page's counts section from a full run's
// results, which the corpus run does where it rewrites the results document.
func writeConformanceCounts(results *corpus.Results) error {
	published, err := corpus.Names(spec.Corpus)
	if err != nil {
		return fmt.Errorf("corpus.Names: %w", err)
	}
	readme, page := conformanceCounts(results, len(published))
	for file, text := range map[string]string{readmeFile: readme, conformancePage: page} {
		body, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("read %s: %w", file, err)
		}
		_, after, err := countsSection(body)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		start := bytes.Index(body, []byte(countsOpen)) + len(countsOpen)
		rewritten := append(append(append([]byte{}, body[:start]...), text...), after...)
		if err := sandbox.WriteGolden(file, rewritten, 0o600); err != nil {
			return fmt.Errorf("write %s: %w", file, err)
		}
	}
	return nil
}

// countsSection is the text between a page's one pair of counts markers and
// the page from the closing marker on.
func countsSection(body []byte) (section string, after []byte, err error) {
	if bytes.Count(body, []byte(countsOpen)) != 1 || bytes.Count(body, []byte(countsClose)) != 1 {
		return "", nil, errNoCountsSection
	}
	start := bytes.Index(body, []byte(countsOpen)) + len(countsOpen)
	end := bytes.Index(body, []byte(countsClose))
	if end < start {
		return "", nil, errNoCountsSection
	}
	return string(body[start:end]), body[end:], nil
}

// TestTheConformanceCountsAreTheOnesTheRecordHolds holds each page's counts
// section to the text the committed results document writes, so the pages state
// the fixtures, passes, gaps, failures and held findings of the record and the
// result it names, never more.
func TestTheConformanceCountsAreTheOnesTheRecordHolds(t *testing.T) {
	t.Parallel()
	var results corpus.Results
	if err := corpus.DecodeStrict(Results, &results); err != nil {
		t.Fatalf("Setup: decode %s: %v", resultsFile, err)
	}
	if results.Result == corpus.Diagnostic {
		t.Errorf("%s records a diagnostic run, which states no conformance result: record a full run with %s", resultsFile, goldenCommand)
	}
	published, err := corpus.Names(spec.Corpus)
	if err != nil {
		t.Fatalf("Setup: corpus.Names: %v", err)
	}
	readme, page := conformanceCounts(&results, len(published))
	for file, want := range map[string]string{readmeFile: readme, conformancePage: page} {
		body, err := os.ReadFile(file)
		if err != nil {
			t.Fatalf("Setup: read %s: %v", file, err)
		}
		got, _, err := countsSection(body)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		if got != want {
			t.Errorf("%s states %q, want %q as %s records it (regenerate with %s)", file, got, want, resultsFile, goldenCommand)
		}
	}
}

// TestConformanceCountsSpellEveryCount pins the phrase of each count at none,
// one and many, so a page never reads "1 are".
func TestConformanceCountsSpellEveryCount(t *testing.T) {
	t.Parallel()
	results := &corpus.Results{
		CorpusVersion: "7.0.0", Result: corpus.Fail,
		Totals: corpus.Totals{Fixtures: 9, Pass: 3, Gap: 2, Fail: 1, Held: 1},
	}
	readme, page := conformanceCounts(results, 20)
	const tally = "3 pass, 2 are gaps the analyzer declares and 1 fails, and 1 known false finding is held"
	if want := "It answers all 9 of the contract's conformance fixtures that carry a Go rendering, with the result fail: " + tally + ". Every report names that result."; readme != want {
		t.Errorf("README counts = %q, want %q", readme, want)
	}
	if want := "The corpus version this analyzer answers is 7.0.0, which publishes 20 fixtures, and the run answers the 9 fixtures of it that carry a Go rendering, with the result fail: " + tally + "."; page != want {
		t.Errorf("page counts = %q, want %q", page, want)
	}
	results.Totals = corpus.Totals{Fixtures: 4, Pass: 4}
	results.Result = corpus.Pass
	if _, page := conformanceCounts(results, 4); !strings.HasSuffix(page, "4 pass, none is a gap and none fails, and no known false finding is held.") {
		t.Errorf("page counts with nothing but passes = %q", page)
	}
	results.Totals = corpus.Totals{Fixtures: 7, Pass: 1, Gap: 1, Fail: 2, Held: 3}
	if _, page := conformanceCounts(results, 7); !strings.HasSuffix(page, "1 pass, 1 is a gap the analyzer declares and 2 fail, and 3 known false findings are held.") {
		t.Errorf("page counts with many of each = %q", page)
	}
}
