package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/cplieger/deadset-go/v2/internal/config"
	"github.com/cplieger/deadset-go/v2/internal/failure"
	"github.com/cplieger/deadset-go/v2/internal/findings"
	"github.com/cplieger/deadset-go/v2/internal/jsondoc"
	"github.com/cplieger/deadset-go/v2/internal/run"
	"github.com/cplieger/deadset-go/v2/internal/scope"
	"github.com/cplieger/deadset-go/v2/internal/suppress"
	specfacts "github.com/cplieger/deadset-spec/v8/facts"
	"github.com/cplieger/deadset-spec/v8/render"
	"github.com/cplieger/deadset-spec/v8/report"
	core "github.com/cplieger/deadset-spec/v8/suppress"
	"github.com/cplieger/deadset-spec/v8/vocab"
	"github.com/cplieger/go/filesafe"
)

// analyzeUsage names every flag the verb takes: the invocation's own, which name
// where documents are written, what is rendered beside them and whether the exit
// code carries the verdict, then the flags that supply a setting and outrank both
// configuration sources for it.
const analyzeUsage = "usage: deadset-go analyze [--target=DIR] [--scope=FILE] [--config=FILE] [--central=FILE] " +
	"--report=FILE [--format=FORMAT ...] [--template=FILE] [--baseline-write=FILE] [--exit-code=on|off] " +
	"[--min-confidence=CLASS] [--sort=ORDER] [--cascade=DEPTH] [--max-findings=N] [--fail-on=SEVERITY]"

// The two values --exit-code takes: on, which is the default and puts the verdict of
// the run in the exit code, and off, which writes every document and exits clean.
const (
	exitCodeOn  = "on"
	exitCodeOff = "off"
)

// renderings is the suffix each format's file takes, and a format absent from it is
// refused. The suffix is appended to the report path rather than replacing its
// extension: the path may carry any extension or none, and appending is the one rule
// under which no rendering lands on the report or on another rendering.
var renderings = map[vocab.Format]string{
	vocab.FormatText:     ".txt",
	vocab.FormatJSON:     ".json",
	vocab.FormatGitHub:   ".annotations",
	vocab.FormatSARIF:    ".sarif",
	vocab.FormatTemplate: ".tmpl",
}

// formatNames lists the formats this analyzer renders, for a message that has to
// say which they are.
func formatNames() string {
	named := make([]string, 0, len(renderings))
	for _, format := range slices.Sorted(maps.Keys(renderings)) {
		named = append(named, string(format))
	}
	return strings.Join(named, ", ")
}

// formatList is the value of the repeatable --format flag: one format per
// occurrence, in the order the command line named them.
type formatList []vocab.Format

// String renders the formats named so far, which is what the flag package prints as
// the value of the flag.
func (l *formatList) String() string {
	named := make([]string, len(*l))
	for i, format := range *l {
		named[i] = string(format)
	}
	return strings.Join(named, ",")
}

// Set records one format, refusing a name this analyzer renders nothing for and a
// repetition: a misspelling would otherwise be a rendering nobody notices is
// missing, and a repetition would write one file twice.
func (l *formatList) Set(value string) error {
	format := vocab.Format(value)
	if _, held := renderings[format]; !held {
		return fmt.Errorf("%q is not a format: the formats are %s", value, formatNames())
	}
	if slices.Contains(*l, format) {
		return fmt.Errorf("%q is named twice", value)
	}
	*l = append(*l, format)
	return nil
}

// invocation is what one analyze invocation asked for beyond the configuration: the
// path the report is written to, the renderings written beside it, the template one
// of those renderings reads, the path a baseline of the run is written to, and
// whether the exit code carries the verdict. dir is the directory it runs from
// ([invoke]).
type invocation struct {
	template      *render.Template
	dir           string
	report        string
	facts         string
	baselineWrite string
	formats       formatList
	exitCodeOff   bool

	// rooted marks a run whose configuration names a configured root the Go analysis
	// reads ([findings.ConfiguresRoots]): its baseline write keeps the narrowing rows
	// the document holds ([keptRows]).
	rooted bool
}

// analyze writes the report of one run and returns the verdict the Contract's
// exit-code table gives it.
//
// Nothing is written to stdout. A report is potentially megabytes and a document a
// crash truncated is indistinguishable from a short one on a stream, so the report
// is a file, its write is atomic, every rendering is a file beside it, every
// diagnostic goes to stderr and the verdict is the exit code.
func analyze(ctx context.Context, dir string, args []string, stderr io.Writer) int {
	asked, req, code := analyzeFlags(ctx, dir, args, stderr)
	if code != vocab.ExitClean {
		return code
	}
	self, err := selfOf()
	if err != nil {
		return fail(stderr, err)
	}
	found, err := findingsOf(ctx, req)
	if err != nil {
		return failed(ctx, stderr, err)
	}
	built, err := found.Report(self)
	if err != nil {
		return failed(ctx, stderr, err)
	}
	namedUnbuilt(stderr, found.Unbuilt)
	for _, skip := range built.TypeErrorSkips {
		fmt.Fprintf(stderr, "deadset-go: %s:%d: %s: the function or statement holding this type error is not evaluated\n",
			skip.Path, skip.Line, skip.Message)
	}

	reporters := &req.Config.Reporters
	report.Cap(built, reporters.MaxFindings, reporters.BySize)

	recorded, kept, err := asked.baselineRows(ctx, found, self)
	if errors.Is(err, errRootedImplementerWrite) {
		fmt.Fprintf(stderr, "deadset-go: %v\n", err)
		return vocab.ExitUsage
	}
	if err != nil {
		return failed(ctx, stderr, err)
	}

	var facts *specfacts.Document
	if asked.facts != "" {
		if facts, err = found.Facts(ctx, self.Analyzer.Name, self.Analyzer.Version); err != nil {
			return failed(ctx, stderr, fmt.Errorf("write the facts document: %w", err))
		}
	}
	writing, err := committed(ctx)
	if err != nil {
		return failed(ctx, stderr, err)
	}
	if err := asked.writeAll(writing, built, facts, recorded, &kept, run.Provenance(self), reporters); err != nil {
		return failed(writing, stderr, err)
	}
	return asked.verdict(built, reporters.FailOn, stderr)
}

// baselineRows is what a baseline write the invocation asked for records, and what
// it keeps of the document it replaces ([heldRows]); nothing where it asked for
// none. A rooted write beside a generated RPC implementer is refused
// ([errRootedImplementerWrite]).
func (a *invocation) baselineRows(ctx context.Context, found *run.Findings, self *run.Self) ([]core.Recorded, keptRows, error) {
	if a.baselineWrite == "" {
		return nil, keptRows{}, nil
	}
	if a.rooted {
		answers, err := found.AnswersAGeneratedRPC()
		if err != nil {
			return nil, keptRows{}, err
		}
		if answers {
			return nil, keptRows{}, errRootedImplementerWrite
		}
	}
	kept, err := heldRows(a.baselineWrite, a.rooted)
	if err != nil {
		return nil, keptRows{}, err
	}
	recorded, err := run.BaselineRows(ctx, found.Prepared, self, kept.rooted)
	if err != nil {
		return nil, keptRows{}, fmt.Errorf("write the baseline: %w", err)
	}
	return recorded, kept, nil
}

// writeAll writes the report, its renderings and baseline ([invocation.write]), then
// the facts document where the invocation asked for one.
func (a *invocation) writeAll(ctx context.Context, r *report.Report, facts *specfacts.Document, recorded []core.Recorded, kept *keptRows, p core.Provenance, reporters *config.Reporters) error {
	if err := a.write(ctx, r, reporters, recorded, kept, p); err != nil {
		return err
	}
	if facts == nil {
		return nil
	}
	if err := publish(ctx, a.facts, func(w io.Writer) error { return specfacts.Encode(w, facts) }); err != nil {
		return fmt.Errorf("write the facts document: %w", err)
	}
	return nil
}

// committed is the context a run writes its documents under: an error where the
// run is cancelled before it starts writing, so it writes nothing, and otherwise
// ctx with its cancellation dropped, so once it starts writing it writes every
// document whatever the memory governor or a signal does, and keeps its verdict
// rather than exiting 3 beside a report of its own.
func committed(ctx context.Context) (context.Context, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return context.WithoutCancel(ctx), nil
}

// analyzeFlags parses the invocation and resolves the configuration documents it
// names.
func analyzeFlags(ctx context.Context, dir string, args []string, stderr io.Writer) (asked invocation, req *run.Request, code int) {
	flags := configuredFlagSet("analyze", analyzeUsage, dir, stderr)
	asked.dir = dir
	flags.set.StringVar(&asked.report, "report", "", "the path the JSON report is written to")
	factsOption, _ := vocab.OptionOf("facts")
	flags.set.StringVar(&asked.facts, "facts", "", factsOption.Summary)
	flags.set.Var(&asked.formats, "format", "one rendering written beside the report, repeatable, and one of "+formatNames())
	templatePath := flags.set.String("template", "", "the file holding the template the template rendering reads")
	flags.set.StringVar(&asked.baselineWrite, "baseline-write", "",
		"the path a baseline recording the findings of this target is written to")
	exitCode := flags.set.String("exit-code", exitCodeOn,
		"whether the exit code carries the verdict of the run: "+exitCodeOn+" or "+exitCodeOff)

	if err := flags.parse(args); err != nil {
		return invocation{}, nil, vocab.ExitUsage
	}
	if flags.set.NArg() != 0 {
		fmt.Fprintf(stderr, "deadset-go: analyze takes no argument, got %q\n", flags.set.Arg(0))
		flags.set.Usage()
		return invocation{}, nil, vocab.ExitUsage
	}
	if err := asked.request(*exitCode); err != nil {
		fmt.Fprintf(stderr, "deadset-go: %v\n", err)
		flags.set.Usage()
		return invocation{}, nil, vocab.ExitUsage
	}

	req, code = flags.request(ctx, stderr)
	if code != vocab.ExitClean {
		return invocation{}, nil, code
	}
	// The renderings are the invocation's where it named any and the resolved
	// configuration's otherwise, which is the flag outranking the source for the
	// one request whose value is a list: a repeated flag has no spelling inside a
	// document the resolution reads.
	if len(asked.formats) == 0 {
		asked.formats = slices.Clone(req.Config.Reporters.Formats)
	}
	asked.rooted = findings.ConfiguresRoots(&req.Config)
	if err := asked.distinct(); err != nil {
		fmt.Fprintf(stderr, "deadset-go: %v\n", err)
		return invocation{}, nil, vocab.ExitUsage
	}
	if err := asked.read(ctx, *templatePath); err != nil {
		return invocation{}, nil, flags.unread(ctx, stderr, err)
	}
	return asked, req, vocab.ExitClean
}

// request checks the half of the invocation no configuration source has a say in,
// which is what makes it answerable before any document is read: a malformed
// invocation costs no resolution and no load.
//
// A report path is required because the verb writes nothing to stdout.
func (a *invocation) request(exitCode string) error {
	if a.report == "" {
		return errors.New("analyze writes its report to the path --report names, and no path was named")
	}
	switch exitCode {
	case exitCodeOn:
		a.exitCodeOff = false
	case exitCodeOff:
		a.exitCodeOff = true
	default:
		return fmt.Errorf("--exit-code=%q: the values are %s and %s", exitCode, exitCodeOn, exitCodeOff)
	}
	return nil
}

// read completes the renderings the run writes and reads the template one of them
// needs. It runs after the resolution, because the renderings are the resolved
// configuration's where the invocation named none. A format this analyzer renders
// nothing for is refused wherever it came from, a template the invocation names is
// read and parsed whether or not a rendering reads it, and the template rendering
// without a template is refused, all before the analysis runs, so none costs a load.
func (a *invocation) read(ctx context.Context, templatePath string) error {
	for _, format := range a.formats {
		if _, held := renderings[format]; !held {
			return fmt.Errorf("reporters.formats names %q, which is not a format: the formats are %s",
				format, formatNames())
		}
	}
	if templatePath != "" {
		// A template is held to the bound of a configuration document.
		body, err := jsondoc.Read(ctx, templatePath, vocab.DocumentMaxBytes)
		if err != nil {
			return fmt.Errorf("read the template %s: %w", templatePath, err)
		}
		parsed, err := render.ParseTemplate(string(body))
		if err != nil {
			return fmt.Errorf("%s: %w", templatePath, err)
		}
		a.template = parsed
	}
	if slices.Contains(a.formats, vocab.FormatTemplate) && templatePath == "" {
		return errors.New("the template rendering reads the template --template names, and no path was named")
	}
	return nil
}

// distinct refuses an invocation naming one file for two of the documents it
// writes: the report, each rendering beside it, the baseline and the facts
// document, so no document is written over another.
func (a *invocation) distinct() error {
	type destination struct{ what, path string }
	written := []destination{{"--report", a.report}}
	for _, format := range a.formats {
		written = append(written, destination{"the " + string(format) + " rendering", a.report + renderings[format]})
	}
	if a.baselineWrite != "" {
		written = append(written, destination{"--baseline-write", a.baselineWrite})
	}
	if a.facts != "" {
		written = append(written, destination{"--facts", a.facts})
	}
	for i := range written {
		for j := i + 1; j < len(written); j++ {
			if sameFile(written[i].path, written[j].path) {
				return fmt.Errorf("%s and %s name one file, %s: name a file for each", written[i].what, written[j].what, written[j].path)
			}
		}
	}
	return nil
}

// sameFile reports whether a and b name one file, which need not exist yet: one
// entry of one directory where both resolve ([scope.SameEntry]).
func sameFile(a, b string) bool {
	return a != "" && b != "" && scope.SameEntry(a, b)
}

// write writes every document one invocation asked for: the report at the path it
// named, one rendering per format beside it, and the baseline where it named a path
// for one. The report is held to the report schema before anything is written.
func (a *invocation) write(ctx context.Context, r *report.Report, reporters *config.Reporters, recorded []core.Recorded, kept *keptRows, p core.Provenance) error {
	if err := publish(ctx, a.report, func(w io.Writer) error { return report.Encode(w, r) }); err != nil {
		return err
	}

	// A position of the report is target-relative, so the SARIF rendering's
	// reader resolves it against the root the report names, which is relative to
	// the invocation's directory.
	targetRoot := under(a.dir, filepath.FromSlash(r.Target.Root))
	opts := &render.Options{
		Read:     func(path string) ([]byte, error) { return os.ReadFile(filepath.Join(targetRoot, path)) },
		Template: a.template,
		BySize:   reporters.BySize,
	}
	for _, format := range a.formats {
		path := a.report + renderings[format]
		err := publish(ctx, path, func(w io.Writer) error {
			if err := render.Render(w, format, r, opts); err != nil || format != vocab.FormatText {
				if err != nil {
					return failure.Wrap(vocab.RunUnwrittenOutput, fmt.Errorf("render %s: %w", path, err))
				}
				return nil
			}
			return render.Summary(w, r)
		})
		if err != nil {
			return err
		}
	}

	if a.baselineWrite == "" {
		return nil
	}
	return writeBaseline(ctx, a.baselineWrite, recorded, p, kept)
}

// keptRows is what a baseline write reads of the document it replaces before the
// write's rounds ([heldRows]). The rows of another scheme are read again when the
// document is replaced ([writeBaseline]), so a row another analyzer adds while
// the rounds run is kept.
type keptRows struct {
	// rooted is, in a rooted target, every go:// row of a narrowing kind as the
	// document held it, which every round reads ([run.BaselineRows]), and nil
	// otherwise.
	rooted []core.Entry

	// isRooted marks a rooted target, whose write keeps those rows.
	isRooted bool
}

// heldRows reads the rows of the baseline at path a write keeps: every row of another
// scheme, and in a rooted target, one whose configuration names a configured root
// the Go analysis reads, every go:// row of a narrowing kind too. The root withholds
// every such finding, so no round records one, and keeping the row keeps its mark
// (suppression.md). A document it cannot read, a row of either scheme included, is
// refused before anything is written, so the document stays as it was: one past the
// Contract's bound with the usage code, as suppression.md's refusal table gives a
// baseline past it, and any other with the failure code.
func heldRows(path string, rooted bool) (keptRows, error) {
	held, err := readRows(path)
	if err != nil {
		return keptRows{}, err
	}
	kept := keptRows{isRooted: rooted}
	if rooted {
		kept.rooted = rootHeldRows(held)
	}
	return kept, nil
}

// readRows is every row of the baseline at path: one past the Contract's bound is
// refused with the usage code, as suppression.md's refusal table gives a baseline
// past it, and any other it cannot read with the failure code.
func readRows(path string) ([]core.Entry, error) {
	held, err := suppress.BaselineRows(path)
	switch {
	case errors.Is(err, filesafe.ErrFileTooLarge):
		return nil, fmt.Errorf("read back the rows %s holds: %w", path, err)
	case err != nil:
		return nil, failure.Wrap(vocab.RunUnwrittenOutput, fmt.Errorf("read back the rows %s holds: %w", path, err))
	}
	return held, nil
}

// errRootedImplementerWrite is a baseline write the run refuses: in a target whose
// configuration names a root the Go analysis reads, a write records no narrowing
// row, and where a hand-written method answers a generated RPC, the row a write
// with no root records can be what keeps that implementer's callees live.
var errRootedImplementerWrite = errors.New("--baseline-write is refused in a target whose configuration names a root the Go analysis reads " +
	"while a hand-written method answers a generated RPC: such a write records no unnecessary-export or unnecessary-exposure row, " +
	"and the row a write with no root records can be what keeps the implementer's callees live; write the baseline with no such root, " +
	"or keep the document as it is")

// errBaselineChanged is a baseline whose go:// narrowing rows changed while a
// rooted write's rounds read them.
var errBaselineChanged = errors.New("its go:// unnecessary-export and unnecessary-exposure rows changed while this write ran; run the write again")

// writeBaseline writes the baseline document at path: the rows this write
// recorded, the rows of another scheme the document holds as it is replaced, and
// in a rooted target the narrowing rows kept holds, which the document must still
// hold as its rounds read them. A document past the Contract's bound once written
// is refused, and the document stays as it was.
func writeBaseline(ctx context.Context, path string, recorded []core.Recorded, p core.Provenance, kept *keptRows) error {
	held, err := readRows(path)
	if err != nil {
		return err
	}
	if kept.isRooted && !sameRows(rootHeldRows(held), kept.rooted) {
		return failure.Wrap(vocab.RunUnwrittenOutput, fmt.Errorf("write the baseline %s: %w", path, errBaselineChanged))
	}
	rows := slices.Concat(core.OtherRows(held, suppress.OwnScheme), kept.rooted)
	var encoded bytes.Buffer
	if err := core.WriteBaseline(&encoded, recorded, p, rows); err != nil {
		return failure.Wrap(vocab.RunUnwrittenOutput, fmt.Errorf("render %s: %w", path, err))
	}
	if encoded.Len() > vocab.DocumentMaxBytes {
		return failure.Wrap(vocab.RunUnwrittenOutput, fmt.Errorf("write the baseline %s: it would hold %d bytes, past the %d bytes a baseline is read at", path, encoded.Len(), vocab.DocumentMaxBytes))
	}
	return publish(ctx, path, func(w io.Writer) error {
		_, err := w.Write(encoded.Bytes())
		return err
	})
}

// sameRows reports whether two row lists hold the same rows in the same order,
// each with the same members as it was written. Where a row is written in the
// document is no member of it, so a document another analyzer reformatted holds
// the same rows.
func sameRows(a, b []core.Entry) bool {
	same := func(x, y *string) bool { return x == nil && y == nil || x != nil && y != nil && *x == *y }
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := &a[i], &b[i]
		if x.Code != y.Code || x.Symbol != y.Symbol || !same(x.Path, y.Path) || !same(x.Reason, y.Reason) {
			return false
		}
	}
	return true
}

// rootHeldRows is every go:// row of held whose code is unnecessary-export or
// unnecessary-exposure, in document order.
func rootHeldRows(held []core.Entry) []core.Entry {
	var rows []core.Entry
	for i := range held {
		row := &held[i]
		if strings.HasPrefix(row.Symbol, suppress.OwnScheme) &&
			(row.Code == vocab.UnnecessaryExport || row.Code == vocab.UnnecessaryExposure) {
			rows = append(rows, *row)
		}
	}
	return rows
}

// verdict names on stderr what the report holds that a reader acts on, and returns
// the code the Contract's table gives the report.
//
// The two counts are named whether or not the exit code carries the verdict, because
// a run whose code is configured off is a run whose only account of those records is
// the message. The code the verdict would have been is named beside the clean code
// for the same reason.
func (a *invocation) verdict(r *report.Report, failOn vocab.Severity, stderr io.Writer) int {
	if r.Totals.Pending > 0 {
		fmt.Fprintf(stderr, "deadset-go: %s: the report names a declared cross-language edge, and no merge has resolved it\n",
			counted(r.Totals.Pending, "pending finding"))
	}
	if r.Totals.StaleSuppressions > 0 {
		fmt.Fprintf(stderr, "deadset-go: %s\n", counted(r.Totals.StaleSuppressions, "stale suppression"))
	}
	answer := render.Verdict(&r.Totals, failOn)
	if !a.exitCodeOff {
		return answer
	}
	if answer != vocab.ExitClean {
		fmt.Fprintf(stderr, "deadset-go: the exit code is configured off: the verdict of this run is %d\n", answer)
	}
	return vocab.ExitClean
}

// publish renders one document whole and publishes it at path atomically: a
// reader of the path sees the document of the previous run or this one, never a
// truncated one, which a consumer could not tell from a malformed document. The
// document takes the mode a new file takes in its directory: its readers need no
// restriction, and filesafe refuses any mode option on Windows.
func publish(ctx context.Context, path string, write func(w io.Writer) error) error {
	var rendered bytes.Buffer
	if err := write(&rendered); err != nil {
		return fmt.Errorf("render %s: %w", path, err)
	}
	absolute, err := filepath.Abs(path)
	if err == nil {
		_, err = filesafe.WriteFile(ctx, absolute, rendered.Bytes())
	}
	if err != nil {
		return failure.Wrap(vocab.RunUnwrittenOutput, fmt.Errorf("write %s: %w", path, err))
	}
	return nil
}

// counted renders a count with its noun, so a message reads for one record as well
// as for several. A noun ending in s takes es.
func counted(n int, noun string) string {
	switch {
	case n == 1:
		return strconv.Itoa(n) + " " + noun
	case strings.HasSuffix(noun, "s"):
		return strconv.Itoa(n) + " " + noun + "es"
	default:
		return strconv.Itoa(n) + " " + noun + "s"
	}
}
