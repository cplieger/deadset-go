package failure

import (
	"fmt"
	"slices"
	"strings"

	"github.com/cplieger/deadset-spec/v8/vocab"
)

// Unreportable reports whether the report's path form refuses the character:
// U+0000 to U+001F and U+007F, the set contract/finding.schema.json's
// relative_path refuses.
func Unreportable(c rune) bool { return c <= 0x1f || c == 0x7f }

// EscapePath spells each character the report's path form refuses as \u{H}, with
// uppercase hexadecimal digits and no leading zero, and leaves every other
// character as it is.
func EscapePath(name string) string {
	var b strings.Builder
	for _, c := range name {
		if Unreportable(c) {
			fmt.Fprintf(&b, `\u{%X}`, c)
			continue
		}
		b.WriteRune(c)
	}
	return b.String()
}

// UnreportablePaths is the run failure unreportable-path naming every path of
// paths that holds a character the path form refuses, each escaped
// ([EscapePath]), sorted and named once, or nil where none holds one.
func UnreportablePaths(paths []string) *Error {
	var named []string
	for _, path := range paths {
		if strings.ContainsFunc(path, Unreportable) {
			named = append(named, EscapePath(path))
		}
	}
	if len(named) == 0 {
		return nil
	}
	slices.Sort(named)
	return New(vocab.RunUnreportablePath, fmt.Sprintf(
		"a report of the target cannot name %s, since each holds a character in U+0000 to U+001F or U+007F, written here as \\u{H}; rename each such file or directory",
		strings.Join(slices.Compact(named), ", "),
	))
}
