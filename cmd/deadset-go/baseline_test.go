package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/testsupport/sandbox"
	spec "github.com/cplieger/deadset-spec/v8"
	core "github.com/cplieger/deadset-spec/v8/suppress"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// baselineVectorRoot is where the pinned Contract publishes the baseline vectors.
const baselineVectorRoot = "vectors/baseline"

// baselineVectorRow is one row of a case's expected baseline, by its four members.
type baselineVectorRow struct {
	Code   string `json:"code"`
	Symbol string `json:"symbol"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// TestPublishedBaselineVectors records the rows of one round from every published
// case's report and writes them as this analyzer writes a baseline, over the
// document the case places at the target root where it has one. The rows are
// compared with the case's expected baseline row by row, in order and member for
// member, then the document byte for byte, or the write is refused with the case's
// exit code and leaves the document as it was.
func TestPublishedBaselineVectors(t *testing.T) {
	t.Parallel()

	entries, err := fs.ReadDir(spec.Vectors, baselineVectorRoot)
	if err != nil {
		t.Fatalf("Setup: read %s: %v", baselineVectorRoot, err)
	}
	var cases []string
	for _, entry := range entries {
		if entry.IsDir() {
			cases = append(cases, entry.Name())
		}
	}
	if len(cases) == 0 {
		t.Fatalf("Setup: %s holds no case, so this test pins nothing", baselineVectorRoot)
	}

	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runBaselineVector(t, path.Join(baselineVectorRoot, name))
		})
	}
}

// runBaselineVector runs one published baseline case.
func runBaselineVector(t *testing.T, dir string) {
	t.Helper()

	body := vectorFile(t, dir, "report.json")
	envelope := mustDecode(t, dir+"/report.json", body)
	if len(envelope.Analyzer.Languages) == 1 && envelope.Analyzer.Languages[0] != vocab.Go {
		t.Skipf("%s is a round of another language's analyzer", dir)
	}
	if len(envelope.Analyzer.Languages) != 1 {
		t.Fatalf("Setup: %s/report.json names the languages %v, want the one language of the round", dir, envelope.Analyzer.Languages)
	}
	existing, expected, refused := vectorFile(t, dir, "existing.json"), vectorFile(t, dir, "expected.json"), vectorFile(t, dir, "expected-error.json")
	if (expected == nil) == (refused == nil) || (refused != nil && existing == nil) {
		t.Fatalf("Setup: %s carries existing.json = %t, expected.json = %t and expected-error.json = %t, "+
			"want exactly one of the last two, and existing.json beside expected-error.json",
			dir, existing != nil, expected != nil, refused != nil)
	}
	target := filepath.Join(sandbox.Dir(t), core.BaselineFileName)
	if existing != nil {
		if err := sandbox.WriteFile(target, existing, 0o600); err != nil {
			t.Fatalf("Setup: write %s: %v", target, err)
		}
	}

	var rows []core.Recorded
	for i := range envelope.Findings {
		found := &envelope.Findings[i]
		row := core.Recorded{Code: found.Code, Symbol: found.Symbol.Ref, Path: found.Position.Path}
		if core.Recordable(found) && !slices.Contains(rows, row) {
			rows = append(rows, row)
		}
	}
	provenance := core.Provenance{Analyzer: envelope.Analyzer.Name, Version: envelope.Analyzer.Version}
	kept, err := heldRows(target, false)
	if err == nil {
		err = writeBaseline(t.Context(), target, rows, provenance, &kept)
	}
	written, readErr := os.ReadFile(target)
	if readErr != nil {
		t.Fatalf("read the baseline %s: %v", target, readErr)
	}
	if refused != nil {
		var want struct {
			ExitCode int `json:"exit_code"`
		}
		if err := json.Unmarshal(refused, &want); err != nil {
			t.Fatalf("Setup: decode %s/expected-error.json: %v", dir, err)
		}
		if err == nil || want.ExitCode != vocab.ExitFailure {
			t.Errorf("the write over %s/existing.json = %v, ending the run with %d, want it refused with exit code %d",
				dir, err, vocab.ExitFailure, want.ExitCode)
		}
		if !bytes.Equal(written, existing) {
			t.Errorf("the refused write over %s/existing.json left\n%s\nwant the document as it was\n%s", dir, written, existing)
		}
		return
	}
	if err != nil {
		t.Fatalf("the write of %s = %v, want the document", dir, err)
	}
	if got, want := vectorRowMembers(t, "the written baseline", written), vectorRowMembers(t, dir+"/expected.json", expected); !reflect.DeepEqual(got, want) {
		t.Errorf("the rows one round records from %s = %+v, want %+v", dir, got, want)
	}
	if !bytes.Equal(written, expected) {
		t.Errorf("the baseline one round writes from %s =\n%s\nwant the bytes of %s/expected.json\n%s", dir, written, dir, expected)
	}
}

// vectorFile reads one file of a published baseline case, or nil when the case has
// none.
func vectorFile(t *testing.T, dir, name string) []byte {
	t.Helper()

	body, err := spec.Vectors.ReadFile(path.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("Setup: read %s/%s: %v", dir, name, err)
	}
	return body
}

// vectorRowMembers decodes the rows of one baseline document, each by the members it
// holds, so a member a row leaves out compares as left out.
func vectorRowMembers(t *testing.T, what string, body []byte) []map[string]any {
	t.Helper()

	var document struct {
		Description string           `json:"description"`
		Baseline    []map[string]any `json:"baseline"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	if document.Baseline == nil {
		return []map[string]any{}
	}
	return document.Baseline
}

// baselineVectorRows decodes the rows of one baseline document.
func baselineVectorRows(t *testing.T, what string, body []byte) []baselineVectorRow {
	t.Helper()

	var document struct {
		Description string              `json:"description"`
		Baseline    []baselineVectorRow `json:"baseline"`
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&document); err != nil {
		t.Fatalf("decode %s: %v", what, err)
	}
	if document.Baseline == nil {
		return []baselineVectorRow{}
	}
	return document.Baseline
}

// baselineFixpointModule is a target whose baseline needs two rounds and leaves a
// document row out: a dead type whose field falls with it until the type's row marks
// it live, an uncalled function whose parameter its body never reads, and a
// configured root that matches nothing.
func baselineFixpointModule(t *testing.T) string {
	t.Helper()

	return writeModule(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.27.1\n",
		"app.go": "package main\n\nfunc main() {}\n\n" +
			"// spare is used by nothing, and its field is read by nothing.\n" +
			"type spare struct {\n\tfield int\n}\n\n" +
			"// feed is called by nothing and never reads chunk.\n" +
			"func feed(chunk []byte) int {\n\treturn 1\n}\n",
		repositoryDocument: `{"target": {"kind": "application"}, "roots": {"patterns": ["go://example.com/app#Absent"]}}`,
	})
}

func TestAnalyzeWritesTheBaselineFixpointAndNoDocumentRow(t *testing.T) {
	t.Parallel()
	dir := baselineFixpointModule(t)
	baseline := filepath.Join(dir, core.BaselineFileName)
	runAnalyze(t, dir, "--baseline-write="+baseline)

	body, err := os.ReadFile(baseline)
	if err != nil {
		t.Fatalf("read the baseline %s: %v", baseline, err)
	}
	got := baselineVectorRows(t, baseline, body)
	codes := make([]string, len(got))
	for i := range got {
		codes[i] = got[i].Code + " " + got[i].Symbol
	}
	want := []string{
		"DS1002 go://example.com/app#spare",
		"DS1002 go://example.com/app#feed",
		"DS1401 go://example.com/app#feed(chunk)",
		"DS1003 go://example.com/app#spare.field",
	}
	if !slices.Equal(codes, want) {
		t.Errorf("analyze --baseline-write recorded the rows %q, want %q: the rows of every round, the second "+
			"recording the field the first round's row exposed, and none for the configured root that matches nothing",
			codes, want)
	}
}

func TestAnalyzeReadsBackTheBaselineItWroteWithNoStaleRow(t *testing.T) {
	t.Parallel()
	dir := baselineFixpointModule(t)
	baseline := filepath.Join(dir, core.BaselineFileName)
	runAnalyze(t, dir, "--baseline-write="+baseline)

	got := runAnalyze(t, dir)
	envelope := envelopeAt(t, got.reportPath)
	if want := contractExitCodes(t)["findings"]; got.code != want {
		t.Fatalf("analyze over the baseline it wrote = %d, want %d for the root that matches nothing\nstderr: %s",
			got.code, want, got.stderr)
	}
	if len(envelope.StaleSuppressions) != 0 {
		t.Errorf("analyze over the baseline it wrote reports %d stale rows, want none: %+v",
			len(envelope.StaleSuppressions), envelope.StaleSuppressions)
	}
	var reported []vocab.Code
	for i := range envelope.Findings {
		reported = append(reported, envelope.Findings[i].Code)
	}
	if !slices.Equal(reported, []vocab.Code{vocab.UnmatchedRoot}) {
		t.Errorf("analyze over the baseline it wrote reports %v, want only the %s no row can withhold", reported, vocab.UnmatchedRoot)
	}
}

func TestAnalyzeWritesItsOwnRowsAndKeepsTheOtherSchemesRows(t *testing.T) {
	t.Parallel()
	dir := baselineFixpointModule(t)
	baseline := filepath.Join(dir, core.BaselineFileName)
	const other = `{"code": "DS1301", "symbol": "ts://@example/app/src/a.ts#A.b", "path": "src/a.ts", "reason": "recorded by deadset-ts 7.0.0"}`
	if err := sandbox.WriteFile(baseline, []byte(`{"baseline": [`+other+`]}`), 0o600); err != nil {
		t.Fatalf("Setup: write %s: %v", baseline, err)
	}
	runAnalyze(t, dir, "--baseline-write="+baseline)

	body, err := os.ReadFile(baseline)
	if err != nil {
		t.Fatalf("read the baseline %s: %v", baseline, err)
	}
	got := baselineVectorRows(t, baseline, body)
	symbols := make([]string, len(got))
	for i := range got {
		symbols[i] = got[i].Symbol
	}
	want := []string{
		"go://example.com/app#spare", "go://example.com/app#feed", "go://example.com/app#feed(chunk)",
		"go://example.com/app#spare.field", "ts://@example/app/src/a.ts#A.b",
	}
	if !slices.Equal(symbols, want) {
		t.Errorf("analyze --baseline-write over a document holding a ts:// row wrote the rows %q, want %q: this analyzer's rows, then the other scheme's as the document held them",
			symbols, want)
	}
}

// A row of a scheme no analyzer of the run implements is kept unread, and the
// document orders its rows by their schemes compared bytewise.
func TestAnalyzeKeepsAThirdSchemesRowInBytewiseSchemeOrder(t *testing.T) {
	t.Parallel()
	dir := baselineFixpointModule(t)
	baseline := filepath.Join(dir, core.BaselineFileName)
	const rows = `{"code": "DS1301", "symbol": "ts://@example/app/src/a.ts#A.b", "path": "src/a.ts", "reason": "recorded by deadset-ts 7.0.0"},
  {"code": "DS1001", "symbol": "js://example/app/a.js#A", "path": "a.js", "reason": "recorded by a third analyzer"}`
	if err := sandbox.WriteFile(baseline, []byte(`{"baseline": [`+rows+`]}`), 0o600); err != nil {
		t.Fatalf("Setup: write %s: %v", baseline, err)
	}
	runAnalyze(t, dir, "--baseline-write="+baseline)

	body, err := os.ReadFile(baseline)
	if err != nil {
		t.Fatalf("read the baseline %s: %v", baseline, err)
	}
	got := baselineVectorRows(t, baseline, body)
	symbols := make([]string, len(got))
	for i := range got {
		symbols[i] = got[i].Symbol
	}
	want := []string{
		"go://example.com/app#spare", "go://example.com/app#feed", "go://example.com/app#feed(chunk)",
		"go://example.com/app#spare.field", "js://example/app/a.js#A", "ts://@example/app/src/a.ts#A.b",
	}
	if !slices.Equal(symbols, want) {
		t.Errorf("analyze --baseline-write over a document holding a js:// and a ts:// row wrote the rows %q, want %q", symbols, want)
	}
}

// A record of another scheme is checked only for the form every record shares,
// the reference shape every document checks (symbol-ref.md): one of that form
// binds nothing here, whatever its own language's grammar says of it, and one
// outside it, a space in its scope or no fragment among them, ends the run with the
// usage code (grammar/suppression.md).
func TestAnotherSchemesIgnoreEntryIsCheckedOnlyForTheFormEveryRecordShares(t *testing.T) {
	t.Parallel()
	for symbol, want := range map[string]int{
		"py://example/app#thing":                   contractExitCodes(t)["findings"],
		"ts://@example/app/src/Panel.vue#Row.dead": contractExitCodes(t)["findings"],
		"py://example/app#th\ning":                 vocab.ExitUsage,
		"ts://not a reference":                     vocab.ExitUsage,
		"py:/example/app#thing":                    vocab.ExitUsage,
	} {
		t.Run(symbol, func(t *testing.T) {
			t.Parallel()
			dir := baselineFixpointModule(t)
			quoted, err := json.Marshal(symbol)
			if err != nil {
				t.Fatalf("Setup: quote %q: %v", symbol, err)
			}
			entry := `{"ignore": [{"code": "DS1002", "symbol": ` + string(quoted) + `, "path": "app.go", "reason": "recorded by hand"}]}`
			if err := sandbox.WriteFile(filepath.Join(dir, core.IgnoreFileName), []byte(entry), 0o600); err != nil {
				t.Fatalf("Setup: write the ignore file: %v", err)
			}
			got := runAnalyze(t, dir)
			if got.code != want {
				t.Fatalf("analyze with an ignore entry naming %q = %d, want %d\nstderr: %s", symbol, got.code, want, got.stderr)
			}
			if want != vocab.ExitUsage {
				if totals := envelopeAt(t, got.reportPath).Totals; totals.SuppressionsInEffect != 0 || totals.ReasonsRecorded != 0 || totals.StaleSuppressions != 0 {
					t.Errorf("analyze with an ignore entry naming %q totals %+v, want it in no total and under no code", symbol, totals)
				}
			}
		})
	}
}

// A baseline the run reads and cannot is a refused document, the usage code,
// while a write over a document it cannot read is refused with the failure code
// and leaves it as it was.
func TestAMalformedBaselineIsAUsageErrorAndAWriteOverOneAFailure(t *testing.T) {
	t.Parallel()
	const malformed = `{"baseline": [{"symbol": "go://example.com/app#spare"}]}`
	dir := baselineFixpointModule(t)
	if err := sandbox.WriteFile(filepath.Join(dir, core.BaselineFileName), []byte(malformed), 0o600); err != nil {
		t.Fatalf("Setup: write the target's baseline: %v", err)
	}
	if got := runAnalyze(t, dir); got.code != vocab.ExitUsage {
		t.Errorf("analyze over a malformed baseline = %d, want %d\nstderr: %s", got.code, vocab.ExitUsage, got.stderr)
	}

	dir = baselineFixpointModule(t)
	baseline := filepath.Join(sandbox.Dir(t), core.BaselineFileName)
	if err := sandbox.WriteFile(baseline, []byte(malformed), 0o600); err != nil {
		t.Fatalf("Setup: write %s: %v", baseline, err)
	}
	if got := runAnalyze(t, dir, "--baseline-write="+baseline); got.code != vocab.ExitFailure {
		t.Errorf("analyze --baseline-write over a malformed baseline = %d, want %d\nstderr: %s", got.code, vocab.ExitFailure, got.stderr)
	}
	if body, err := os.ReadFile(baseline); err != nil || string(body) != malformed {
		t.Errorf("the refused write left %q, %v, want the document as it was", body, err)
	}
}

// A baseline write over a document past the Contract's bound refuses it with the
// usage code before reading it whole, wherever it is, and leaves it as it was.
func TestABaselineWriteOverADocumentPastTheBoundLeavesItUnread(t *testing.T) {
	t.Parallel()
	over := paddedTo(`{"baseline": []}`, documentCap+1)
	for _, c := range []struct {
		name     string
		inTarget bool
	}{
		{name: "at the target root", inTarget: true},
		{name: "outside the target", inTarget: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := baselineFixpointModule(t)
			baseline := filepath.Join(sandbox.Dir(t), core.BaselineFileName)
			if c.inTarget {
				baseline = filepath.Join(dir, core.BaselineFileName)
			}
			if err := sandbox.WriteFile(baseline, []byte(over), 0o600); err != nil {
				t.Fatalf("Setup: write %s: %v", baseline, err)
			}
			got := runAnalyze(t, dir, "--baseline-write="+baseline)
			if got.code != vocab.ExitUsage || !bytes.Contains([]byte(got.stderr), []byte("16777216")) {
				t.Errorf("analyze --baseline-write over a baseline of %d bytes = %d, stderr %q, want %d naming the bound", len(over), got.code, got.stderr, vocab.ExitUsage)
			}
			if body, err := os.ReadFile(baseline); err != nil || string(body) != over {
				t.Errorf("the refused write left %d bytes, %v, want the document as it was", len(body), err)
			}
		})
	}
}

// rootedBaselineModule is an application whose configuration roots its main function:
// Wide is exported and called only by main, and calls the private inner; api.Serve is
// exported from a package outside internal; spare and extra are called by nothing.
// Its baseline holds a Go DS1501 row on Wide, a Go DS1502 row on Serve, a Go DS1002
// row on spare, an obsolete Go DS1002 row on gone, which no declaration carries, and
// a TS DS1501 row; extra has none. calls is how main calls Wide.
func rootedBaselineModule(t *testing.T, calls string) (dir, baseline string) {
	t.Helper()

	dir = writeModule(t, map[string]string{
		"go.mod":         "module example.com/app\n\ngo 1.27.1\n",
		"main.go":        "package main\n\nimport \"example.com/app/pkg/api\"\n\nfunc main() { println(" + calls + "api.Serve()) }\n\n// Wide is exported and called only here.\nfunc Wide() int { return inner() }\n\nfunc inner() int { return 1 }\n\nfunc spare() {}\n\nfunc extra() {}\n",
		"pkg/api/api.go": "package api\n\n// Serve serves.\nfunc Serve() int { return 2 }\n",
		core.BaselineFileName: `{"baseline": [
  {"code": "DS1501", "symbol": "go://example.com/app#Wide", "path": "main.go", "reason": "recorded by deadset-go 1.15.0"},
  {"code": "DS1502", "symbol": "go://example.com/app/pkg/api#Serve", "path": "pkg/api/api.go", "reason": "recorded by deadset-go 1.15.0"},
  {"code": "DS1002", "symbol": "go://example.com/app#spare", "path": "main.go", "reason": "recorded by deadset-go 1.15.0"},
  {"code": "DS1002", "symbol": "go://example.com/app#gone", "path": "main.go", "reason": "recorded by deadset-go 1.15.0"},
  {"code": "DS1501", "symbol": "ts://@example/app/src/a.ts#A", "path": "src/a.ts", "reason": "recorded by deadset-ts 7.0.0"}
]}`,
		repositoryDocument: `{"target": {"kind": "application"}, "roots": {"patterns": ["go://example.com/app#main"]}}`,
	})
	return dir, filepath.Join(dir, core.BaselineFileName)
}

// rootedWrite runs one baseline write over the rooted module and returns the rows
// it held and the rows it wrote, refusing a run that failed or wrote nothing new.
func rootedWrite(t *testing.T, dir, baseline string) (held, written []baselineVectorRow) {
	t.Helper()
	before, err := os.ReadFile(baseline)
	if err != nil {
		t.Fatalf("Setup: read %s: %v", baseline, err)
	}
	got := runAnalyze(t, dir, "--baseline-write="+baseline)
	if got.code != vocab.ExitClean && got.code != vocab.ExitFindings {
		t.Fatalf("analyze --baseline-write = %d, want a verdict\nstderr:\n%s", got.code, got.stderr)
	}
	after, err := os.ReadFile(baseline)
	if err != nil {
		t.Fatalf("read the baseline %s: %v", baseline, err)
	}
	return baselineVectorRows(t, baseline, before), baselineVectorRows(t, baseline, after)
}

// checkRootedRows holds a rooted write's rows to what the write must do: every
// narrowing row and the other scheme's row exactly as the document held them, the
// DS1002 row on spare recorded again, a new DS1002 row on extra, no row on gone and
// none on Wide or inner, and nothing else.
func checkRootedRows(t *testing.T, held, written []baselineVectorRow) {
	t.Helper()
	var want []baselineVectorRow
	for _, row := range held {
		if row.Code != string(vocab.UnusedUnexported) {
			want = append(want, row)
		}
	}
	for _, row := range want {
		if !slices.Contains(written, row) {
			t.Errorf("the rooted write dropped or changed the row %+v: it wrote %+v", row, written)
		}
	}
	for _, name := range []string{"spare", "extra"} {
		if !slices.ContainsFunc(written, func(row baselineVectorRow) bool {
			return row.Code == string(vocab.UnusedUnexported) && row.Symbol == "go://example.com/app#"+name && strings.HasPrefix(row.Reason, "recorded by deadset-go")
		}) {
			t.Errorf("the rooted write wrote %+v, want a DS1002 row on %s", written, name)
		}
	}
	if len(written) != len(want)+2 {
		t.Errorf("the rooted write wrote %d rows %+v, want the %d kept and the two DS1002 rows, and none on gone, Wide or inner", len(written), written, len(want))
	}
}

// A baseline write in a target that configures a root the Go analysis reads keeps
// every Go row of a narrowing kind as the document held it and records none, since
// the root withholds every such finding, and keeps the other scheme's row; it
// records the ordinary rows as with no root, a new one on extra and spare's again,
// and removes the obsolete one on gone. A fresh run reads the document back with
// no stale row and both DS1002 rows in effect. The kept DS1501 row still marks
// Wide live, so once main stops calling Wide, neither Wide nor the inner it calls
// is reported.
func TestARootedBaselineWriteKeepsEveryNarrowingRow(t *testing.T) {
	t.Parallel()
	dir, baseline := rootedBaselineModule(t, "Wide() + ")
	held, written := rootedWrite(t, dir, baseline)
	checkRootedRows(t, held, written)
	after, err := os.ReadFile(baseline)
	if err != nil {
		t.Fatalf("read the baseline %s: %v", baseline, err)
	}

	read := runAnalyze(t, dir)
	envelope := envelopeAt(t, read.reportPath)
	if len(envelope.StaleSuppressions) != 0 || envelope.Totals.SuppressionsInEffect != 2 {
		t.Errorf("the read-back reports %d stale rows and %d in effect, want none stale and the two DS1002 rows in effect: %+v",
			len(envelope.StaleSuppressions), envelope.Totals.SuppressionsInEffect, envelope.StaleSuppressions)
	}

	dir, _ = rootedBaselineModule(t, "")
	if err := sandbox.WriteFile(filepath.Join(dir, core.BaselineFileName), after, 0o600); err != nil {
		t.Fatalf("Setup: write the baseline the first tree wrote: %v", err)
	}
	unreferenced := envelopeAt(t, runAnalyze(t, dir).reportPath)
	for i := range unreferenced.Findings {
		if ref := unreferenced.Findings[i].Symbol.Ref; ref == "go://example.com/app#Wide" || ref == "go://example.com/app#inner" {
			t.Errorf("with Wide uncalled the run reports %s %s, want it live through the kept DS1501 row", unreferenced.Findings[i].Code, ref)
		}
	}
}

// A rooted write's rounds read the narrowing rows it keeps, so a declaration only a
// kept row keeps live records no row either: with Wide uncalled from the start, the
// write keeps the narrowing rows, records nothing for Wide or inner, and the
// document read back reports no stale row and neither of them.
func TestARootedBaselineWritesRoundsReadTheRowsItKeeps(t *testing.T) {
	t.Parallel()
	dir, baseline := rootedBaselineModule(t, "")
	held, written := rootedWrite(t, dir, baseline)
	checkRootedRows(t, held, written)
	envelope := envelopeAt(t, runAnalyze(t, dir).reportPath)
	if len(envelope.StaleSuppressions) != 0 {
		t.Errorf("the read-back reports the stale rows %+v, want none", envelope.StaleSuppressions)
	}
	for i := range envelope.Findings {
		if ref := envelope.Findings[i].Symbol.Ref; ref == "go://example.com/app#Wide" || ref == "go://example.com/app#inner" {
			t.Errorf("the read-back reports %s %s, want it live through the kept DS1501 row", envelope.Findings[i].Code, ref)
		}
	}
}

// A rooted target's first baseline write records no row of a narrowing kind, and
// every other row it records is a row the same target's unrooted write records:
// the root changes the row set by the narrowing kinds alone. Entry is rooted and
// already called; the exported Wide it calls is reported DS1501 with no root, and
// a module outside the target imports the package and calls Wide.
func TestARootedFirstBaselineWriteRecordsTheUnrootedRowsLessNarrowing(t *testing.T) {
	t.Parallel()
	written := make(map[bool][]baselineVectorRow)
	for _, rooted := range []bool{false, true} {
		roots := ""
		if rooted {
			roots = `, "roots": {"patterns": ["go://example.com/app/internal/hooks#Entry"]}`
		}
		dir := writeModule(t, map[string]string{
			"go.mod":                  "module example.com/app\n\ngo 1.27.1\n",
			"main.go":                 "package main\n\nimport \"example.com/app/internal/hooks\"\n\nfunc main() { hooks.Entry(); spare() }\n\nfunc spare() {}\n\nfunc unused() {}\n",
			"internal/hooks/hooks.go": "package hooks\n\n// Entry is the configured root.\nfunc Entry() int { return Wide() }\n\n// Wide is called by Entry and by the addon module.\nfunc Wide() int { return inner() }\n\nfunc inner() int { return 1 }\n",
			"addon/go.mod":            "module example.com/app/addon\n\ngo 1.27.1\n",
			"addon/addon.go":          "package addon\n\nimport \"example.com/app/internal/hooks\"\n\nvar _ = hooks.Wide()\n",
			repositoryDocument:        `{"target": {"kind": "application"}, "analysis": {"min_confidence": "possible"}` + roots + `}`,
		})
		baseline := filepath.Join(dir, core.BaselineFileName)
		if got := runAnalyze(t, dir, "--baseline-write="+baseline); got.code == vocab.ExitUsage || got.code == vocab.ExitFailure {
			t.Fatalf("rooted %v: analyze --baseline-write = %d, want a verdict\nstderr:\n%s", rooted, got.code, got.stderr)
		}
		body, err := os.ReadFile(baseline)
		if err != nil {
			t.Fatalf("rooted %v: the write wrote no baseline: %v", rooted, err)
		}
		written[rooted] = baselineVectorRows(t, baseline, body)
	}
	unrooted := slices.DeleteFunc(slices.Clone(written[false]), func(row baselineVectorRow) bool {
		return row.Code == string(vocab.UnnecessaryExport) || row.Code == string(vocab.UnnecessaryExposure)
	})
	if len(unrooted) == len(written[false]) {
		t.Fatalf("Setup: the unrooted write recorded %+v, want a narrowing row among them", written[false])
	}
	if !slices.Equal(written[true], unrooted) {
		t.Errorf("the rooted first write recorded %+v, want the unrooted rows less the narrowing kinds' %+v", written[true], unrooted)
	}
}

// A baseline write reads the rows of another scheme as it replaces the document,
// so a row another analyzer wrote while this write's rounds ran is kept; in a
// rooted target, a write whose go:// narrowing rows changed meanwhile is refused
// and leaves the document as it is.
func TestABaselineWriteReadsTheOtherSchemesRowsAsItReplaces(t *testing.T) {
	t.Parallel()
	const tsRow = `{"code": "DS1501", "symbol": "ts://@example/app/src/a.ts#A", "path": "src/a.ts", "reason": "recorded by deadset-ts 7.0.0"}`
	p := core.Provenance{Analyzer: "deadset-go", Version: "2.0.0"}

	t.Run("an_unrooted_write", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(sandbox.Dir(t), core.BaselineFileName)
		writeDocument(t, filepath.Dir(path), core.BaselineFileName, `{"baseline": []}`)
		kept, err := heldRows(path, false)
		if err != nil {
			t.Fatalf("heldRows = %v", err)
		}
		writeDocument(t, filepath.Dir(path), core.BaselineFileName, `{"baseline": [`+tsRow+`]}`)
		if err := writeBaseline(t.Context(), path, nil, p, &kept); err != nil {
			t.Fatalf("writeBaseline = %v", err)
		}
		body, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(body), "ts://@example/app/src/a.ts#A") {
			t.Errorf("the write left\n%s\n%v, want the TypeScript row written meanwhile kept", body, err)
		}
	})
	t.Run("a_rooted_write_whose_narrowing_rows_changed", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(sandbox.Dir(t), core.BaselineFileName)
		writeDocument(t, filepath.Dir(path), core.BaselineFileName,
			`{"baseline": [{"code": "DS1501", "symbol": "go://example.com/app#Wide", "path": "main.go", "reason": "recorded by deadset-go 1.15.0"}]}`)
		kept, err := heldRows(path, true)
		if err != nil {
			t.Fatalf("heldRows = %v", err)
		}
		writeDocument(t, filepath.Dir(path), core.BaselineFileName, "{\n  \"baseline\": [\n    "+
			`{"code": "DS1501", "symbol": "go://example.com/app#Wide", "path": "main.go", "reason": "recorded by deadset-go 1.15.0"},`+"\n    "+tsRow+"\n  ]\n}\n")
		if err := writeBaseline(t.Context(), path, nil, p, &kept); err != nil {
			t.Fatalf("writeBaseline over the same Go row reformatted beside a new TypeScript row = %v, want the write", err)
		}
		if body, err := os.ReadFile(path); err != nil || !strings.Contains(string(body), "ts://@example/app/src/a.ts#A") || !strings.Contains(string(body), "go://example.com/app#Wide") {
			t.Errorf("the write left\n%s\n%v, want the kept Go row and the TypeScript row", body, err)
		}
		const changed = `{"baseline": []}`
		writeDocument(t, filepath.Dir(path), core.BaselineFileName, changed)
		if err := writeBaseline(t.Context(), path, nil, p, &kept); !errors.Is(err, errBaselineChanged) {
			t.Errorf("writeBaseline = %v, want %v", err, errBaselineChanged)
		}
		if body, err := os.ReadFile(path); err != nil || string(body) != changed {
			t.Errorf("the refused write left %q, %v, want the document as it was", body, err)
		}
	})
}

// A rooted write whose document fits the Contract's bound as it is written, but
// whose canonical encoding, indented and with the standard description, would
// not, is refused, and the document stays as it was, so the next run can read it.
func TestARootedBaselineWritePastTheBoundOnceEncodedLeavesTheDocument(t *testing.T) {
	t.Parallel()
	const head = `{"baseline":[{"code":"DS1501","symbol":"go://example.com/app#Wide","path":"main.go","reason":"`
	const tail = `"}]}`
	compact := head + strings.Repeat("r", documentCap-len(head)-len(tail)-16) + tail
	path := filepath.Join(sandbox.Dir(t), core.BaselineFileName)
	writeDocument(t, filepath.Dir(path), core.BaselineFileName, compact)
	kept, err := heldRows(path, true)
	if err != nil {
		t.Fatalf("heldRows over %d bytes = %v, want the document read", len(compact), err)
	}
	if err := writeBaseline(t.Context(), path, nil, core.Provenance{Analyzer: "deadset-go", Version: "2.0.0"}, &kept); err == nil {
		t.Errorf("writeBaseline over %d bytes = nil, want a refusal naming the bound", len(compact))
	}
	if body, err := os.ReadFile(path); err != nil || string(body) != compact {
		t.Errorf("the refused write left %d bytes, %v, want the %d it held", len(body), err, len(compact))
	}
}
