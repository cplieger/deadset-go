package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/testsupport/sandbox"
	core "github.com/cplieger/deadset-spec/v8/suppress"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// openConsumerTree is a library whose one declared consumer references one of its
// two exports, under a scope document that does not declare the consumer set
// complete, with the repository document's minimum confidence as given ("" for
// the default). The suppression documents name the export nothing references.
func openConsumerTree(t *testing.T, minConfidence string, documents map[string]string) string {
	t.Helper()

	repository := `{"target": {"kind": "library"}}`
	if minConfidence != "" {
		repository = `{"target": {"kind": "library"}, "analysis": {"min_confidence": "` + minConfidence + `"}}`
	}
	files := map[string]string{
		"target/go.mod": "module example.com/target\n\ngo 1.27.0\n",
		"target/lib.go": "// Package target exports one symbol a consumer references and one symbol\n" +
			"// nothing references.\npackage target\n\n" +
			"// DeadExport is exported and no loaded module references it.\nfunc DeadExport() string {\n\treturn \"dead\"\n}\n\n" +
			"// UsedByConsumer is exported and the consumer module references it.\nfunc UsedByConsumer() string {\n\treturn \"used\"\n}\n",
		"target/" + repositoryDocument: repository,
		"consumer/go.mod": "module example.com/consumer\n\ngo 1.27.0\n\n" +
			"require example.com/target v0.0.0\n\nreplace example.com/target => ../target\n",
		"consumer/main.go": "// Command consumer references one exported symbol of the target module.\npackage main\n\n" +
			"import \"example.com/target\"\n\nfunc main() {\n\tif target.UsedByConsumer() == \"\" {\n\t\tpanic(\"the target returned an empty string\")\n\t}\n}\n",
		"scope.json": `{
  "target": {"id": "example.com/target", "role": "target", "path": "target"},
  "consumers": [{"id": "example.com/consumer", "role": "consumer", "path": "consumer"}]
}
`,
	}
	for name, body := range documents {
		files["target/"+name] = body
	}
	return writeModule(t, files)
}

// analyzeOpenConsumerTree runs analyze over [openConsumerTree] through its scope
// document, with any further flags.
func analyzeOpenConsumerTree(t *testing.T, dir string, args ...string) analyzed {
	t.Helper()

	reportPath := filepath.Join(sandbox.Dir(t), "report.json")
	var stdout, stderr bytes.Buffer
	code := invoke(t.Context(), dir, append([]string{
		"analyze", "--scope=scope.json", "--config=target/" + repositoryDocument, "--report=" + reportPath,
	}, args...), &stdout, &stderr)
	return analyzed{reportPath: reportPath, stderr: stderr.String(), code: code}
}

// A suppression an earlier analyzer wrote for an unused export of a library whose
// consumer set is open still matches once the published-API ceiling lowers the
// finding to possible: at possible the row is in effect and the finding keeps its
// code's severity, and at the default the finding is withheld and the row is
// dormant, never stale.
func TestADevSuppressionOfAnOpenSetsUnusedExportStillMatchesUnderTheCeiling(t *testing.T) {
	t.Parallel()
	const (
		baselineRow = `{"baseline": [{"code": "DS1001", "symbol": "go://example.com/target#DeadExport", "path": "lib.go", "reason": "recorded by deadset-go 2.0.0-dev.66"}]}`
		ignoreEntry = `{"ignore": [{"code": "DS1001", "symbol": "go://example.com/target#DeadExport", "path": "lib.go", "reason": "kept for an outside caller"}]}`
	)
	for name, document := range map[string]map[string]string{
		"none":          nil,
		"a baseline":    {core.BaselineFileName: baselineRow},
		"an ignore row": {core.IgnoreFileName: ignoreEntry},
	} {
		for minimum, label := range map[string]string{"possible": "possible", "": "the default"} {
			t.Run(name+" at "+label, func(t *testing.T) {
				t.Parallel()
				got := analyzeOpenConsumerTree(t, openConsumerTree(t, minimum, document))
				envelope := envelopeAt(t, got.reportPath)
				totals := envelope.Totals

				want := vocab.ExitClean
				if document == nil && minimum == "possible" {
					want = contractExitCodes(t)["findings"]
				}
				if got.code != want {
					t.Fatalf("analyze = %d, want %d\nstderr: %s", got.code, want, got.stderr)
				}
				if totals.StaleSuppressions != 0 {
					t.Errorf("the run reports %d stale suppressions, want none: %+v", totals.StaleSuppressions, envelope.StaleSuppressions)
				}
				inEffect, withheld := 0, 0
				switch {
				case minimum == "possible" && document != nil:
					inEffect = 1
				case minimum == "" && document == nil:
					withheld = 1
				}
				if totals.SuppressionsInEffect != inEffect || totals.Withheld.Possible != withheld {
					t.Errorf("the run totals %d suppressions in effect and %d withheld at possible, want %d and %d",
						totals.SuppressionsInEffect, totals.Withheld.Possible, inEffect, withheld)
				}
				if document == nil && minimum == "possible" {
					if len(envelope.Findings) != 1 {
						t.Fatalf("the run reports %d findings, want the unused export alone", len(envelope.Findings))
					}
					found := &envelope.Findings[0]
					if found.Code != vocab.UnusedExported || found.Confidence != vocab.Possible ||
						found.ReachabilityClass != vocab.Certain || found.Severity != vocab.Deny {
						t.Errorf("the run reports %s %s at %q with the class %q and the severity %q, want DS1001 at possible, class certain, deny",
							found.Code, found.Symbol.Ref, found.Confidence, found.ReachabilityClass, found.Severity)
					}
				} else if len(envelope.Findings) != 0 {
					t.Errorf("the run reports %+v, want no finding", envelope.Findings)
				}
			})
		}
	}
}

// A baseline rewritten at possible over a dev-written row keeps the row, and the
// run reads it back with the row in effect and nothing stale.
func TestABaselineRewrittenAtPossibleKeepsTheOpenSetsRow(t *testing.T) {
	t.Parallel()
	const row = `{"baseline": [{"code": "DS1001", "symbol": "go://example.com/target#DeadExport", "path": "lib.go", "reason": "recorded by deadset-go 2.0.0-dev.66"}]}`
	dir := openConsumerTree(t, "possible", map[string]string{core.BaselineFileName: row})
	baseline := filepath.Join(dir, "target", core.BaselineFileName)
	if got := analyzeOpenConsumerTree(t, dir, "--baseline-write="+baseline); got.code != vocab.ExitClean {
		t.Fatalf("analyze --baseline-write = %d, want %d\nstderr: %s", got.code, vocab.ExitClean, got.stderr)
	}
	body, err := os.ReadFile(baseline)
	if err != nil {
		t.Fatalf("read the baseline %s: %v", baseline, err)
	}
	rows := baselineVectorRows(t, baseline, body)
	if len(rows) != 1 || rows[0].Code != "DS1001" || rows[0].Symbol != "go://example.com/target#DeadExport" {
		t.Errorf("the rewritten baseline holds %+v, want the one DS1001 row", rows)
	}

	got := analyzeOpenConsumerTree(t, dir)
	if got.code != vocab.ExitClean {
		t.Fatalf("analyze over the rewritten baseline = %d, want %d\nstderr: %s", got.code, vocab.ExitClean, got.stderr)
	}
	if totals := envelopeAt(t, got.reportPath).Totals; totals.SuppressionsInEffect != 1 || totals.StaleSuppressions != 0 {
		t.Errorf("analyze over the rewritten baseline totals %+v, want the row in effect and nothing stale", totals)
	}
}
