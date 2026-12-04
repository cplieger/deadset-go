package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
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

// dev66Baseline is the baseline deadset-go 2.0.0-dev.66 writes over
// [openConsumerTree] at the default minimum, byte for byte, but the version its
// reason names.
const dev66Baseline = `{
  "description": "Recorded findings: a run fails only on a finding this document does not hold. Every reason is the analyzer that recorded the row, never an adjudication.",
  "baseline": [
    {
      "code": "DS1001",
      "symbol": "go://example.com/target#DeadExport",
      "path": "lib.go",
      "reason": "recorded by deadset-go 2.0.0-dev.66"
    }
  ]
}
`

// A baseline dev.66 wrote, rewritten at possible, keeps its row, which the run
// reads back in effect at possible and dormant at the default. Rewritten at the
// default, it loses the row the ceiling withholds, so the run then reports the
// export at possible and withholds it at the default. dev.66 reads that copy as
// a deny at certain: rolling back after a default rewrite needs the baseline
// revision written with it.
func TestADev66BaselineRewrittenAtEitherMinimumReadsBack(t *testing.T) {
	t.Parallel()
	type read struct {
		code, inEffect, withheld int
		finding                  bool
	}
	findings := contractExitCodes(t)["findings"]
	for name, one := range map[string]struct {
		rewrite string
		rows    int
		reads   map[string]read
	}{
		"rewritten at possible": {
			rewrite: "possible", rows: 1,
			reads: map[string]read{
				"possible": {code: vocab.ExitClean, inEffect: 1},
				"":         {code: vocab.ExitClean},
			},
		},
		"rewritten at the default": {
			rewrite: "", rows: 0,
			reads: map[string]read{
				"possible": {code: findings, finding: true},
				"":         {code: vocab.ExitClean, withheld: 1},
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := openConsumerTree(t, one.rewrite, map[string]string{core.BaselineFileName: dev66Baseline})
			baseline := filepath.Join(dir, "target", core.BaselineFileName)
			if got := analyzeOpenConsumerTree(t, dir, "--baseline-write="+baseline); got.code != vocab.ExitClean {
				t.Fatalf("analyze --baseline-write = %d, want %d\nstderr: %s", got.code, vocab.ExitClean, got.stderr)
			}
			body, err := os.ReadFile(baseline)
			if err != nil {
				t.Fatalf("read the baseline %s: %v", baseline, err)
			}
			if rows := baselineVectorRows(t, baseline, body); len(rows) != one.rows {
				t.Fatalf("the rewritten baseline holds %+v, want %d rows", rows, one.rows)
			}
			for minimum, want := range one.reads {
				label := "the default"
				if minimum != "" {
					label = minimum
				}
				repository := filepath.Join(dir, "target", repositoryDocument)
				document := `{"target": {"kind": "library"}}`
				if minimum != "" {
					document = `{"target": {"kind": "library"}, "analysis": {"min_confidence": "` + minimum + `"}}`
				}
				if err := os.WriteFile(repository, []byte(document), 0o600); err != nil {
					t.Fatalf("Setup: write %s: %v", repository, err)
				}
				got := analyzeOpenConsumerTree(t, dir)
				if got.code != want.code {
					t.Fatalf("analyze at %s over the rewritten baseline = %d, want %d\nstderr: %s", label, got.code, want.code, got.stderr)
				}
				envelope := envelopeAt(t, got.reportPath)
				totals := envelope.Totals
				if totals.SuppressionsInEffect != want.inEffect || totals.StaleSuppressions != 0 || totals.Withheld.Possible != want.withheld {
					t.Errorf("analyze at %s totals %+v, want %d in effect, nothing stale and %d withheld at possible", label, totals, want.inEffect, want.withheld)
				}
				if want.finding != (len(envelope.Findings) == 1) {
					t.Errorf("analyze at %s reports %+v, want a finding %v", label, envelope.Findings, want.finding)
				}
				if want.finding {
					if found := &envelope.Findings[0]; found.Confidence != vocab.Possible || found.Severity != vocab.Deny {
						t.Errorf("analyze at %s reports %s at %q and %q, want possible and deny", label, found.Symbol.Ref, found.Confidence, found.Severity)
					}
				}
			}
		})
	}
}

// finiteTree is a library whose unused export Resume sorts before the field
// Options.Stale, which no declared consumer reads, under an open consumer set and
// the repository document given.
func finiteTree(t *testing.T, repository string) string {
	t.Helper()

	return writeModule(t, map[string]string{
		"target/go.mod": "module example.com/target\n\ngo 1.27.0\n",
		"target/a.go": "// Package target exports Open, which its consumer calls, and Resume, which no\n" +
			"// declared consumer calls.\npackage target\n\n// Resume is exported and no declared consumer calls it.\nfunc Resume() {}\n",
		"target/b.go": "package target\n\n// Options is what Open takes.\ntype Options struct {\n\t// Live is read by Open.\n\tLive int\n" +
			"\t// Stale is read by no declared consumer.\n\tStale int\n}\n\n// Open is called by the consumer.\nfunc Open(o Options) int { return o.Live }\n",
		"target/" + repositoryDocument: repository,
		"consumer/go.mod": "module example.com/consumer\n\ngo 1.27.0\n\n" +
			"require example.com/target v0.0.0\n\nreplace example.com/target => ../target\n",
		"consumer/main.go": "// Command consumer calls Open.\npackage main\n\nimport \"example.com/target\"\n\n" +
			"func main() { println(target.Open(target.Options{Live: 1})) }\n",
		"scope.json": `{
  "target": {"id": "example.com/target", "role": "target", "path": "target"},
  "consumers": [{"id": "example.com/consumer", "role": "consumer", "path": "consumer"}]
}
`,
	})
}

// A finite report takes no published-API ceiling, so under a positive maximum it
// selects and answers exactly as the analyzer did before the ceiling (deadset-go
// 2.0.0-dev.66 prints DS1001 on Resume at certain and omits Options.Stale), and a
// report deadset marks finite reports both at certain.
func TestAFiniteReportSelectsAndAnswersAsWithoutTheCeiling(t *testing.T) {
	t.Parallel()
	for name, one := range map[string]struct {
		repository string
		want       []string
		omitted    int
	}{
		"max_findings 1": {
			repository: `{"target": {"kind": "library"}, "reporters": {"max_findings": 1}}`,
			want:       []string{"DS1001 Resume certain"},
			omitted:    1,
		},
		"reporters.finite": {
			repository: `{"target": {"kind": "library"}, "reporters": {"finite": true}}`,
			want:       []string{"DS1001 Resume certain", "DS1003 Options.Stale certain"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := analyzeOpenConsumerTree(t, finiteTree(t, one.repository))
			if want := contractExitCodes(t)["findings"]; got.code != want {
				t.Fatalf("analyze = %d, want %d\nstderr: %s", got.code, want, got.stderr)
			}
			envelope := envelopeAt(t, got.reportPath)
			named := make([]string, 0, len(envelope.Findings))
			for i := range envelope.Findings {
				found := &envelope.Findings[i]
				named = append(named, string(found.Code)+" "+found.Symbol.Name+" "+string(found.Confidence))
			}
			totals := envelope.Totals
			if !slices.Equal(named, one.want) || totals.Omitted != one.omitted || totals.Findings != 2 ||
				totals.Withheld.Possible != 0 || totals.Withheld.Probable != 0 {
				t.Errorf("the run reports %v with %+v, want %v, %d omitted, 2 findings and nothing withheld",
					named, totals, one.want, one.omitted)
			}
		})
	}
}
