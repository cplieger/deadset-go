//go:build unix

package main

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-go/v2/internal/testsupport/sandbox"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// unreportableModule is the module every row of the unreportable-path table adds
// its entry to: a program calling the one export of package p.
var unreportableModule = map[string]string{
	"go.mod":           "module example.com/app\n\ngo 1.27.1\n",
	"main.go":          "package main\n\nimport \"example.com/app/p\"\n\nfunc main() { p.Used() }\n",
	"p/p.go":           "package p\n\nfunc Used() {}\n",
	repositoryDocument: `{"target": {"kind": "application"}}`,
}

// completeHostMatrix is the configuration that lists the host's configuration
// alone and declares the matrix complete, under which a file no configuration
// builds is a file-never-built finding.
func completeHostMatrix() string {
	host := load.HostConfiguration()
	return `{"target": {"kind": "application"}, "analysis": {"configurations": [` +
		`{"id": "` + host.ID + `", "os": "` + hostOS + `", "arch": "` + hostArch + `"}], "matrix": {"complete": true}}}`
}

// listedHostMatrix is the configuration that lists the host's configuration alone
// and does not declare the matrix complete, under which no file is reported as
// never built.
func listedHostMatrix() string {
	host := load.HostConfiguration()
	return `{"target": {"kind": "application"}, "analysis": {"configurations": [` +
		`{"id": "` + host.ID + `", "os": "` + hostOS + `", "arch": "` + hostArch + `"}]}}`
}

// wantUnreportable fails the test unless the run ended with exit 3, one class line
// of the run failure unreportable-path naming each of names, no raw character in
// U+0000 to U+001F or U+007F beside the line breaks, and nothing on stdout.
func wantUnreportable(t *testing.T, what string, got invoked, names ...string) {
	t.Helper()
	if got.code != vocab.ExitFailure {
		t.Fatalf("%s = %d, want %d (unreportable-path)\nstderr:\n%s", what, got.code, vocab.ExitFailure, got.stderr)
	}
	wantOneClassLine(t, what, got.stderr, vocab.RunFailurePrefix+vocab.RunUnreportablePath+": ")
	for _, name := range names {
		if !strings.Contains(got.stderr, name) {
			t.Errorf("%s printed %q, want it to name %q", what, got.stderr, name)
		}
	}
	if strings.ContainsFunc(got.stderr, func(c rune) bool { return c != '\n' && (c <= 0x1f || c == 0x7f) }) {
		t.Errorf("%s printed %q, want every character in U+0000 to U+001F or U+007F written as \\u{H}", what, got.stderr)
	}
	if got.stdout != "" {
		t.Errorf("%s wrote %q to stdout, want nothing", what, got.stdout)
	}
}

// A path the report or the facts document would name that holds a character in
// U+0000 to U+001F or U+007F ends the run with unreportable-path, naming the path
// with each such character written as \u{H}: a source file, whether or not it
// holds a finding, a test file, a file only a complete matrix reports as never
// built, a note's path, and a package directory, which the toolchain refuses as a
// malformed import path and the run names in place of its files. A file the report cannot name ends the run before any
// report or facts document is written, so pre-existing bytes at both paths
// survive.
func TestAnalyzeEndsAPathTheReportCannotNameAsUnreportablePath(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		files  map[string]string
		fifo   string
		config string
		names  []string
	}{
		{
			name:  "a_source_file_holding_U+0001",
			files: map[string]string{"p/a\x01.go": "package p\n\nfunc helper() {}\n"},
			names: []string{`p/a\u{1}.go`},
		},
		{
			name:  "a_source_file_holding_DEL_and_no_finding",
			files: map[string]string{"p/b\x7f.go": "package p\n"},
			names: []string{`p/b\u{7F}.go`},
		},
		{
			name:  "a_test_file_holding_U+001F",
			files: map[string]string{"p/p\x1f_test.go": "package p\n\nimport \"testing\"\n\nfunc TestUsed(t *testing.T) { Used() }\n"},
			names: []string{`p/p\u{1F}_test.go`},
		},
		{
			name:  "a_parent_directory_holding_U+0004",
			files: map[string]string{"p/d\x04/q.go": "package q\n\nfunc Q() {}\n"},
			// The toolchain refuses the directory's import path before it lists
			// a file there, so the run names the directory.
			names: []string{`p/d\u{4},`},
		},
		{
			name: "two_files_named_in_one_failure",
			files: map[string]string{
				"p/a\x01.go": "package p\n",
				"p/c\x1b.go": "package p\n",
			},
			names: []string{`p/a\u{1}.go, p/c\u{1B}.go`},
		},
		{
			name:   "an_ignored_file_a_complete_matrix_reports_as_never_built",
			files:  map[string]string{"p/other\x02.go": "//go:build plan9 && !" + hostOS + "\n\npackage p\n\nfunc Other() {}\n"},
			config: completeHostMatrix(),
			names:  []string{`p/other\u{2}.go`},
		},
		{
			name:  "a_note_path_holding_U+0003",
			fifo:  "p/x\x03.go",
			names: []string{`p/x\u{3}.go`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree := maps.Clone(unreportableModule)
			maps.Copy(tree, tc.files)
			if tc.config != "" {
				tree[repositoryDocument] = tc.config
			}
			dir := writeModule(t, tree)
			if tc.fifo != "" {
				sandbox.Fifo(t, filepath.Join(dir, filepath.FromSlash(tc.fifo)))
			}
			out := sandbox.Dir(t)
			reportPath, factsPath := filepath.Join(out, "report.json"), filepath.Join(out, "facts.json")
			for _, path := range []string{reportPath, factsPath} {
				if err := sandbox.WriteFile(path, []byte("held bytes\n"), 0o600); err != nil {
					t.Fatalf("Setup: %v", err)
				}
			}
			got := invokedIn(t, dir, "analyze", "--target=.", "--report="+reportPath, "--facts="+factsPath, "--min-confidence=possible")
			wantUnreportable(t, "analyze over a tree holding "+tc.name, got, tc.names...)
			for _, path := range []string{reportPath, factsPath} {
				if body, err := os.ReadFile(path); err != nil || string(body) != "held bytes\n" {
					t.Errorf("analyze over a tree holding %s left %s as %q (%v), want the bytes it held", tc.name, path, body, err)
				}
			}
		})
	}
}

// A configuration document the invocation names whose name holds a character in
// U+0000 to U+001F or U+007F ends the run with unreportable-path where a
// configuration finding would name it at its position, and runs where none does.
func TestAnalyzeEndsAConfigurationDocumentTheReportCannotNameAsUnreportablePath(t *testing.T) {
	t.Parallel()
	const document = "c\x01.json"
	tree := maps.Clone(unreportableModule)
	tree[document] = `{"target": {"kind": "application"}, "roots": {"patterns": ["go://example.com/app#nothing"]}}`
	tree["quiet\x01.json"] = `{"target": {"kind": "application"}}`
	dir := writeModule(t, tree)
	out := sandbox.Dir(t)
	got := invokedIn(t, dir, "analyze", "--target=.", "--config="+document, "--report="+filepath.Join(out, "report.json"))
	wantUnreportable(t, "analyze naming "+document, got, `c\u{1}.json`)
	if _, err := os.Stat(filepath.Join(out, "report.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("analyze naming %s left a report (%v), want none", document, err)
	}
	quiet := invokedIn(t, dir, "analyze", "--target=.", "--config=quiet\x01.json", "--report="+filepath.Join(out, "quiet.json"))
	if quiet.code == vocab.ExitFailure {
		t.Errorf("analyze naming a document no finding names = %d, want a report\nstderr:\n%s", quiet.code, quiet.stderr)
	}
}

// The print verbs read the program as analyze does, so a source whose path holds
// a character in U+0000 to U+001F or U+007F ends them with unreportable-path too,
// and neither writes a line naming it.
func TestPrintVerbsEndASourceTheReportCannotNameAsUnreportablePath(t *testing.T) {
	t.Parallel()
	tree := maps.Clone(unreportableModule)
	tree["p/a\x01.go"] = "package p\n\nimport \"reflect\"\n\ntype T struct{}\n\nfunc (T) Hidden() {}\n\nfunc E(name string) { reflect.ValueOf(T{}).MethodByName(name) }\n"
	dir := writeModule(t, tree)
	for _, verb := range []string{"print-roots", "print-retained"} {
		wantUnreportable(t, verb+" over a tree holding p/a\\x01.go", invokedIn(t, dir, verb, "--target=."), `p/a\u{1}.go`)
	}
}

// A target directory whose name holds a character in U+0000 to U+001F or U+007F
// has no spelling as the report's target root, so the run ends with
// unreportable-path naming it escaped, as the report would spell it.
func TestAnalyzeEndsATargetTheReportCannotNameAsUnreportablePath(t *testing.T) {
	t.Parallel()
	parent := sandbox.Dir(t)
	target := filepath.Join(parent, "t\x01")
	for name, body := range unreportableModule {
		path := filepath.Join(target, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatalf("Setup: %v", err)
		}
		if err := sandbox.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("Setup: %v", err)
		}
	}
	got := invokedIn(t, parent, "analyze", "--target=t\x01", "--report="+filepath.Join(parent, "report.json"))
	wantUnreportable(t, "analyze over the target t\\x01", got, `t\u{1}`)
}

// A path the report never names runs as before: a file only the ignore tag
// excludes, which no finding reports even under a complete matrix, an ignored file
// under a listed matrix not declared complete, which reports no never-built file,
// and an embedded
// asset. A C1 or bidirectional character is no character the path form refuses,
// so a source file holding one is reported by its name.
func TestAnalyzeRunsWhereNoPathItNamesHoldsAC0OrDELCharacter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		files  map[string]string
		config string
		want   int
	}{
		{
			name:   "a_file_only_the_ignore_tag_excludes",
			files:  map[string]string{"p/gen\x01.go": "//go:build ignore\n\npackage main\n\nfunc main() {}\n"},
			config: completeHostMatrix(),
			want:   vocab.ExitClean,
		},
		{
			name:   "an_ignored_file_under_a_matrix_not_declared_complete",
			files:  map[string]string{"p/other\x02.go": "//go:build plan9 && !" + hostOS + "\n\npackage p\n"},
			config: listedHostMatrix(),
			want:   vocab.ExitClean,
		},
		{
			name: "an_embedded_asset",
			files: map[string]string{
				"p/p.go":         "package p\n\nimport _ \"embed\"\n\n//go:embed data\x01.txt\nvar data string\n\nfunc Used() { _ = data }\n",
				"p/data\x01.txt": "data\n",
			},
			want: vocab.ExitClean,
		},
		{
			name:  "a_source_file_holding_a_C1_and_a_bidirectional_character",
			files: map[string]string{"p/c1\u0085bidi\u202e.go": "package p\n\nfunc helper() {}\n"},
			want:  vocab.ExitFindings,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tree := maps.Clone(unreportableModule)
			maps.Copy(tree, tc.files)
			if tc.config != "" {
				tree[repositoryDocument] = tc.config
			}
			got := runAnalyze(t, writeModule(t, tree), "--min-confidence=possible")
			if got.code != tc.want {
				t.Fatalf("analyze over a tree holding %s = %d, want %d\nstderr:\n%s", tc.name, got.code, tc.want, got.stderr)
			}
			if tc.want != vocab.ExitFindings {
				return
			}
			envelope := envelopeAt(t, got.reportPath)
			if len(envelope.Findings) != 1 || envelope.Findings[0].Position.Path != "p/c1\u0085bidi\u202e.go" {
				t.Errorf("analyze over a tree holding %s reported %+v, want helper at its file's own name", tc.name, envelope.Findings)
			}
		})
	}
}
