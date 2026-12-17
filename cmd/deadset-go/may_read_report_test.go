package main

import (
	"bytes"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/findings"
	"github.com/cplieger/deadset-go/v2/internal/roots"
	"github.com/cplieger/deadset-go/v2/internal/testsupport/sandbox"
	"github.com/cplieger/deadset-spec/v8/report"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// mayReadArchive is the access report's two shapes: a struct handed to
// reflect.DeepEqual, and a struct a handler literal returns as any and the program
// encodes.
func mayReadArchive() map[string]string {
	return map[string]string{
		"go.mod":       "module example.com/mayread\n\ngo 1.27.0\n",
		"deadset.json": `{"target": {"kind": "application"}}`,
		"main.go": `package main

import (
	"encoding/json"
	"os"
	"reflect"
)

type pair struct {
	a []int
	b []string
}

type answer struct {
	ID string ` + "`json:\"id\"`" + `
}

type spare struct {
	unread int
}

func load(n int) pair { return pair{a: []int{n}, b: []string{"x"}} }

func reply(id string) (answer, error) { return answer{ID: id}, nil }

var routes = map[string]func(string) (any, error){
	"get": func(id string) (any, error) { return reply(id) },
}

func main() {
	before, now := load(1), load(len(os.Args))
	_ = json.NewEncoder(os.Stdout).Encode(reflect.DeepEqual(before, now))
	out, _ := routes["get"](os.Args[0])
	_ = json.NewEncoder(os.Stdout).Encode(out)
	s := spare{unread: len(os.Args)}
	_ = &s
}
`,
	}
}

// mayReadLibrary is the may-read archive as a library whose published functions
// nothing calls, so the minimum confidence withholds the findings about them.
func mayReadLibrary() map[string]string {
	files := mayReadArchive()
	files["deadset.json"] = `{"target": {"kind": "library"}}`
	files["main.go"] = strings.NewReplacer("package main", "package mayread", "func main() {", "// Run runs.\nfunc Run() {").Replace(files["main.go"]) +
		"\n// Unused is published and nothing calls it.\nfunc Unused() int { return 1 }\n"
	return files
}

// A field reflect.DeepEqual compares, or that an encoder reads through a handler
// literal's any result, is no write-only finding: the finding is withheld at the
// class possible and counted. A field nothing may read stays reported.
func TestReportOfWithholdsAWriteOnlyFieldAReaderTheGraphCannotSeeMayRead(t *testing.T) {
	t.Parallel()
	envelope := reportOfArchive(t, mayReadArchive())

	reported := make(map[string]bool)
	for i := range envelope.Findings {
		if envelope.Findings[i].Code == vocab.WriteOnlySymbol {
			reported[envelope.Findings[i].Symbol.Ref] = true
		}
	}
	for _, ref := range []string{"go://example.com/mayread#pair.a", "go://example.com/mayread#pair.b", "go://example.com/mayread#answer.ID"} {
		if reported[ref] {
			t.Errorf("reportOf(may-read archive) reports %s %s, want it withheld", vocab.WriteOnlySymbol, ref)
		}
	}
	if spare := "go://example.com/mayread#spare.unread"; !reported[spare] {
		t.Errorf("reportOf(may-read archive) reports no %s %s, want it reported: nothing may read it", vocab.WriteOnlySymbol, spare)
	}
	if got := envelope.Totals.Withheld.Possible; got != 3 {
		t.Errorf("reportOf(may-read archive) withholds %d findings at possible, want the 3 a reader may read", got)
	}
}

// Each finding the may-read projection withholds is named on stderr with its
// position and its reason, and a finding the minimum confidence withholds is not.
func TestAnalyzeNamesEachFindingTheMayReadProjectionWithholds(t *testing.T) {
	t.Parallel()
	files := mayReadLibrary()
	got := runAnalyze(t, writeModule(t, files))

	var named []string
	for line := range strings.Lines(got.stderr) {
		if strings.Contains(line, "(may-read)") {
			named = append(named, line)
		}
	}
	var want []string
	for _, field := range []struct{ name, declared string }{{"pair.a", "\ta []int\n"}, {"pair.b", "\tb []string\n"}, {"answer.ID", "\tID string"}} {
		at := strings.Index(files["main.go"], field.declared)
		if at < 0 {
			t.Fatalf("Setup: main.go declares no %s", field.name)
		}
		want = append(want, fmt.Sprintf("deadset-go: main.go:%d:2: field %s: %s withheld at possible (may-read): a reader the analysis cannot see may read the field it rests on\n",
			strings.Count(files["main.go"][:at], "\n")+1, field.name, vocab.WriteOnlySymbol))
	}
	if !slices.Equal(named, want) {
		t.Errorf("analyze stderr names the may-read findings as\n%q\nwant\n%q", named, want)
	}
	if strings.Contains(got.stderr, "Unused") || strings.Contains(got.stderr, "function Run") {
		t.Errorf("analyze stderr = %q, want no line about Unused or Run: the minimum confidence withholds them", got.stderr)
	}
	if withheld := envelopeAt(t, got.reportPath).Totals.Withheld.Possible; withheld != 5 {
		t.Errorf("analyze withholds %d findings at possible, want 5: the 3 a reader may read and the 2 published functions", withheld)
	}
}

// consumerComparedModule is a target whose one comparison of a struct sits in a
// test-support package, one that imports testing, only a declared consumer's test
// calls, under the target document's analysis members.
func consumerComparedModule(t *testing.T, analysis string) string {
	t.Helper()
	return writeModule(t, map[string]string{
		"target/go.mod":  "module example.com/app\n\ngo 1.27.1\n",
		"target/main.go": "package main\n\nimport \"example.com/app/lib\"\n\nfunc main() { _ = lib.New() }\n",
		"target/lib/lib.go": "// Package lib makes marks.\npackage lib\n\n" +
			"// Mark is what the consumer's test compares.\ntype Mark struct{ n int }\n\n" +
			"// New makes a mark.\nfunc New() Mark { return Mark{n: 1} }\n",
		"target/check/check.go": "// Package check compares marks for tests.\npackage check\n\n" +
			"import (\n\t\"reflect\"\n\t\"testing\"\n\n\t\"example.com/app/lib\"\n)\n\n" +
			"// Same fails t unless a and b are equal.\nfunc Same(t *testing.T, a, b lib.Mark) {\n\tif !reflect.DeepEqual(a, b) {\n\t\tt.Fatal(\"unequal\")\n\t}\n}\n",
		"target/" + repositoryDocument: `{"target": {"kind": "application"}` + analysis + `}`,
		"consumer/go.mod": "module example.com/consumer\n\ngo 1.27.1\n\n" +
			"require example.com/app v0.0.0\n\nreplace example.com/app => ../target\n",
		"consumer/consumer.go": "// Package consumer compares marks from its test.\npackage consumer\n",
		"consumer/consumer_test.go": "package consumer\n\nimport (\n\t\"testing\"\n\n\t\"example.com/app/check\"\n\t\"example.com/app/lib\"\n)\n\n" +
			"func TestSame(t *testing.T) { check.Same(t, lib.New(), lib.New()) }\n",
		"scope.json": `{"target": {"id": "example.com/app", "role": "target", "path": "target"},` +
			` "consumers": [{"id": "example.com/consumer", "role": "consumer", "path": "consumer"}]}`,
	})
}

// A comparison in support code that only a loaded consumer's test calls withholds
// the write-only finding about the field it compares where the configuration counts
// that test as production, and is test code, which reads nothing, where it does not.
func TestAnalyzeCountsTheSupportCodeAConsumerTestCallsOnlyWhereThatTestIsProduction(t *testing.T) {
	t.Parallel()
	const field = "go://example.com/app/lib#Mark.n"
	for _, test := range []struct {
		analysis string
		withheld bool
	}{
		{analysis: ""},
		{analysis: `, "analysis": {"consumer_tests": "production"}`, withheld: true},
	} {
		dir := consumerComparedModule(t, test.analysis)
		reportPath := filepath.Join(sandbox.Dir(t), "report.json")
		ran := invokedIn(t, dir, "analyze", "--report="+reportPath, "--scope=scope.json", "--config=target/"+repositoryDocument)
		if ran.code != vocab.ExitClean && ran.code != vocab.ExitFindings {
			t.Fatalf("analyze with the analysis members %q = %d, want a verdict\nstderr:\n%s", test.analysis, ran.code, ran.stderr)
		}
		reported := false
		for _, one := range envelopeAt(t, reportPath).Findings {
			reported = reported || (one.Code == vocab.WriteOnlySymbol && one.Symbol.Ref == field)
		}
		named := strings.Contains(ran.stderr, fmt.Sprintf("field Mark.n: %s withheld at %s (may-read)", vocab.WriteOnlySymbol, vocab.Possible))
		if reported == test.withheld || named != test.withheld {
			t.Errorf("analyze with the analysis members %q reports %s %s: %t, names it withheld on stderr: %t; want %t and %t\nstderr:\n%s",
				test.analysis, vocab.WriteOnlySymbol, field, reported, named, !test.withheld, test.withheld, ran.stderr)
		}
	}
}

// A path or a name the target tree chose reaches stderr with every byte that would
// act on the terminal, and every backslash, as its Go escape.
func TestTerminalSafeEscapesWhatWouldActOnTheTerminal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ in, want string }{
		{"dir/w x%#.go", "dir/w x%#.go"},
		{"w\x1bx.go", `w\x1bx.go`},
		{"w\u009bx.go", `w\u009bx.go`},
		{"w\u202ex.go", `w\u202ex.go`},
		{"w\u2028x.go", `w\u2028x.go`},
		{"w\x7fx.go", `w\x7fx.go`},
		{"w\xffx.go", `w\xffx.go`},
		{`w\x1bx.go`, `w\\x1bx.go`},
		{"w\u00e9.go", "w\u00e9.go"},
	} {
		if got := terminalSafe(tc.in); got != tc.want {
			t.Errorf("terminalSafe(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// Each stderr line that writes a path, a name, a message or a pattern the target
// tree or its configuration chose writes it terminal-safe.
func TestStderrLinesWriteWhatTheTreeChoseTerminalSafe(t *testing.T) {
	t.Parallel()
	var mayRead, skips, unmatched, stdout bytes.Buffer
	namedMayRead(&mayRead, []findings.Finding{{
		Code:       vocab.WriteOnlySymbol,
		Position:   findings.Position{Path: "w\x1b[2Jx.go", Line: 3, Column: 2},
		Symbol:     findings.Subject{Kind: "field", Name: "pair.\u202ea"},
		Confidence: vocab.Possible,
	}})
	namedTypeErrorSkips(&skips, []report.TypeErrorSkip{{Path: "w\rx.go", Line: 4, Message: "undefined: x\x1b]0;t\a"}})
	printLines(&stdout, &unmatched, "roots", nil, []roots.Unmatched{{Source: "Run\nforged line"}})
	for _, test := range []struct {
		site, got, want string
	}{
		{"the may-read line", mayRead.String(), fmt.Sprintf(`deadset-go: w\x1b[2Jx.go:3:2: field pair.\u202ea: %s withheld at %s (may-read): `+
			"a reader the analysis cannot see may read the field it rests on\n", vocab.WriteOnlySymbol, vocab.Possible)},
		{"the type-error line", skips.String(), `deadset-go: w\rx.go:4: undefined: x\x1b]0;t\a: ` +
			"the function or statement holding this type error is not evaluated\n"},
		{"the unmatched-root line", unmatched.String(), fmt.Sprintf(`%s: roots.patterns names nothing: Run\nforged line`+"\n", vocab.UnmatchedRoot)},
	} {
		if test.got != test.want {
			t.Errorf("%s = %q, want %q", test.site, test.got, test.want)
		}
	}
}
