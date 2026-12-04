package failure

import (
	"strings"
	"testing"

	"github.com/cplieger/deadset-spec/v8/vocab"
)

// EscapePath writes each character in U+0000 to U+001F and U+007F as \u{H}, with
// uppercase digits and no leading zero, in every component, NUL included, and
// leaves a C1, a bidirectional or any other character as it is.
func TestEscapePathSpellsEachC0AndDELCharacter(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"a\x00b.go":          `a\u{0}b.go`,
		"d\x1f/e\x7f.go":     `d\u{1F}/e\u{7F}.go`,
		"\x0a/\x1b/f.go":     `\u{A}/\u{1B}/f.go`,
		"c1\u0085\u202e.go":  "c1\u0085\u202e.go",
		"plain/name with.go": "plain/name with.go",
	} {
		if got := EscapePath(name); got != want {
			t.Errorf("EscapePath(%q) = %q, want %q", name, got, want)
		}
	}
}

// UnreportablePaths names only the paths holding a refused character, escaped,
// sorted and once each, and is nil where none holds one.
func TestUnreportablePathsNamesEachRefusedPathOnce(t *testing.T) {
	t.Parallel()
	if got := UnreportablePaths([]string{"a.go", "c1\u0085.go"}); got != nil {
		t.Fatalf("UnreportablePaths(no refused path) = %v, want nil", got)
	}
	got := UnreportablePaths([]string{"z\x01.go", "a.go", "b\x7f.go", "z\x01.go"})
	if got == nil || got.Failures[0].Class != vocab.RunUnreportablePath {
		t.Fatalf("UnreportablePaths() = %v, want the run failure %s", got, vocab.RunUnreportablePath)
	}
	if detail := got.Failures[0].Detail; !strings.Contains(detail, `cannot name b\u{7F}.go, z\u{1}.go, since`) {
		t.Errorf("UnreportablePaths() detail = %q, want b\\u{7F}.go and z\\u{1}.go named once each, in order", detail)
	}
}
