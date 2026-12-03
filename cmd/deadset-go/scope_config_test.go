package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/testsupport/sandbox"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// scopedTrees is a parent directory holding a scope document that names its child
// target as the target, with a repository configuration in each of the two: the
// child's in childConfig and the parent's in parentConfig. The child's internal
// package declares Local, named only in its own file.
func scopedTrees(t *testing.T, parentConfig, childConfig string) string {
	t.Helper()

	return writeModule(t, map[string]string{
		repositoryDocument:               parentConfig,
		"target/" + repositoryDocument:   childConfig,
		"target/go.mod":                  "module example.com/app\n\ngo 1.27.1\n",
		"target/internal/store/store.go": "package store\n\n// Local is named only in this file.\ntype Local struct{ N int }\n\n// Read reads the state.\nfunc Read() int { return Local{N: 1}.N }\n",
		"target/main.go":                 "package main\n\nimport \"example.com/app/internal/store\"\n\nfunc main() { println(store.Read()) }\n",
		"scope.json":                     `{"target": {"id": "example.com/app", "role": "target", "path": "target"}}`,
	})
}

// A named scope document names the directory analyzed, so the repository
// configuration is the one at its target, not the one where the invocation runs:
// a configured root at the target withholds the narrowing finding, and one in the
// parent alone does not.
func TestAnalyzeReadsTheRepositoryConfigurationOfTheScopedTarget(t *testing.T) {
	t.Parallel()
	const (
		rootless = `{"target": {"kind": "application"}}`
		rooted   = `{"target": {"kind": "application"}, "roots": {"patterns": ["go://example.com/app/internal/store#Read"]}}`
	)
	for _, tc := range []struct {
		name          string
		parent, child string
		wantNarrowing bool
	}{
		{name: "the_target_roots", parent: rootless, child: rooted},
		{name: "the_parent_roots", parent: rooted, child: rootless, wantNarrowing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := scopedTrees(t, tc.parent, tc.child)
			reportPath := filepath.Join(sandbox.Dir(t), "report.json")
			var stdout, stderr bytes.Buffer
			code := invoke(t.Context(), dir, []string{"analyze", "--scope=scope.json", "--report=" + reportPath}, &stdout, &stderr)
			if code != vocab.ExitClean && code != contractExitCodes(t)["findings"] {
				t.Fatalf("analyze --scope=scope.json = %d\nstderr: %s", code, stderr.String())
			}
			var codes []vocab.Code
			for _, f := range envelopeAt(t, reportPath).Findings {
				codes = append(codes, f.Code)
			}
			if got := slices.Contains(codes, vocab.UnnecessaryExport); got != tc.wantNarrowing {
				t.Errorf("analyze --scope=scope.json reported %v, want DS1501 reported = %v", codes, tc.wantNarrowing)
			}
		})
	}
}

// A target the invocation names that is not the scope document's target is a
// usage error: the two would name different repository configurations.
func TestAnalyzeRefusesATargetTheScopeDocumentContradicts(t *testing.T) {
	t.Parallel()
	dir := scopedTrees(t, `{"target": {"kind": "application"}}`, `{"target": {"kind": "application"}}`)
	var stdout, stderr bytes.Buffer
	code := invoke(t.Context(), dir, []string{"analyze", "--target=.", "--scope=scope.json", "--report=" + filepath.Join(sandbox.Dir(t), "r.json")}, &stdout, &stderr)
	if code != vocab.ExitUsage {
		t.Errorf("analyze --target=. --scope=scope.json = %d, want %d\nstderr: %s", code, vocab.ExitUsage, stderr.String())
	}
	if code := invoke(t.Context(), dir, []string{"analyze", "--target=target", "--scope=scope.json", "--report=" + filepath.Join(sandbox.Dir(t), "r.json")}, &stdout, &stderr); code == vocab.ExitUsage {
		t.Errorf("analyze --target=target --scope=scope.json = usage, want the run: the two name one directory\nstderr: %s", stderr.String())
	}
}

// A target the invocation names beside a scope document must be a directory that
// exists, as the scope document's own operands must: a missing target, a link to
// nothing and a regular file are each a usage error rather than a run over the
// scope document's target alone.
func TestAnalyzeRefusesAScopedTargetThatIsNoDirectory(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(t *testing.T, dir string) string
	}{
		{name: "a_missing_target", setup: func(*testing.T, string) string { return "missing" }},
		{name: "a_dangling_link", setup: func(t *testing.T, dir string) string {
			if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "dangling")); err != nil {
				t.Skipf("this platform makes no symbolic link: %v", err)
			}
			return "dangling"
		}},
		{name: "a_regular_file", setup: func(*testing.T, string) string { return "scope.json" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := scopedTrees(t, `{"target": {"kind": "application"}}`, `{"target": {"kind": "application"}}`)
			target := tc.setup(t, dir)
			var stdout, stderr bytes.Buffer
			code := invoke(t.Context(), dir, []string{"analyze", "--target=" + target, "--scope=scope.json", "--report=" + filepath.Join(sandbox.Dir(t), "r.json")}, &stdout, &stderr)
			if code != vocab.ExitUsage {
				t.Errorf("analyze --target=%s --scope=scope.json = %d, want %d\nstderr: %s", target, code, vocab.ExitUsage, stderr.String())
			}
		})
	}
}

// --target is read as it is spelled, every component intact: a `..` after a name
// that does not exist names no directory, so the run refuses it, and a `..` after
// a link is the parent of where the link leads, which is the scoped target here.
func TestAnalyzeReadsATargetBesideAScopeAsItIsSpelled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		target string
		usage  bool
	}{
		{name: "a_missing_name_before_dotdot", target: "missing/../target", usage: true},
		{name: "a_link_before_dotdot", target: "link/..", usage: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := scopedTrees(t, `{"target": {"kind": "application"}}`, `{"target": {"kind": "application"}}`)
			if err := os.Symlink(filepath.Join(dir, "target", "internal"), filepath.Join(dir, "link")); err != nil {
				t.Skipf("this platform makes no symbolic link: %v", err)
			}
			var stdout, stderr bytes.Buffer
			code := invoke(t.Context(), dir, []string{"analyze", "--target=" + tc.target, "--scope=scope.json", "--report=" + filepath.Join(sandbox.Dir(t), "r.json")}, &stdout, &stderr)
			if got := code == vocab.ExitUsage; got != tc.usage {
				t.Errorf("analyze --target=%s --scope=scope.json = %d, want usage %v\nstderr: %s", tc.target, code, tc.usage, stderr.String())
			}
		})
	}
}

// A scope document's target is read as it is written too: `link/..`, where link
// leads into another tree, is the parent of where the link leads, so naming the
// same spelling on the command line agrees with it, and naming the directory the
// lexical simplification gives is refused as another directory.
func TestAScopeDocumentsTargetIsReadAsItIsSpelled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		target string
		usage  bool
	}{
		{name: "the_same_spelling", target: "link/.."},
		{name: "the_lexical_directory", target: ".", usage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := scopedTrees(t, `{"target": {"kind": "application"}}`, `{"target": {"kind": "application"}}`)
			if err := os.Symlink(filepath.Join(dir, "target", "internal"), filepath.Join(dir, "link")); err != nil {
				t.Skipf("this platform makes no symbolic link: %v", err)
			}
			writeDocument(t, dir, "scope.json", `{"target": {"id": "example.com/app", "role": "target", "path": "link/.."}}`)
			var stdout, stderr bytes.Buffer
			code := invoke(t.Context(), dir, []string{"analyze", "--target=" + tc.target, "--scope=scope.json", "--report=" + filepath.Join(sandbox.Dir(t), "r.json")}, &stdout, &stderr)
			if got := code == vocab.ExitUsage; got != tc.usage {
				t.Errorf("analyze --target=%s beside a scope naming link/.. = %d, want usage %v\nstderr: %s", tc.target, code, tc.usage, stderr.String())
			}
		})
	}
}
