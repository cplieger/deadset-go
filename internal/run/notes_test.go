package run

import (
	"testing"

	"github.com/cplieger/deadset-go/v2/internal/findings"
	"github.com/cplieger/deadset-go/v2/internal/load"
	"github.com/cplieger/deadset-spec/v8/report"
)

// A configuration whose walk from the configured roots stopped on its budget gets
// one narrowing-incomplete note at the target root, naming the configuration and
// carrying no key; a configuration whose walk ended gets none.
func TestUnfinishedNotesNameEachConfigurationWhoseRootWalkStopped(t *testing.T) {
	t.Parallel()
	f := &Findings{
		Swept: &Swept{Prepared: &Prepared{Loaded: &Loaded{Configurations: []load.Configuration{
			{ID: "linux-amd64", OS: "linux", Arch: "amd64"},
			{ID: "windows-amd64", OS: "windows", Arch: "amd64"},
		}}}},
		Result: findings.Result{Unfinished: []int{1}},
	}
	notes := f.unfinishedNotes()
	if len(notes) != 1 {
		t.Fatalf("unfinishedNotes() = %d notes, want 1: %+v", len(notes), notes)
	}
	note := notes[0]
	want := "configuration windows-amd64 stopped its walk from the configured roots at its bound, " +
		"so no DS1501 or DS1502 finding about a declaration it declares is reported, and a record naming one is dormant"
	if note.Kind != report.NoteKindNarrowingIncomplete || note.Path != "." || note.Key != "" || note.Message != want {
		t.Errorf("unfinishedNotes() = %+v, want a narrowing-incomplete note at . with no key and the message %q", note, want)
	}
}
