package main

import (
	"bytes"
	"maps"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/load"
	core "github.com/cplieger/deadset-spec/v8/suppress"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// explained is one run of the explain verb: what it wrote to each stream and the
// code it returned.
type explained struct {
	stdout string
	stderr string
	code   int
}

// runExplain invokes the verb over dir with the arguments given, from the target, so
// a position the answer prints is the target-relative one every other verb prints.
func runExplain(t *testing.T, dir string, args ...string) explained {
	t.Helper()

	return explained(invokedIn(t, dir, append([]string{"explain", "--target=."}, args...)...))
}

func TestExplainAnswersAboutAReportedSymbolWithWhatTheFindingCarries(t *testing.T) {
	t.Parallel()
	got := runExplain(t, findingsFixture(t, `{"target": {"kind": "application"}}`), "go://example.com/app#forgotten")

	if want := contractExitCodes(t)["clean"]; got.code != want {
		t.Fatalf("explain over a reported symbol = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	if got.stderr != "" {
		t.Errorf("explain wrote %q to stderr, want nothing: the answer is on stdout", got.stderr)
	}
	for _, want := range []string{
		"symbol: go://example.com/app#forgotten",
		"declaration: function forgotten",
		"position: app.go:9:6",
		"answer: reported",
		"code: DS1002 unused-unexported",
		"message: unexported function forgotten has no reference in the target",
		"class: certain",
		"confidence: certain",
		"liveness relation: reference-counting",
		"configurations: " + load.HostConfiguration().ID,
		"loaded consumers: none",
	} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
		}
	}
}

func TestExplainAnswersAboutALiveSymbolWithAPathFromARoot(t *testing.T) {
	t.Parallel()
	got := runExplain(t, findingsFixture(t, `{"target": {"kind": "application"}}`), "go://example.com/app#used")

	if want := contractExitCodes(t)["clean"]; got.code != want {
		t.Fatalf("explain over a live symbol = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	for _, want := range []string{
		"answer: live",
		"live under: reference-counting reachability",
		// The path is the one reference the entry point makes, from the root the
		// entry point is.
		"reached from: root main app.go:3:6",
		"reference: app.go:3:15\tcall\tapp.go:3:6 -> app.go:6:6",
	} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
		}
	}
	// A path of real references: every hop the answer prints is a reference of the
	// graph, so the number of hops is the number of reference lines.
	if got, want := strings.Count(got.stdout, "\n  reference: "), 1; got != want {
		t.Errorf("the answer prints %d hops, want %d: the entry point reaches the declaration directly", got, want)
	}
}

func TestExplainAnswersAboutARootWithTheRootKind(t *testing.T) {
	t.Parallel()
	got := runExplain(t, findingsFixture(t, `{"target": {"kind": "application"}}`), "go://example.com/app#main")

	if want := contractExitCodes(t)["clean"]; got.code != want {
		t.Fatalf("explain over a root = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	for _, want := range []string{"answer: live", "root: main"} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
		}
	}
	// A symbol that is itself a root is reached by the empty path, so no hop is
	// printed for it.
	if strings.Contains(got.stdout, "\n  reference: ") {
		t.Errorf("explain stdout =\n%s\nwant no reference hop: the symbol is the root the walk starts at", got.stdout)
	}
}

func TestExplainAnswersAboutARetainedSymbolWithEveryClassThatHeldIt(t *testing.T) {
	t.Parallel()
	got := runExplain(t, retainedModule(t), "go://example.com/app#sink.Write")

	if want := contractExitCodes(t)["clean"]; got.code != want {
		t.Fatalf("explain over a retained symbol = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	for _, want := range []string{
		"answer: retained",
		"held back by: 1 exemption class",
		"class: interface-satisfaction",
	} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
		}
	}
	// The class names the site the evidence was found at and the clause naming that
	// evidence, which is what a maintainer goes and looks at.
	for line := range strings.SplitSeq(got.stdout, "\n") {
		if !strings.HasPrefix(line, "  class: ") {
			continue
		}
		if fields := strings.Split(strings.TrimPrefix(line, "  class: "), "\t"); len(fields) != 3 ||
			fields[1] == "" || fields[2] == "" {
			t.Errorf("the class line is %q, want the class, the site and the clause naming the evidence", line)
		}
	}
}

// retainedModule is a module whose one unreferenced method satisfies a standard
// interface, so an exemption class holds it back rather than the run reporting it.
func retainedModule(t *testing.T) string {
	t.Helper()

	return writeModule(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.27.1\n",
		"app.go": "package main\n\nimport (\n\t\"io\"\n\t\"strings\"\n)\n\n" +
			"func main() {\n\tvar s sink\n\tif _, err := io.Copy(&s, strings.NewReader(\"x\")); err != nil {\n" +
			"\t\tpanic(err)\n\t}\n}\n\n" +
			"// sink counts the bytes written to it.\ntype sink struct{ n int }\n\n" +
			"// Write satisfies io.Writer and is called through that interface alone.\n" +
			"func (s *sink) Write(p []byte) (int, error) {\n\ts.n += len(p)\n\treturn len(p), nil\n}\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
}

// A field written and never read that an exemption holds back is a symbol the run
// would otherwise have reported, so it is retained as a dead symbol held back is.
func TestExplainAnswersAboutAWriteOnlyFieldAnExemptionHoldsBackAsRetained(t *testing.T) {
	t.Parallel()
	dir := writeModule(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.27.1\n",
		"app.go": "package main\n\nimport \"encoding/json\"\n\n" +
			"type answer struct {\n\tStatus string `json:\"status\"`\n}\n\n" +
			"func main() {\n\tvar a answer\n\ta.Status = \"ok\"\n\tb, _ := json.Marshal(a)\n\tprintln(len(b))\n}\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
	got := runExplain(t, dir, "go://example.com/app#answer.Status")

	for _, want := range []string{"answer: retained", "class: encoding-reflection"} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
		}
	}
}

func TestExplainAnswersAboutADeadSymbolNoFindingNamesWithTheKindItsConfigurationSilences(t *testing.T) {
	t.Parallel()
	got := runExplain(t, findingsFixture(t,
		`{"target": {"kind": "application"}, "severity": {"DS1002": "allow"}}`),
		"go://example.com/app#forgotten")

	if want := contractExitCodes(t)["clean"]; got.code != want {
		t.Fatalf("explain over a silenced symbol = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	// The symbol is a candidate of the sweep and no finding names it, because the
	// configuration silences the kind that would. Calling it live would be false,
	// so the answer says what it is.
	for _, want := range []string{"answer: dead", "candidate: dead under reference-counting"} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
		}
	}
}

func TestExplainResolvesASymbolByItsFragmentAndByItsDisplayName(t *testing.T) {
	t.Parallel()
	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)
	for _, named := range []string{"go://example.com/app#forgotten", "forgotten"} {
		got := runExplain(t, dir, named)
		if want := contractExitCodes(t)["clean"]; got.code != want {
			t.Errorf("explain %q = %d, want %d\nstderr: %s", named, got.code, want, got.stderr)
		}
		if !strings.Contains(got.stdout, "symbol: go://example.com/app#forgotten") {
			t.Errorf("explain %q answered about\n%s\nwant the declaration the reference names", named, got.stdout)
		}
	}
}

// A maintainer names a symbol of an encoded path by the spelling the report prints,
// the whole reference or its fragment.
func TestExplainResolvesASymbolByTheEncodedSpellingOfItsPath(t *testing.T) {
	t.Parallel()
	dir := writeModule(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.27.1\n",
		"app.go": "package main\n\nimport cpp \"example.com/app/c++\"\n\nfunc main() { cpp.Run() }\n",
		"c++/c.go": "// Package cpp declares what the entry point calls.\npackage cpp\n\n" +
			"// Run is what the entry point calls.\nfunc Run() {}\n",
		"my file.go":       "package main\n\nfunc helper() {}\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
	for named, want := range map[string]string{
		"go://example.com/app/c%2B%2B#Run": "symbol: go://example.com/app/c%2B%2B#Run",
		"my%20file.go:file":                "symbol: go://example.com/app#my%20file.go:file",
		"go://example.com/app#helper":      "symbol: go://example.com/app#helper",
	} {
		got := runExplain(t, dir, named)
		if code := contractExitCodes(t)["clean"]; got.code != code {
			t.Errorf("explain %q = %d, want %d\nstderr: %s", named, got.code, code, got.stderr)
		}
		if !strings.Contains(got.stdout, want) {
			t.Errorf("explain %q answered about\n%s\nwant %q", named, got.stdout, want)
		}
	}
}

func TestExplainRefusesASymbolTheTargetDoesNotHoldAndPrintsThePartialMatches(t *testing.T) {
	t.Parallel()
	got := runExplain(t, findingsFixture(t, `{"target": {"kind": "application"}}`), "forgot")

	if want := contractExitCodes(t)["usage"]; got.code != want {
		t.Errorf("explain over a symbol the target does not hold = %d, want %d", got.code, want)
	}
	if got.stdout != "" {
		t.Errorf("explain wrote %q to stdout, want nothing: no symbol was explained", got.stdout)
	}
	for _, want := range []string{`"forgot" names no one symbol`, "go://example.com/app#forgotten\tapp.go:9:6"} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("explain stderr =\n%s\nwant it to contain %q", got.stderr, want)
		}
	}
}

func TestExplainRefusesASymbolSeveralDeclarationsAnswerAndNamesThem(t *testing.T) {
	t.Parallel()
	dir := writeModule(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.27.1\n",
		"app.go": "package main\n\nimport \"example.com/app/one\"\n\nfunc main() { one.Shared() }\n\n" +
			"// Shared shares a bare name with a declaration of another package.\nfunc Shared() {}\n",
		"one/one.go": "// Package one declares a symbol whose bare name another package also declares.\npackage one\n\n" +
			"// Shared is what the entry point calls.\nfunc Shared() {}\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
	got := runExplain(t, dir, "Shared")

	if want := contractExitCodes(t)["usage"]; got.code != want {
		t.Errorf("explain over an ambiguous name = %d, want %d\nstdout: %s", got.code, want, got.stdout)
	}
	for _, want := range []string{"go://example.com/app#Shared", "go://example.com/app/one#Shared"} {
		if !strings.Contains(got.stderr, want) {
			t.Errorf("explain stderr =\n%s\nwant it to name the candidate %q", got.stderr, want)
		}
	}
}

func TestExplainAnswersTheThreeSpellingsTheContractsTableGivesTheRequest(t *testing.T) {
	t.Parallel()
	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)
	for _, spelling := range whyFlags {
		got := runExplain(t, dir, "--"+spelling+"=go://example.com/app#forgotten")
		if want := contractExitCodes(t)["clean"]; got.code != want {
			t.Errorf("explain --%s = %d, want %d\nstderr: %s", spelling, got.code, want, got.stderr)
		}
		// The four spellings are one request: the answer is the state the symbol
		// is in, whichever spelling asked.
		if !strings.Contains(got.stdout, "answer: reported") {
			t.Errorf("explain --%s answered\n%s\nwant the state the symbol is in", spelling, got.stdout)
		}
	}
}

func TestExplainAnswersFromTheAnalysisTheReportIsBuiltFrom(t *testing.T) {
	t.Parallel()
	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)

	// Every reported symbol of the run gets the reported answer, and the code the
	// answer names is the code the report names.
	report := reportOfDir(t, dir)
	for i := range report.Findings {
		found := &report.Findings[i]
		got := runExplain(t, dir, found.Symbol.Ref)
		if want := contractExitCodes(t)["clean"]; got.code != want {
			t.Fatalf("explain %s = %d, want %d\nstderr: %s", found.Symbol.Ref, got.code, want, got.stderr)
		}
		if !strings.Contains(got.stdout, "answer: reported") {
			t.Errorf("explain %s answered\n%s\nwant the reported answer: the report names it", found.Symbol.Ref, got.stdout)
		}
		if want := "code: " + string(found.Code) + " " + found.Kind; !strings.Contains(got.stdout, want) {
			t.Errorf("explain %s answered\n%s\nwant it to name %q as the report does", found.Symbol.Ref, got.stdout, want)
		}
	}
}

func TestExplainIsTheSameAnswerOnEveryRunOverOneTree(t *testing.T) {
	t.Parallel()
	dir := findingsFixture(t, `{"target": {"kind": "application"}}`)
	first := runExplain(t, dir, "go://example.com/app#used")
	second := runExplain(t, dir, "go://example.com/app#used")

	if first.stdout != second.stdout {
		t.Errorf("two explanations of one symbol differ:\n%s\n%s", first.stdout, second.stdout)
	}
}

func TestExplainListsTheDeadComponentAtTheConfiguredCascade(t *testing.T) {
	t.Parallel()
	// The orphan is the component's root and the declaration it references falls
	// with it, so the component holds two members and the cascade decides whether
	// the answer names the one that is not the root.
	files := map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.27.1\n",
		"app.go": "package main\n\nfunc main() {}\n\n" +
			"// orphan references a declaration and nothing references orphan.\n" +
			"func orphan() { fallen() }\n\n" +
			"// fallen is referenced by orphan alone.\nfunc fallen() {}\n",
	}

	for _, tc := range []struct {
		cascade  string
		wantList bool
	}{
		{cascade: "roots", wantList: false},
		{cascade: "full", wantList: true},
	} {
		t.Run(tc.cascade, func(t *testing.T) {
			t.Parallel()
			files := maps.Clone(files)
			files[repositoryDocument] = `{"target": {"kind": "application"}, ` +
				`"severity": {"DS1002": "allow"}, "reporters": {"cascade": "` + tc.cascade + `"}}`
			got := runExplain(t, writeModule(t, files), "go://example.com/app#fallen")

			if want := contractExitCodes(t)["clean"]; got.code != want {
				t.Fatalf("explain under cascade %s = %d, want %d\nstderr: %s", tc.cascade, got.code, want, got.stderr)
			}
			if want := "listed at cascade " + tc.cascade; !strings.Contains(got.stdout, want) {
				t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
			}
			if held := strings.Contains(got.stdout, "  component member: "); held != tc.wantList {
				t.Errorf("explain under cascade %s lists members %t, want %t:\n%s",
					tc.cascade, held, tc.wantList, got.stdout)
			}
		})
	}
}

func TestExplainPrefersTheProductionPathOverAShorterTestPath(t *testing.T) {
	t.Parallel()
	// The test reaches the declaration in one hop from the test root; production
	// reaches it in three from the entry point. The production path is the one the
	// sweep the report was built from counts, so it is the path the answer prints.
	dir := writeModule(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.27.1\n",
		"app.go": "package main\n\nfunc main() { a() }\n\n" +
			"// a calls b.\nfunc a() { b() }\n\n" +
			"// b calls shared.\nfunc b() { shared() }\n\n" +
			"// shared is reached from production through a chain and from a test directly.\n" +
			"func shared() {}\n",
		"app_test.go": "package main\n\nimport \"testing\"\n\n" +
			"func TestShared(t *testing.T) { shared() }\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
	got := runExplain(t, dir, "go://example.com/app#shared")

	if want := contractExitCodes(t)["clean"]; got.code != want {
		t.Fatalf("explain over the shared declaration = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	if !strings.Contains(got.stdout, "reached from: root main") {
		t.Errorf("explain stdout =\n%s\nwant the path to start at the entry point rather than at a test root", got.stdout)
	}
	if got, want := strings.Count(got.stdout, "\n  reference: "), 3; got != want {
		t.Errorf("the answer prints %d hops, want %d: the production chain is three references long", got, want)
	}
	if strings.Contains(got.stdout, "from a test file") {
		t.Errorf("explain stdout =\n%s\nwant no hop from a test file: a production path reaches the declaration", got.stdout)
	}
}

func TestExplainListsTheFindingsThatNameTheSymbolAndReportSomewhereElse(t *testing.T) {
	t.Parallel()
	// The interface is live, because the assertion names it as a type, and the run
	// reports the assertion under the interface's reference at the assertion's own
	// position. A maintainer who read that finding asks about that reference, so the
	// answer names the finding rather than only the interface's liveness.
	dir := writeModule(t, map[string]string{
		"go.mod":   "module example.com/app\n\ngo 1.27.1\n",
		"iface.go": "package main\n\n// encoder renders a payload.\ntype encoder interface {\n\tEncode() string\n}\n",
		"assert.go": "package main\n\ntype payload struct{ body string }\n\n" +
			"func (p payload) Encode() string { return p.body }\n\nvar _ encoder = payload{}\n",
		"app.go":           "package main\n\nfunc main() {\n\tp := payload{body: \"b\"}\n\tprintln(p.body)\n}\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
	got := runExplain(t, dir, "go://example.com/app#encoder")

	if want := contractExitCodes(t)["clean"]; got.code != want {
		t.Fatalf("explain over the asserted interface = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	for _, want := range []string{
		"symbol: go://example.com/app#encoder",
		"declaration: interface encoder",
		"position: iface.go:4:6",
		"answer: live",
		"also reported: DS1203 unused-satisfaction-assertion\tassert.go:7:5\tsatisfaction-assertion encoder",
	} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
		}
	}
}

func TestExplainListsTheUnusedParametersOfTheSymbol(t *testing.T) {
	t.Parallel()
	// A parameter's finding carries its own reference under the function's, so the
	// answer about the function names it.
	dir := writeModule(t, map[string]string{
		"go.mod":           "module example.com/app\n\ngo 1.27.1\n",
		"app.go":           "package main\n\nfunc scaled(value int, label string) int {\n\treturn value * 2\n}\n\nfunc main() {\n\tprintln(scaled(1, \"a\"))\n}\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
	got := runExplain(t, dir, "go://example.com/app#scaled")

	if want := contractExitCodes(t)["clean"]; got.code != want {
		t.Fatalf("explain over the function = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	if want := "also reported: DS1401 unused-parameter\tapp.go:3:24\tparameter label"; !strings.Contains(got.stdout, want) {
		t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
	}
}

func TestExplainNamesTheConsumerTestThatHoldsASymbolLiveUnderConsumerTestsProduction(t *testing.T) {
	t.Parallel()
	// Only the consumer's test calls Used, and the configuration classifies a loaded
	// consumer's test reference as production, so the sweep holds Used live through
	// that reference and the path the answer prints starts there.
	dir := writeModule(t, map[string]string{
		"target/go.mod":  "module example.com/app\n\ngo 1.27.1\n",
		"target/main.go": "package main\n\nfunc main() {}\n",
		"target/lib/lib.go": "// Package lib is called by the consumer's test alone.\npackage lib\n\n" +
			"// Used is what the consumer's test calls.\nfunc Used() string { return \"used\" }\n",
		"target/" + repositoryDocument: `{"target": {"kind": "application"}, "analysis": {"consumer_tests": "production"}}`,
		"consumer/go.mod": "module example.com/consumer\n\ngo 1.27.1\n\n" +
			"require example.com/app v0.0.0\n\nreplace example.com/app => ../target\n",
		"consumer/consumer.go": "// Package consumer calls the target from its test.\npackage consumer\n",
		"consumer/consumer_test.go": "package consumer\n\nimport (\n\t\"testing\"\n\n\t\"example.com/app/lib\"\n)\n\n" +
			"func TestUsed(t *testing.T) {\n\tif lib.Used() == \"\" {\n\t\tt.Fatal(\"empty\")\n\t}\n}\n",
		"scope.json": `{
  "target": {"id": "example.com/app", "role": "target", "path": "target"},
  "consumers": [{"id": "example.com/consumer", "role": "consumer", "path": "consumer"}]
}
`,
	})
	var stdout, stderr bytes.Buffer
	args := []string{"explain", "--scope=scope.json", "--config=target/" + repositoryDocument, "go://example.com/app/lib#Used"}
	if code := invoke(t.Context(), dir, args, &stdout, &stderr); code != vocab.ExitClean {
		t.Fatalf("invoke(%q) = %d, want %d\nstderr: %s", args, code, vocab.ExitClean, stderr.String())
	}
	got := stdout.String()
	for _, want := range []string{
		"answer: live",
		"reached from: loaded consumer example.com/consumer",
		"\tcall\t",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("invoke(%q) stdout =\n%s\nwant it to contain %q", args, got, want)
		}
	}
	for _, refused := range []string{"unreachable", "from a test file"} {
		if strings.Contains(got, refused) {
			t.Errorf("invoke(%q) stdout =\n%s\nwant no %q: the sweep counts the consumer's test as production", args, got, refused)
		}
	}
}

// A reference no identifier at its site names is printed with the rule that made
// it: a comparison reads every field of the struct it compares.
func TestExplainNamesTheRuleBehindAReadNoIdentifierNames(t *testing.T) {
	t.Parallel()
	dir := writeModule(t, map[string]string{
		"go.mod":           "module example.com/app\n\ngo 1.27.1\n",
		"app.go":           "package main\n\ntype key struct{ id int }\n\nfunc main() { println(key{} == key{}) }\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
	got := runExplain(t, dir, "go://example.com/app#key.id")

	if want := contractExitCodes(t)["clean"]; got.code != want {
		t.Fatalf("explain over a compared field = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	if want := "reference: app.go:5:29\tread via comparison\tapp.go:5:6 -> app.go:3:18"; !strings.Contains(got.stdout, want) {
		t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
	}
}

func TestExplainNamesTheConstantRepetitionBehindARead(t *testing.T) {
	t.Parallel()
	dir := writeModule(t, map[string]string{
		"go.mod":           "module example.com/app\n\ngo 1.27.1\n",
		"app.go":           "package main\n\nconst helper = 1\n\nconst (\n\ta = helper\n\tb\n)\n\nfunc main() { println(b) }\n",
		repositoryDocument: `{"target": {"kind": "application"}}`,
	})
	got := runExplain(t, dir, "go://example.com/app#helper")

	if want := contractExitCodes(t)["clean"]; got.code != want {
		t.Fatalf("explain over a repeated constant = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	if want := "reference: app.go:7:2\tread via constant-repetition\tapp.go:7:2 -> app.go:3:7"; !strings.Contains(got.stdout, want) {
		t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
	}
}

func TestExplainListsEachOfTwoReferencesALineDirectiveRendersAtOnePosition(t *testing.T) {
	t.Parallel()
	got := runExplain(t, archiveModule(t, "findings-ledger/reference-fold.txtar"), "go://example.com/app#helper")

	if want := contractExitCodes(t)["clean"]; got.code != want {
		t.Fatalf("explain over a folded reference = %d, want %d\nstderr: %s", got.code, want, got.stderr)
	}
	for _, want := range []string{"references: 2", "from a.go:4:6", "from b.go:4:6"} {
		if !strings.Contains(got.stdout, want) {
			t.Errorf("explain stdout =\n%s\nwant it to contain %q", got.stdout, want)
		}
	}
}

// A narrowing finding a configured root withholds is named by explain, since the
// report counts it nowhere: the answer says which kind the root withheld.
func TestExplainNamesANarrowingFindingAConfiguredRootWithholds(t *testing.T) {
	t.Parallel()
	dir := writeModule(t, map[string]string{
		"go.mod":                  "module example.com/app\n\ngo 1.27.1\n",
		"internal/store/store.go": "package store\n\n// Local is named only in this file.\ntype Local struct{ N int }\n\n// Read reads the state.\nfunc Read() int { return Local{N: 1}.N }\n",
		"main.go":                 "package main\n\nimport \"example.com/app/internal/store\"\n\nfunc main() { println(store.Read()) }\n",
		repositoryDocument:        `{"target": {"kind": "application"}, "roots": {"patterns": ["go://example.com/elsewhere#Gone"]}}`,
	})
	got := runExplain(t, dir, "go://example.com/app/internal/store#Local")
	if !strings.Contains(got.stdout, "withheld: DS1501 unnecessary-export, by a configured root") {
		t.Errorf("explain under a configured root printed\n%s\nwant it to name the withheld DS1501\nstderr: %s", got.stdout, got.stderr)
	}
}

// explainDormantModule is the store of narrowing-rooted.txtar under a configured root:
// two ignore entries record Local's DS1501, one names a declaration that is gone, and
// a baseline row names DS1501 on Read, which reports no narrowing finding. The root
// holds every one of them dormant.
func explainDormantModule(t *testing.T) string {
	t.Helper()

	return writeModule(t, map[string]string{
		"go.mod":                  "module example.com/app\n\ngo 1.27.1\n",
		"internal/store/store.go": "package store\n\n// Local is named only in this file.\ntype Local struct{ N int }\n\n// Read reads the state.\nfunc Read() int { return Local{N: 1}.N }\n",
		"main.go":                 "package main\n\nimport \"example.com/app/internal/store\"\n\nfunc main() { println(store.Read()) }\n",
		core.IgnoreFileName: `{
  "description": "Narrowing records.",
  "ignore": [
    { "code": "DS1501", "symbol": "go://example.com/app/internal/store#Local", "path": "internal/store/store.go", "reason": "recorded" },
    { "code": "DS1501", "symbol": "go://example.com/app/internal/store#Local", "path": "internal/store/store.go", "reason": "recorded twice" },
    { "code": "DS1501", "symbol": "go://example.com/app/internal/store#Gone", "path": "internal/store/store.go", "reason": "names a declaration that is gone" }
  ]
}
`,
		core.BaselineFileName: `{
  "description": "One narrowing row.",
  "baseline": [
    { "code": "DS1501", "symbol": "go://example.com/app/internal/store#Read", "path": "internal/store/store.go", "reason": "recorded by deadset-go 1.15.0" }
  ]
}
`,
		repositoryDocument: `{"target": {"kind": "application"}, "roots": {"patterns": ["go://example.com/elsewhere#Gone"]}}`,
	})
}

// explain names every dormant record bound to the subject, one line each with its
// mechanism, its line, its code and what holds it, since the report carries none: a
// row on a declaration that reports no narrowing finding, and two entries recording
// one finding, each with its own line. A reference no declaration carries answers
// with the dormant records that name it, and one no record names either is refused.
func TestExplainNamesTheDormantRecordsOfASubject(t *testing.T) {
	t.Parallel()
	dir := explainDormantModule(t)
	const store = "go://example.com/app/internal/store#"
	for _, tc := range []struct {
		name, symbol string
		code         int
		want         []string
	}{
		{name: "a_row_with_no_candidate", symbol: store + "Read", want: []string{
			"dormant: baseline row DS1501 at " + core.BaselineFileName + ":4 for " + store + "Read, held by a configured root",
		}},
		{name: "two_entries_on_one_finding", symbol: store + "Local", want: []string{
			"dormant: ignore entry DS1501 at " + core.IgnoreFileName + ":4 for " + store + "Local, held by a configured root",
			"dormant: ignore entry DS1501 at " + core.IgnoreFileName + ":5 for " + store + "Local, held by a configured root",
		}},
		{name: "a_declaration_that_is_gone", symbol: store + "Gone", want: []string{
			"declaration: none of the target carries this reference",
			"dormant: ignore entry DS1501 at " + core.IgnoreFileName + ":6 for " + store + "Gone, held by a configured root",
		}},
		{name: "a_reference_nothing_names", symbol: store + "Unknown", code: vocab.ExitUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := runExplain(t, dir, tc.symbol)
			if got.code != tc.code {
				t.Fatalf("explain %s = %d, want %d\nstdout: %s\nstderr: %s", tc.symbol, got.code, tc.code, got.stdout, got.stderr)
			}
			for _, line := range tc.want {
				if !strings.Contains(got.stdout, line+"\n") {
					t.Errorf("explain %s printed\n%s\nwant the line %q", tc.symbol, got.stdout, line)
				}
			}
			if n := strings.Count(got.stdout, "dormant: "); tc.code == vocab.ExitClean && n != len(tc.want)-strings.Count(strings.Join(tc.want, "\n"), "declaration: ") {
				t.Errorf("explain %s printed %d dormant lines, want one per record\n%s", tc.symbol, n, got.stdout)
			}
		})
	}
}

// A dormant row bound to no declaration because its declaration moved to another
// file still names the declaration's reference, so explain lists it beside the
// declaration, one line per record.
func TestExplainNamesADormantRowWhoseDeclarationMoved(t *testing.T) {
	t.Parallel()
	dir := writeModule(t, map[string]string{
		"go.mod":  "module example.com/app\n\ngo 1.27.1\n",
		"main.go": "package main\n\nfunc main() { println(Wide()) }\n",
		"new.go":  "package main\n\n// Wide moved here from old.go.\nfunc Wide() int { return 1 }\n",
		core.BaselineFileName: `{"baseline": [
  {"code": "DS1501", "symbol": "go://example.com/app#Wide", "path": "old.go", "reason": "recorded by deadset-go 1.15.0"}
]}`,
		repositoryDocument: `{"target": {"kind": "application"}, "roots": {"patterns": ["go://example.com/app#main"]}}`,
	})
	got := runExplain(t, dir, "go://example.com/app#Wide")
	if got.code != vocab.ExitClean {
		t.Fatalf("explain Wide = %d, want %d\nstdout: %s\nstderr: %s", got.code, vocab.ExitClean, got.stdout, got.stderr)
	}
	const want = "dormant: baseline row DS1501 at " + core.BaselineFileName + ":2 for go://example.com/app#Wide, held by a configured root\n"
	if !strings.Contains(got.stdout, want) || strings.Count(got.stdout, "dormant: ") != 1 {
		t.Errorf("explain Wide printed\n%s\nwant the one line %q", got.stdout, want)
	}
}
