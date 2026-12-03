package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/testsupport/sandbox"
	spec "github.com/cplieger/deadset-spec/v8"
	"github.com/cplieger/deadset-spec/v8/report"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// analyzed is one run of the analyze verb over dir: the verb is invoked from the
// target, because a report names every path relative to the directory the run was
// invoked from and can name none outside it, and the report is written outside the
// target so the run leaves the tree alone.
type analyzed struct {
	reportPath string
	stderr     string
	code       int
}

// runAnalyze invokes the verb over dir with the flags given, with --target and
// --report supplied, and returns what it wrote and the code it returned.
func runAnalyze(t *testing.T, dir string, args ...string) analyzed {
	t.Helper()

	reportPath := filepath.Join(sandbox.Dir(t), "report.json")
	got := invokedIn(t, dir, append([]string{"analyze", "--target=.", "--report=" + reportPath}, args...)...)
	// The verb writes nothing to stdout: the report is a file and the verdict is
	// the code, so a stream carries neither.
	if got.stdout != "" {
		t.Errorf("analyze wrote %q to stdout, want nothing: the report is the file --report names", got.stdout)
	}
	return analyzed{reportPath: reportPath, stderr: got.stderr, code: got.code}
}

// envelopeAt reads the report one run wrote, refusing a member the report package
// does not declare.
func envelopeAt(t *testing.T, path string) *report.Report {
	t.Helper()

	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the report %s: %v", path, err)
	}
	envelope := mustDecode(t, "the report "+path, body)
	return envelope
}

// liveModule is a module the analysis reports nothing about: the entry point
// reaches every declaration.
func liveModule(t *testing.T) string {
	t.Helper()

	return writeModule(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.27.1\n",
		"app.go": "package main\n\nfunc main() { used() }\n\n" +
			"// used is what the entry point calls.\nfunc used() {}\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
}

// everyKindAllowed is a repository configuration allowing every family of the
// vocabulary a configuration may name. The self-check family is absent because the
// Contract fixes the severity of a kind inside it, so a key naming that family is
// refused; every kind a finding of this fixture could carry is in one of the
// families listed.
const everyKindAllowed = `{
  "target": {"kind": "application"},
  "severity": {
    "DS10": "allow", "DS11": "allow", "DS12": "allow", "DS13": "allow",
    "DS14": "allow", "DS15": "allow", "DS16": "allow", "DS17": "allow"
  }
}`

// edgedModule is the findings fixture with an edge document pairing one of its dead
// declarations with the TypeScript generated from it, which is what makes the
// report pending.
func edgedModule(t *testing.T) string {
	t.Helper()

	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)
	writeDocument(t, dir, "deadset-edges.json", `{
  "description": "One edge pairing a dead Go declaration with the TypeScript generated from it.",
  "edges": {
    "wire/forgotten": {
      "because": "generated",
      "provides": "go://example.com/app#forgotten",
      "used_by": "ts://@example/app/src/wire.ts#forgotten"
    }
  }
}
`)
	return dir
}

func TestAnalyzeExitsWithTheCodeTheContractsTableGivesTheRun(t *testing.T) {
	t.Parallel()
	codes := contractExitCodes(t)
	tests := []struct {
		name       string
		module     func(t *testing.T) string
		args       []string
		wantStderr []string
		want       int
		wantReport bool
	}{
		{
			name:       "a_module_the_analysis_reports_nothing_about_is_clean",
			module:     liveModule,
			want:       codes["clean"],
			wantReport: true,
		},
		{
			name:       "a_finding_at_the_failing_severity_is_a_finding_run",
			module:     func(t *testing.T) string { return findingsFixture(t, `{"target": {"kind": "application"}}`) },
			want:       codes["findings"],
			wantReport: true,
		},
		{
			name:       "a_stale_suppression_is_a_finding_run_whatever_the_severity_map_allows",
			module:     func(t *testing.T) string { return suppressedModuleWith(t, everyKindAllowed) },
			wantStderr: []string{"1 stale suppression"},
			want:       codes["findings"],
			wantReport: true,
		},
		{
			name:       "an_invocation_this_verb_cannot_serve_is_a_usage_error",
			module:     liveModule,
			args:       []string{"--exit-code=maybe"},
			wantStderr: []string{`--exit-code="maybe"`, "the values are on and off"},
			want:       codes["usage"],
		},
		{
			name:   "a_target_that_does_not_parse_is_a_failure",
			module: brokenModule,
			// A run that produced no answer prints the load errors and no
			// finding list, so it writes no report either.
			wantStderr: []string{"app.go:3:"},
			want:       codes["failure"],
		},
		{
			name:   "a_type_error_skips_its_function_and_the_run_answers",
			module: mistypedModule,
			// The function holding the error is not evaluated and is named on
			// stderr, and the exit code follows the findings, of which there are
			// none.
			wantStderr: []string{"app.go:3: undefined: missing"},
			want:       codes["clean"],
			wantReport: true,
		},
		{
			// A C value has no type in the cgo-disabled load, and a conversion of
			// one answers: through unsafe.Pointer it reads nothing, and to a Go
			// pointer it reads every field the pointed-to type lays out.
			name:       "a_conversion_of_a_c_value_answers",
			module:     cgoConversionModule,
			want:       codes["clean"],
			wantReport: true,
		},
		{
			name:       "a_pending_finding_outranks_the_findings_the_run_holds",
			module:     edgedModule,
			wantStderr: []string{"1 pending finding", "no merge has resolved it"},
			want:       codes["pending"],
			wantReport: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := runAnalyze(t, tc.module(t), tc.args...)
			if got.code != tc.want {
				t.Errorf("analyze over %s = %d, want %d\nstderr: %s", tc.name, got.code, tc.want, got.stderr)
			}
			for _, want := range tc.wantStderr {
				if !strings.Contains(got.stderr, want) {
					t.Errorf("analyze stderr = %q, want it to contain %q", got.stderr, want)
				}
			}
			_, err := os.Stat(got.reportPath)
			if tc.wantReport && err != nil {
				t.Errorf("analyze wrote no report at %s, want the report of the run: %v", got.reportPath, err)
			}
			if !tc.wantReport && !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("analyze left a file at %s, want none: a run that produced no answer writes no report", got.reportPath)
			}
		})
	}
}

// suppressedModuleWith is the suppression fixture under one repository
// configuration: two ignore entries, of which one binds a finding of the run and
// one names a declaration nothing declares.
func suppressedModuleWith(t *testing.T, document string) string {
	t.Helper()

	return writeModule(t, suppressedArchive(document))
}

// mistypedModule is a module whose one function holds a type error, which the
// analysis skips.
func mistypedModule(t *testing.T) string {
	t.Helper()

	return writeModule(t, map[string]string{
		"go.mod":           "module example.com/app\n\ngo 1.27.1\n",
		"app.go":           "package main\n\nfunc main() { missing() }\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
}

// cgoConversionModule is a module whose file importing "C" converts C values to
// and from unsafe.Pointer, into a Go type whose second field nothing names.
func cgoConversionModule(t *testing.T) string {
	t.Helper()

	return writeModule(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.27.1\n",
		"app.go": "package main\n\nfunc main() {}\n",
		"bridge.go": "package main\n\n/*\n#include <stdlib.h>\n*/\nimport \"C\"\n\nimport \"unsafe\"\n\n" +
			"// mirror is laid out for memory C allocates.\n" +
			"type mirror struct {\n\tused    int\n\tpadding int\n}\n\n" +
			"//export release\n" +
			"func release() int {\n" +
			"\tC.free(unsafe.Pointer(C.CString(\"x\")))\n" +
			"\theld := (*mirror)(C.malloc(16))\n" +
			"\treturn held.used\n}\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
}

// brokenModule is a module that does not parse, which is the run that produces no
// answer.
func brokenModule(t *testing.T) string {
	t.Helper()

	return writeModule(t, map[string]string{
		"go.mod":           "module example.com/app\n\ngo 1.27.1\n",
		"app.go":           "package main\n\nfunc main() { missing( }\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
}

func TestAnalyzeExitCodeConfiguredOffWritesTheReportAndNamesTheVerdict(t *testing.T) {
	t.Parallel()
	codes := contractExitCodes(t)
	got := runAnalyze(t, edgedModule(t), "--exit-code=off")

	if want := codes["clean"]; got.code != want {
		t.Errorf("analyze --exit-code=off = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	for _, want := range []string{"1 pending finding", "the verdict of this run is 4"} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("analyze --exit-code=off stderr = %q, want it to contain %q", got.stderr, want)
		}
	}
	envelope := envelopeAt(t, got.reportPath)
	if envelope.Totals.Pending != 1 {
		t.Errorf("the report written with the exit code off counts %d pending findings, want 1", envelope.Totals.Pending)
	}
}

func TestAnalyzeWritesEveryRenderingBesideTheReportItNames(t *testing.T) {
	t.Parallel()
	got := runAnalyze(t, findingsFixture(t, `{"target": {"kind": "application"}}`),
		"--format=text", "--format=json", "--format=github", "--format=sarif")

	created := createdMode(t, filepath.Dir(got.reportPath))
	for _, suffix := range []string{".txt", ".json", ".annotations", ".sarif"} {
		path := got.reportPath + suffix
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read the rendering %s: %v", path, err)
		}
		if len(body) == 0 {
			t.Errorf("the rendering %s is empty, want the rendering of the run's findings", path)
		}
		if info, statErr := os.Stat(path); statErr == nil && info.Mode().Perm() != created {
			t.Errorf("the rendering %s carries mode %v, want %v, the mode a new file takes in its directory", path, info.Mode().Perm(), created)
		}
	}

	// Every rendering reads the one ordered finding list, so the text rendering
	// names the same declarations the JSON report does, in the same order.
	envelope := envelopeAt(t, got.reportPath)
	text, err := os.ReadFile(got.reportPath + ".txt")
	if err != nil {
		t.Fatalf("read the text rendering: %v", err)
	}
	lines := strings.Split(strings.TrimRight(string(text), "\n"), "\n")
	if len(lines) != len(envelope.Findings)+1 {
		t.Fatalf("the text rendering holds %d lines, want %d findings and one summary",
			len(lines), len(envelope.Findings))
	}
	for i := range envelope.Findings {
		if !strings.HasPrefix(lines[i], envelope.Findings[i].Position.Path) {
			t.Errorf("text line %d is %q, want it to start with %q as the report's finding %d does",
				i+1, lines[i], envelope.Findings[i].Position.Path, i+1)
		}
	}
}

func TestAnalyzeRenderingsAreTheConfiguredFormatsWhereTheInvocationNamesNone(t *testing.T) {
	t.Parallel()
	got := runAnalyze(t, findingsFixture(t,
		`{"target": {"kind": "application"}, "reporters": {"formats": ["sarif"]}}`))

	if _, err := os.Stat(got.reportPath + ".sarif"); err != nil {
		t.Errorf("analyze wrote no SARIF rendering, want the one reporters.formats names: %v", err)
	}
	if _, err := os.Stat(got.reportPath + ".txt"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("analyze wrote a text rendering, want only the format the configuration names: %v", err)
	}
}

func TestAnalyzeRenderingsAreTheInvocationsWhereItNamesAny(t *testing.T) {
	t.Parallel()
	got := runAnalyze(t, findingsFixture(t,
		`{"target": {"kind": "application"}, "reporters": {"formats": ["sarif"]}}`), "--format=text")

	if _, err := os.Stat(got.reportPath + ".txt"); err != nil {
		t.Errorf("analyze wrote no text rendering, want the one the invocation named: %v", err)
	}
	if _, err := os.Stat(got.reportPath + ".sarif"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("analyze wrote the configured SARIF rendering, want the flag to outrank the source: %v", err)
	}
}

func TestAnalyzeTemplateRenderingReadsTheTemplateTheInvocationNames(t *testing.T) {
	t.Parallel()
	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)
	templatePath := writeDocument(t, dir, "one-line.tmpl",
		"{{range .findings}}{{.code}} {{.symbol.ref}}\n{{end}}")
	got := runAnalyze(t, dir, "--format=template", "--template="+templatePath)

	body, err := os.ReadFile(got.reportPath + ".tmpl")
	if err != nil {
		t.Fatalf("read the template rendering: %v", err)
	}
	if want := "DS1002 go://example.com/app#forgotten\n"; !strings.Contains(string(body), want) {
		t.Errorf("the template rendering is %q, want it to contain %q", body, want)
	}
}

func TestAnalyzeRefusesTheTemplateRenderingWithNoTemplate(t *testing.T) {
	t.Parallel()
	got := runAnalyze(t, findingsFixture(t, `{"target": {"kind": "application"}}`), "--format=template")

	if want := contractExitCodes(t)["usage"]; got.code != want {
		t.Errorf("analyze --format=template with no --template = %d, want %d", got.code, want)
	}
	if !strings.Contains(got.stderr, "--template names") {
		t.Errorf("analyze stderr = %q, want it to name the flag the rendering reads", got.stderr)
	}
	if _, err := os.Stat(got.reportPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("analyze wrote a report before refusing the invocation, want the refusal to cost no analysis: %v", err)
	}
}

func TestAnalyzeRefusesAnUnparseableTemplateBeforeAnyAnalysis(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		formats []string
	}{
		{name: "the_template_rendering_asked_for"},
		{name: "no_rendering_reads_the_template", formats: []string{"--format=json"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := findingsFixture(t, `{"target": {"kind": "application"}, "reporters": {"formats": ["template"]}}`)
			templatePath := writeDocument(t, dir, "unclosed.tmpl", "{{ .totals")
			got := runAnalyze(t, dir, append([]string{"--template=" + templatePath}, tc.formats...)...)

			if want := contractExitCodes(t)["usage"]; got.code != want {
				t.Errorf("analyze --template=unclosed.tmpl %v = %d, want %d\nstderr: %s", tc.formats, got.code, want, got.stderr)
			}
			if !strings.Contains(got.stderr, "unclosed.tmpl") || !strings.Contains(got.stderr, "parse the template") {
				t.Errorf("analyze stderr = %q, want it to name the template and the parse it failed", got.stderr)
			}
			if _, err := os.Stat(got.reportPath); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("analyze wrote a report before refusing the template, want the refusal to cost no analysis: %v", err)
			}
		})
	}
}

func TestAnalyzeExitsWithFailureWhenTheTemplateFailsToRender(t *testing.T) {
	t.Parallel()
	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)
	templatePath := writeDocument(t, dir, "absent-field.tmpl", "{{ .totals.findings }} {{ .invented }}\n")
	got := runAnalyze(t, dir, "--format=template", "--template="+templatePath)

	if want := contractExitCodes(t)["failure"]; got.code != want {
		t.Errorf("analyze with a template naming an absent field = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	if !strings.Contains(got.stderr, "invented") {
		t.Errorf("analyze stderr = %q, want it to name what the template named and the report does not carry", got.stderr)
	}
	wantOneClassLine(t, "analyze with a template naming an absent field", got.stderr,
		vocab.RunFailurePrefix+vocab.RunUnwrittenOutput+": render "+got.reportPath+renderings[vocab.FormatTemplate]+": ")
	if envelope := envelopeAt(t, got.reportPath); envelope.Totals.Findings == 0 {
		t.Error("the report the run wrote before the rendering failed holds no finding, want the run's report")
	}
	if _, err := os.Stat(got.reportPath + renderings[vocab.FormatTemplate]); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("analyze wrote the template rendering that failed, want none: %v", err)
	}
}

func TestAnalyzeWritesTheBaselineOfEveryFindingOfTheRun(t *testing.T) {
	t.Parallel()
	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)
	baseline := filepath.Join(sandbox.Dir(t), "deadset-baseline.json")
	got := runAnalyze(t, dir, "--baseline-write="+baseline, "--max-findings=1")

	body, err := os.ReadFile(baseline)
	if err != nil {
		t.Fatalf("read the baseline %s: %v", baseline, err)
	}
	var document struct {
		Baseline []struct {
			Code   string `json:"code"`
			Symbol string `json:"symbol"`
			Path   string `json:"path"`
			Reason string `json:"reason"`
		} `json:"baseline"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("decode the baseline %s: %v", baseline, err)
	}

	// The maximum finding count bounds what a rendering prints and not what the
	// baseline records: a baseline missing a finding this run reported would fail
	// the next run on it. A later round of the write can record more rows than the
	// first round's findings, never fewer.
	envelope := envelopeAt(t, got.reportPath)
	if len(envelope.Findings) != 1 {
		t.Fatalf("the capped report prints %d findings, want 1", len(envelope.Findings))
	}
	if got, want := len(document.Baseline), envelope.Totals.Findings; got < want {
		t.Errorf("the baseline records %d rows, want at least %d, the findings of the whole run", got, want)
	}
	for _, row := range document.Baseline {
		if row.Code == "" || row.Symbol == "" || row.Path == "" || row.Reason == "" {
			t.Errorf("the baseline row %+v leaves a required field empty", row)
		}
		if !strings.Contains(row.Reason, name) || !strings.Contains(row.Reason, version()) {
			t.Errorf("the baseline row reason is %q, want the provenance of the run that recorded it", row.Reason)
		}
	}
}

func TestAnalyzeWritesNoPartialDocumentWhereThePublishCannotHappen(t *testing.T) {
	t.Parallel()
	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)

	// The report path names a file under a path that is a regular file, so the
	// temporary file the write goes through cannot be created and the rename that
	// publishes the document never happens.
	held := filepath.Join(sandbox.Dir(t), "occupied")
	if err := sandbox.WriteFile(held, []byte("not a directory\n"), 0o600); err != nil {
		t.Fatalf("Setup: write %s: %v", held, err)
	}
	reportPath := filepath.Join(held, "report.json")

	var stdout, stderr bytes.Buffer
	code := invoke(t.Context(), dir, []string{"analyze", "--target=.", "--report=" + reportPath}, &stdout, &stderr)
	if want := contractExitCodes(t)["failure"]; code != want {
		t.Errorf("analyze with a report path no write can publish = %d, want %d\nstderr: %s", code, want, stderr.String())
	}
	if !strings.Contains(stderr.String(), reportPath) {
		t.Errorf("analyze stderr = %q, want it to name the path it could not write", stderr.String())
	}
	// The path is not reachable at all, so the check is that nothing stands
	// there: a parent that is a regular file answers ENOTDIR rather than ENOENT.
	if _, err := os.Stat(reportPath); err == nil {
		t.Errorf("analyze left a file at %s, want none: a write that cannot publish leaves no document", reportPath)
	}
	// The temporary file the write would have gone through is not left behind
	// either, so a failed run adds nothing to the directory it wrote in.
	entries, err := os.ReadDir(filepath.Dir(held))
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Dir(held), err)
	}
	if len(entries) != 1 {
		t.Errorf("the directory holds %d entries after the failed write, want 1: the occupied path alone", len(entries))
	}
}

func TestAnalyzeWritesNoPartialDocumentWhereTheRenameIsRefused(t *testing.T) {
	t.Parallel()
	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)

	// The report path names a directory that is not empty, so the temporary file is
	// created and written and the rename that would publish it is the step the
	// filesystem refuses.
	reportPath := filepath.Join(sandbox.Dir(t), "report.json")
	if err := sandbox.MkdirAll(filepath.Join(reportPath, "occupied"), 0o750); err != nil {
		t.Fatalf("Setup: create %s: %v", reportPath, err)
	}

	var stdout, stderr bytes.Buffer
	code := invoke(t.Context(), dir, []string{"analyze", "--target=.", "--report=" + reportPath}, &stdout, &stderr)
	if want := contractExitCodes(t)["failure"]; code != want {
		t.Errorf("analyze with a report path the rename cannot take = %d, want %d\nstderr: %s",
			code, want, stderr.String())
	}
	if !strings.HasPrefix(stderr.String(), vocab.RunFailurePrefix+vocab.RunUnwrittenOutput+": write "+reportPath) {
		t.Errorf("analyze stderr = %q, want the unwritten-output class line naming the write it could not make", stderr.String())
	}
	// The directory at the report path is untouched and the temporary file the
	// write went through is gone, so the refused write leaves nothing behind.
	entries, err := os.ReadDir(filepath.Dir(reportPath))
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Dir(reportPath), err)
	}
	if len(entries) != 1 || entries[0].Name() != "report.json" {
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		t.Errorf("the directory holds %v after the refused write, want the report path alone", names)
	}
}

func TestPublishLeavesNoTemporaryFileBehind(t *testing.T) {
	t.Parallel()

	dir := sandbox.Dir(t)
	path := filepath.Join(dir, "document.json")
	if err := publish(t.Context(), path, func(w io.Writer) error {
		_, err := w.Write([]byte("{}\n"))
		return err
	}); err != nil {
		t.Fatalf("publish(%s) = error %v, want the document written", path, err)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	if len(entries) != 1 || entries[0].Name() != "document.json" {
		names := make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		t.Errorf("the directory holds %v after the write, want the document alone", names)
	}

	// A rendering that fails leaves the path as it was and no temporary file.
	failing := errors.New("the rendering refused")
	if err := publish(t.Context(), path, func(io.Writer) error { return failing }); !errors.Is(err, failing) {
		t.Errorf("publish() with a failing rendering = %v, want the rendering's own error", err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if got, want := string(body), "{}\n"; got != want {
		t.Errorf("the document at %s is %q after a failed write, want %q: the previous document stands", path, got, want)
	}
	if entries, err = os.ReadDir(dir); err != nil || len(entries) != 1 {
		t.Errorf("the directory holds %d entries after the failed write, want 1", len(entries))
	}
}

func TestFormatListNamesEveryFormatTheContractDeclares(t *testing.T) {
	t.Parallel()

	body, err := spec.Contract.ReadFile("contract/config.schema.json")
	if err != nil {
		t.Fatalf("Setup: read contract/config.schema.json: %v", err)
	}
	var document struct {
		Properties struct {
			Reporters struct {
				Properties struct {
					Formats struct {
						Items struct {
							Enum []string `json:"enum"`
						} `json:"items"`
					} `json:"formats"`
				} `json:"properties"`
			} `json:"reporters"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("Setup: decode contract/config.schema.json: %v", err)
	}

	published := document.Properties.Reporters.Properties.Formats.Items.Enum
	if len(published) == 0 {
		t.Fatal("Setup: contract/config.schema.json declares no format enum")
	}
	for _, format := range published {
		if _, held := renderings[vocab.Format(format)]; !held {
			t.Errorf("the Contract declares the format %q and this analyzer renders nothing for it", format)
		}
	}
	if len(renderings) != len(published) {
		t.Errorf("this analyzer renders %d formats and the Contract declares %d (%v)",
			len(renderings), len(published), published)
	}

	// A format the vocabulary does not hold is refused by name, and a format named
	// twice is refused rather than written twice.
	var held formatList
	if err := held.Set("annotations"); err == nil {
		t.Error("formatList.Set(\"annotations\") = nil, want a refusal: the format is named github")
	}
	for _, format := range published {
		if err := held.Set(format); err != nil {
			t.Errorf("formatList.Set(%q) = %v, want the format recorded", format, err)
		}
	}
	if err := held.Set(published[0]); err == nil {
		t.Errorf("formatList.Set(%q) twice = nil, want a refusal", published[0])
	}
	if got := held.String(); !strings.Contains(got, published[0]) {
		t.Errorf("formatList.String() = %q, want it to name %q", got, published[0])
	}
}

// The refusal names the template as the invocation spelled it, which an in-process
// answer spells joined to its directory, so the command runs as a process.
func TestAnalyzeNamesATemplateItCannotRead(t *testing.T) {
	t.Parallel()
	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)
	got := processIn(t, dir, nil, "analyze", "--target=.", "--report="+filepath.Join(sandbox.Dir(t), "report.json"), "--format=template", "--template=absent.tmpl")
	if got.code != vocab.ExitUsage || !strings.Contains(got.stderr, "read the template absent.tmpl") {
		t.Errorf("analyze --template=absent.tmpl = %d, stderr %q, want %d naming the template", got.code, got.stderr, vocab.ExitUsage)
	}
}

func TestAnalyzeHoldsATemplateToTheDocumentBound(t *testing.T) {
	t.Parallel()
	const template = "{{range .findings}}{{.code}} {{.symbol.ref}}\n{{end}}"
	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)

	atBound := writeDocument(t, dir, "at.tmpl", paddedTo(template, documentCap))
	got := runAnalyze(t, dir, "--format=template", "--template="+atBound)
	body, err := os.ReadFile(got.reportPath + ".tmpl")
	if err != nil {
		t.Fatalf("analyze --template=<%d bytes> = %d, stderr %q, wrote no template rendering: %v", documentCap, got.code, got.stderr, err)
	}
	if want := "DS1002 go://example.com/app#forgotten\n"; !strings.Contains(string(body), want) {
		t.Errorf("the rendering of a template of %d bytes does not contain %q", documentCap, want)
	}

	overBound := writeDocument(t, dir, "over.tmpl", paddedTo(template, documentCap+1))
	got = runAnalyze(t, dir, "--format=template", "--template="+overBound)
	if got.code != vocab.ExitUsage || !strings.Contains(got.stderr, "is larger than 16777216 bytes") {
		t.Errorf("analyze --template=<%d bytes> = %d, stderr %q, want %d naming the bound", documentCap+1, got.code, got.stderr, vocab.ExitUsage)
	}
	if _, err := os.Stat(got.reportPath); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("analyze wrote a report before refusing the template, want the refusal to cost no analysis: %v", err)
	}
}

func TestSettingValueRendersEachSettingAsItsDeclaredType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		option  string
		value   string
		want    string
		wantErr bool
	}{
		{
			name:   "a_string_setting",
			option: "min-confidence",
			value:  "probable",
			want:   `"probable"`,
		},
		{
			name:   "a_number_setting",
			option: "max-findings",
			value:  "20",
			want:   "20",
		},
		{
			name:    "a_number_setting_given_something_that_is_not_one",
			option:  "max-findings",
			value:   "twenty",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			option, held := vocab.OptionOf(tc.option)
			if !held {
				t.Fatalf("Setup: cli.json declares no option %q", tc.option)
			}
			got, err := settingValue(&option, tc.value)
			if (err != nil) != tc.wantErr {
				t.Fatalf("settingValue(--%s, %q) = %v, want an error %t", tc.option, tc.value, err, tc.wantErr)
			}
			if err == nil && string(got) != tc.want {
				t.Errorf("settingValue(--%s, %q) = %s, want %s", tc.option, tc.value, got, tc.want)
			}
		})
	}
}

func TestAnalyzeAppliesTheSettingsTheCommandLineSupplies(t *testing.T) {
	t.Parallel()
	dir := findingsFixture(t, `{"target": {"kind": "application"}, "reporters": {"max_findings": 0}}`)
	got := runAnalyze(t, dir, "--max-findings=2", "--sort=size", "--fail-on=allow")

	envelope := envelopeAt(t, got.reportPath)
	if len(envelope.Findings) != 2 {
		t.Errorf("the report prints %d findings, want 2: the flag outranks the configuration's zero",
			len(envelope.Findings))
	}
	if got, want := envelope.Totals.Omitted, envelope.Totals.Findings-2; got != want {
		t.Errorf("the report counts %d omitted findings, want %d", got, want)
	}
	// The size order puts the component removing the most lines first, and the
	// canonical order breaks the tie, so the printed pair is sorted by it.
	sizes := make([]int, len(envelope.Findings))
	for i := range envelope.Findings {
		sizes[i] = envelope.Findings[i].Component.DeletableLines
	}
	if !slices.IsSortedFunc(sizes, func(a, b int) int { return b - a }) {
		t.Errorf("the printed findings remove %v lines, want them ordered largest first", sizes)
	}
}

func TestAnalyzeRefusesANumericSettingThatIsNotANumber(t *testing.T) {
	t.Parallel()
	got := runAnalyze(t, liveModule(t), "--max-findings=all")

	if want := contractExitCodes(t)["usage"]; got.code != want {
		t.Errorf("analyze --max-findings=all = %d, want %d", got.code, want)
	}
	if !strings.Contains(got.stderr, "--max-findings") {
		t.Errorf("analyze stderr = %q, want it to name the flag it refused", got.stderr)
	}
}

// consumedTree is a target library, one module that consumes it, and a scope
// document naming both. The consumer references one of the target's two exported
// declarations, so what the report says about the target is not what it says with
// the document unread.
func consumedTree(t *testing.T) string {
	t.Helper()

	return writeModule(t, map[string]string{
		"target/go.mod": "module example.com/app\n\ngo 1.27.1\n",
		"target/lib.go": "// Package app exports one declaration a consumer references and one\n" +
			"// nothing references.\npackage app\n\n" +
			"// Used is what the consumer calls.\nfunc Used() string { return \"used\" }\n\n" +
			"// Forgotten is what nothing calls.\nfunc Forgotten() string { return \"forgotten\" }\n",
		"target/" + repositoryDocument: `{"target": {"kind": "library"}, "consumers": {"complete": true}}`,
		"consumer/go.mod": "module example.com/consumer\n\ngo 1.27.1\n\n" +
			"require example.com/app v0.0.0\n\nreplace example.com/app => ../target\n",
		"consumer/main.go": "// Command consumer references one exported declaration of the target.\npackage main\n\n" +
			"import \"example.com/app\"\n\nfunc main() {\n\tif app.Used() == \"\" {\n\t\tpanic(\"the target returned an empty string\")\n\t}\n}\n",
		"scope.json": `{
  "target": {"id": "example.com/app", "role": "target", "path": "target"},
  "consumers": [{"id": "example.com/consumer", "role": "consumer", "path": "consumer"}]
}
`,
	})
}

func TestAnalyzeRendersSARIFAgainstTheTargetTheScopeDocumentNames(t *testing.T) {
	t.Parallel()
	dir := consumedTree(t)
	reportPath := filepath.Join(sandbox.Dir(t), "report.json")

	// The invocation names no target, so the target directory is the scope
	// document's, and the SARIF rendering reads the lines it fingerprints there.
	var stdout, stderr bytes.Buffer
	code := invoke(t.Context(), dir, []string{
		"analyze", "--scope=scope.json", "--config=target/" + repositoryDocument,
		"--format=sarif", "--report=" + reportPath,
	}, &stdout, &stderr)
	if want := contractExitCodes(t)["findings"]; code != want {
		t.Fatalf("analyze --scope=scope.json --format=sarif = %d, want %d\nstderr: %s", code, want, stderr.String())
	}
	rendered, err := os.ReadFile(reportPath + renderings[vocab.FormatSARIF])
	if err != nil {
		t.Fatalf("read the SARIF rendering: %v", err)
	}
	if !bytes.Contains(rendered, []byte("lib.go")) {
		t.Errorf("the SARIF rendering names no result in lib.go:\n%s", rendered)
	}
}

func TestAnalyzeReadsTheScopeDocumentTheInvocationNames(t *testing.T) {
	t.Parallel()
	dir := consumedTree(t)
	reportPath := filepath.Join(sandbox.Dir(t), "report.json")

	var stdout, stderr bytes.Buffer
	code := invoke(t.Context(), dir, []string{
		"analyze", "--target=target", "--scope=scope.json", "--report=" + reportPath,
	}, &stdout, &stderr)
	if want := contractExitCodes(t)["findings"]; code != want {
		t.Fatalf("analyze --scope=scope.json = %d, want %d\nstderr: %s", code, want, stderr.String())
	}

	envelope := envelopeAt(t, reportPath)
	if got := envelope.Consumers.Declared; got != 1 {
		t.Errorf("the report declares %d consumers, want 1 as the scope document names", got)
	}
	if got := len(envelope.Consumers.Loaded); got != 1 || envelope.Consumers.Loaded[0].ID != "example.com/consumer" {
		t.Errorf("the report lists %+v as loaded, want the one consumer the document names", envelope.Consumers.Loaded)
	}

	// The declaration the consumer references is live because the consumer was
	// loaded, so the one exported declaration reported is the other.
	var exported []string
	for i := range envelope.Findings {
		if envelope.Findings[i].Code == "DS1001" {
			exported = append(exported, envelope.Findings[i].Symbol.Ref)
		}
	}
	if want := []string{"go://example.com/app#Forgotten"}; !slices.Equal(exported, want) {
		t.Errorf("the report reports %v under DS1001, want %v: the consumer's reference holds the other live", exported, want)
	}
}

// testSupportAssertionModule is a module whose test-support package, a package only
// tests import, asserts an interface nothing else names as a type, so the assertion
// is a candidate of the production sweep and the run reports it under DS1203.
func testSupportAssertionModule(t *testing.T) string {
	t.Helper()
	return writeModule(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.27.1\n",
		"app.go": "package main\n\nfunc main() {}\n",
		"app_test.go": "package main\n\nimport (\n\t\"testing\"\n\n\t\"example.com/app/internal/testsupport\"\n)\n\n" +
			"func TestFake(t *testing.T) {\n\tif testsupport.New(t).Get() != \"f\" {\n\t\tt.Fail()\n\t}\n}\n",
		"internal/testsupport/support.go": "package testsupport\n\nimport \"testing\"\n\ntype Store interface{ Get() string }\n\n" +
			"type Fake struct{}\n\nfunc (Fake) Get() string { return \"f\" }\n\nvar _ Store = Fake{}\n\n" +
			"func New(t testing.TB) Fake { t.Helper(); return Fake{} }\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
}

func TestAnalyzeWritesASchemaValidDS1203InTestSupportCode(t *testing.T) {
	t.Parallel()
	ran := runAnalyze(t, testSupportAssertionModule(t))
	if ran.code != vocab.ExitFindings {
		t.Fatalf("analyze(a test-support assertion) = %d, want %d; stderr:\n%s", ran.code, vocab.ExitFindings, ran.stderr)
	}

	body, err := os.ReadFile(ran.reportPath)
	if err != nil {
		t.Fatalf("read the report: %v", err)
	}
	if _, err := report.Decode(body); err != nil {
		t.Errorf("Decode(the report analyze wrote) = %v, want the report schema to admit it", err)
	}
	var document struct {
		Findings []map[string]json.RawMessage `json:"findings"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		t.Fatalf("decode the report: %v", err)
	}
	reported := 0
	for _, found := range document.Findings {
		if string(found["code"]) != `"DS1203"` {
			continue
		}
		reported++
		if relation, held := found["liveness_relation"]; held {
			t.Errorf("the DS1203 finding carries liveness_relation %s, want none", relation)
		}
	}
	if reported != 1 {
		t.Errorf("the report holds %d DS1203 findings, want the test-support assertion's one", reported)
	}
}

func TestCountedRendersThePluralOfTheNoun(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		noun string
		want string
		n    int
	}{
		{noun: "exemption class", n: 1, want: "1 exemption class"},
		{noun: "exemption class", n: 2, want: "2 exemption classes"},
		{noun: "stale suppression", n: 3, want: "3 stale suppressions"},
		{noun: "symbol", n: 0, want: "0 symbols"},
	} {
		if got := counted(tc.n, tc.noun); got != tc.want {
			t.Errorf("counted(%d, %q) = %q, want %q", tc.n, tc.noun, got, tc.want)
		}
	}
}

// A package at the target root of an application that nothing imports is named by
// its note as the root itself, a single dot, and the report carrying that note
// passes the run's own schema check.
func TestAnalyzeNamesAPublishablePackageAtTheRootAsADot(t *testing.T) {
	t.Parallel()
	dir := writeModule(t, map[string]string{
		"go.mod":           "module example.com/lib\n\ngo 1.27.1\n",
		"lib.go":           "// Package lib is imported by nothing in its module.\npackage lib\n\n// Answer is what an outside program calls.\nfunc Answer() int { return 42 }\n",
		"cmd/tool/main.go": "package main\n\nfunc main() {}\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
	got := runAnalyze(t, dir)
	if want := contractExitCodes(t)["findings"]; got.code != want {
		t.Fatalf("analyze over a root package nothing imports = %d, want %d for its unreferenced function\nstderr: %s",
			got.code, want, got.stderr)
	}
	envelope := envelopeAt(t, got.reportPath)
	var paths []string
	for _, note := range envelope.Notes {
		paths = append(paths, string(note.Kind)+" "+note.Path)
	}
	if want := []string{string(report.NoteKindPublishedPackage) + " ."}; !slices.Equal(paths, want) {
		t.Errorf("analyze over a root package nothing imports wrote the notes %q, want %q", paths, want)
	}
}

// An edges document the Contract refuses ends the run with the usage code,
// naming the document, and writes no report: an identifier written twice, and
// the edges written as a list.
func TestAnalyzeRefusesAnEdgesDocumentTheContractRefuses(t *testing.T) {
	t.Parallel()
	const edge = `{"provides": "go://example.com/app#forgotten", "used_by": "ts://@example/app/src/wire.ts#forgotten"}`
	for name, document := range map[string]string{
		"an identifier written twice": `{"edges": {"wire/forgotten": ` + edge + `, "wire/forgotten": ` + edge + `}}`,
		"the edges written as a list": `{"edges": [{"id": "wire/forgotten", "provides": "go://example.com/app#forgotten", "used_by": "ts://@example/app/src/wire.ts#forgotten"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := findingsFixture(t, `{"target": {"kind": "application"}}`)
			writeDocument(t, dir, vocab.EdgesFileName, document)
			got := runAnalyze(t, dir)
			if got.code != vocab.ExitUsage || !strings.Contains(got.stderr, vocab.EdgesFileName) {
				t.Errorf("analyze over %s = %d, stderr %q, want %d naming %s", name, got.code, got.stderr, vocab.ExitUsage, vocab.EdgesFileName)
			}
			if _, err := os.Stat(got.reportPath); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("analyze over %s left a report at %s (%v), want none", name, got.reportPath, err)
			}
		})
	}
}

// Only a verb that prepares the exemptions reads the edges document, since the
// generated-file class is the first reader of its sides: print-roots answers as
// it does with no document, and print-retained refuses the document as analyze
// does, with the usage code for a malformed one and the failure code for one
// outside the target.
func TestOnlyAVerbThatPreparesTheExemptionsReadsTheEdgesDocument(t *testing.T) {
	t.Parallel()
	const document = `{"target": {"kind": "application"}}`
	absent := invokedIn(t, findingsFixture(t, document), "print-roots", "--target=.")
	outside := filepath.Join(sandbox.Dir(t), vocab.EdgesFileName)
	if err := sandbox.WriteFile(outside, []byte(`{"edges": {}}`), 0o600); err != nil {
		t.Fatalf("Setup: %v", err)
	}
	for name, tc := range map[string]struct {
		place func(path string) error
		code  int
	}{
		"malformed":                 {func(p string) error { return sandbox.WriteFile(p, []byte(`{"edges": {"x": `), 0o600) }, vocab.ExitUsage},
		"a link outside the target": {func(p string) error { return sandbox.Symlink(outside, p) }, vocab.ExitFailure},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := findingsFixture(t, document)
			if err := tc.place(filepath.Join(dir, vocab.EdgesFileName)); err != nil {
				t.Fatalf("Setup: %v", err)
			}
			if got := invokedIn(t, dir, "print-roots", "--target=."); got != absent {
				t.Errorf("print-roots over an edges document %s = %d, stdout %q, stderr %q, want %d, %q, %q, what it answers with no document",
					name, got.code, got.stdout, got.stderr, absent.code, absent.stdout, absent.stderr)
			}
			got := invokedIn(t, dir, "print-retained", "--target=.")
			if got.code != tc.code || !strings.Contains(got.stderr, vocab.EdgesFileName) {
				t.Errorf("print-retained over an edges document %s = %d, stderr %q, want %d naming %s",
					name, got.code, got.stderr, tc.code, vocab.EdgesFileName)
			}
		})
	}
}

func TestARunWritesNothingOnceCancelledAndEverythingOnceItStartsWriting(t *testing.T) {
	t.Parallel()

	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := committed(cancelled); !errors.Is(err, context.Canceled) {
		t.Errorf("committed(a cancelled run) = %v, want the cancellation, so nothing is written", err)
	}

	live, stop := context.WithCancel(t.Context())
	writing, err := committed(live)
	if err != nil {
		t.Fatalf("committed(a live run) = %v, want the context to write under", err)
	}
	stop()
	if err := writing.Err(); err != nil {
		t.Errorf("committed(a run cancelled after it started writing).Err() = %v, want none: every document is written", err)
	}
}

// An invocation naming one file for two of the documents it writes is refused
// with the usage code before anything is written: the same spelling, and two
// spellings of one file through a linked directory.
func TestAnalyzeRefusesTwoDocumentsAtOneFile(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		alias bool
	}{
		{name: "one_spelling"},
		{name: "a_linked_directory", alias: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := baselineFixpointModule(t)
			out := sandbox.Dir(t)
			reportPath, baselinePath := filepath.Join(out, "out.json"), filepath.Join(out, "out.json")
			if tc.alias {
				if err := os.Symlink(out, filepath.Join(dir, "alias")); err != nil {
					t.Skipf("this platform makes no symbolic link: %v", err)
				}
				baselinePath = filepath.Join(dir, "alias", "out.json")
			}
			got := invokedIn(t, dir, "analyze", "--target=.", "--report="+reportPath, "--baseline-write="+baselinePath)
			if got.code != vocab.ExitUsage {
				t.Errorf("analyze --report=%s --baseline-write=%s = %d, want %d\nstderr: %s", reportPath, baselinePath, got.code, vocab.ExitUsage, got.stderr)
			}
			if _, err := os.Stat(reportPath); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the refused run left %s: %v, want nothing written", reportPath, err)
			}
		})
	}
}
