package main

import (
	"testing"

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
	if got := envelope.Totals.Withheld.Possible; got < 3 {
		t.Errorf("reportOf(may-read archive) withholds %d findings at possible, want at least the 3 a reader may read", got)
	}
}
