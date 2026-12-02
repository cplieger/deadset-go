package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/cplieger/deadset-go/v2/internal/config"
	"github.com/cplieger/deadset-go/v2/internal/jsondoc"
	"github.com/cplieger/deadset-go/v2/internal/run"
	"github.com/cplieger/deadset-go/v2/internal/scope"
	"github.com/cplieger/deadset-spec/v8/vocab"
)

// repositoryDocument is the repository configuration's name at the target root.
const repositoryDocument = "deadset.json"

// configuredFlags are the flags every verb that reads a configuration registers,
// and the values they parsed into. scope is nil for a verb that registers no flag
// for a scope document. dir is the directory the invocation runs from ([invoke]).
type configuredFlags struct {
	set        *flag.FlagSet
	target     *string
	repository *string
	central    *string
	scope      *string
	dir        string

	// configRoot is where the repository configuration is looked for when no
	// document is named for it: the target a named scope document names, which is
	// the directory analyzed, and the target root otherwise ([configuredFlags.request]).
	configRoot string
}

// configuredFlagSet registers the target root and the two configuration
// documents, and of the options cli.json lists for the verb, the scope document
// and each option supplying a setting. The verb registers the rest of its list.
func configuredFlagSet(verb, verbUsage, dir string, stderr io.Writer) configuredFlags {
	set := flag.NewFlagSet("deadset-go "+verb, flag.ContinueOnError)
	set.SetOutput(stderr)
	set.Usage = func() { fmt.Fprintln(stderr, verbUsage) }
	held := configuredFlags{
		set:        set,
		dir:        dir,
		target:     set.String("target", ".", "the target root, which holds the repository configuration"),
		repository: set.String("config", "", "the repository configuration, in place of "+repositoryDocument+" at the target root"),
		central:    set.String("central", "", "the central configuration"),
	}
	for _, name := range optionsOf(verb) {
		switch option, _ := vocab.OptionOf(name); {
		case name == "scope":
			held.scope = set.String(name, "", option.Summary)
		case option.Setting != "":
			set.String(name, "", option.Summary)
		}
	}
	return held
}

// optionsOf is the option list cli.json gives this analyzer's verb.
func optionsOf(verb string) []string {
	for _, served := range vocab.AnalyzerVerbs(language) {
		if served.Name == verb {
			return served.Options
		}
	}
	return nil
}

// resolution reads the configuration documents the parsed flags name and resolves
// them. The code is vocab.ExitClean on success, and otherwise the verb's code with
// the message already printed.
func (f *configuredFlags) resolution(ctx context.Context, stderr io.Writer) (resolved *config.Resolved, code int) {
	inputs, err := configInputs(ctx, cmp.Or(f.configRoot, *f.target), *f.repository, *f.central, f.set)
	if err != nil {
		return nil, f.unread(ctx, stderr, err)
	}
	resolved, err = config.Resolve(inputs)
	if err != nil {
		return nil, f.refused(ctx, stderr, err)
	}
	return resolved, vocab.ExitClean
}

func (f *configuredFlags) refused(ctx context.Context, stderr io.Writer, err error) int {
	if exitCodeFor(err) != vocab.ExitUsage {
		return failed(ctx, stderr, err)
	}
	fmt.Fprintf(stderr, "deadset-go: %v\n", err)
	f.set.Usage()
	return vocab.ExitUsage
}

// unread prints why an input the invocation names was not read and returns its
// code: a failure where ctx ended the read, and a usage error otherwise.
func (f *configuredFlags) unread(ctx context.Context, stderr io.Writer, err error) int {
	if ctx.Err() != nil {
		return failed(ctx, stderr, err)
	}
	fmt.Fprintf(stderr, "deadset-go: %v\n", err)
	f.set.Usage()
	return vocab.ExitUsage
}

// request is [configuredFlags.resolution] as the request a verb asks one analysis
// for.
//
// The scope resolves first, so a target or scope document the invocation names that
// cannot be read is refused as such before a configuration is looked for in it.
func (f *configuredFlags) request(ctx context.Context, stderr io.Writer) (req *run.Request, code int) {
	document := ""
	if f.scope != nil {
		document = *f.scope
	}
	resolvedScope, err := scope.Resolve(ctx, *f.target, document)
	if errors.Is(err, scope.ErrNamed) {
		return nil, f.unread(ctx, stderr, err)
	}
	if err != nil {
		return nil, failed(ctx, stderr, err)
	}
	if document != "" {
		if conflict := f.conflictingTarget(resolvedScope.Target.Path); conflict != nil {
			return nil, f.unread(ctx, stderr, conflict)
		}
		f.configRoot = resolvedScope.Target.Path
	}
	resolved, code := f.resolution(ctx, stderr)
	if code != vocab.ExitClean {
		return nil, code
	}
	invoked, err := workingDir(f.dir)
	if err != nil {
		return nil, failed(ctx, stderr, fmt.Errorf("resolve the directory the run was invoked from: %w", err))
	}
	return &run.Request{Config: resolved.Config, Provenance: resolved.Provenance, Scope: resolvedScope, ScopeNamed: document != "", RunDir: invoked}, vocab.ExitClean
}

// conflictingTarget refuses a target the invocation names that is not an existing
// directory, or whose directory is not the one the scope document names as its
// target: the repository configuration is read from the analyzed target, so the two
// must agree, and a target that cannot be read is no directory to agree with. A
// target left at its default is no name.
func (f *configuredFlags) conflictingTarget(scoped string) error {
	named := false
	f.set.Visit(func(held *flag.Flag) { named = named || held.Name == "target" })
	if !named {
		return nil
	}
	abs, err := filepath.Abs(*f.target)
	if err != nil {
		return fmt.Errorf("--target names %s, which does not resolve to a directory: %w", *f.target, err)
	}
	given, err := os.Stat(abs)
	switch {
	case err != nil:
		return fmt.Errorf("--target names %s, which is not a directory that exists: %w", abs, err)
	case !given.IsDir():
		return fmt.Errorf("--target names %s, which is not a directory", abs)
	}
	if target, err := os.Stat(scoped); err != nil || !target.IsDir() {
		return fmt.Errorf("the scope document names %s as the target, which is not a directory that exists", scoped)
	}
	if scope.Same(abs, scoped) {
		return nil
	}
	return fmt.Errorf("--target names %s and the scope document names %s as the target: name one, or the same directory", abs, scoped)
}

// parse parses args into the verb's flags, and reads the value of every option
// cli.json gives a path from the invocation's directory where it names one. Every
// verb that reads a configuration parses through it, so no path option is read
// from the process's working directory in place of the invocation's.
func (f *configuredFlags) parse(args []string) error {
	if err := f.set.Parse(args); err != nil {
		return err
	}
	if f.dir == "" {
		return nil
	}
	var refused error
	f.set.VisitAll(func(held *flag.Flag) {
		option, named := vocab.OptionOf(held.Name)
		if !named || option.Value != vocab.OptionValuePath {
			return
		}
		refused = errors.Join(refused, held.Value.Set(under(f.dir, held.Value.String())))
	})
	return refused
}

// under is path read from dir, as a process running in dir opens it: unchanged
// where empty or absolute, on dir's volume where rooted (\name), and appended to
// dir where relative, one relative to the working directory of dir's own drive
// (C:name with dir on C:) among them, since a process in dir has dir as that
// drive's. One relative to another drive's working directory is unchanged: the
// host and a process in dir inherit the same one. The append is not cleaned,
// because a process resolves a/.. past a symbolic link a, not lexically.
func under(dir, path string) string {
	if volume := filepath.VolumeName(path); volume != "" && !filepath.IsAbs(path) && strings.EqualFold(volume, filepath.VolumeName(dir)) {
		if rest := path[len(volume):]; rest != "" {
			return under(dir, rest)
		}
		return dir
	}
	switch {
	case dir == "", path == "", filepath.IsAbs(path), filepath.VolumeName(path) != "":
		return path
	case os.IsPathSeparator(path[0]):
		return filepath.VolumeName(dir) + path
	case os.IsPathSeparator(dir[len(dir)-1]):
		return dir + path
	}
	return dir + string(filepath.Separator) + path
}

// parsed parses the flags of a verb that reads a configuration and takes no
// argument.
func parsed(verb, verbUsage, dir string, args []string, stderr io.Writer) (flags *configuredFlags, code int) {
	held := configuredFlagSet(verb, verbUsage, dir, stderr)
	if err := held.parse(args); err != nil {
		return nil, vocab.ExitUsage
	}
	if held.set.NArg() != 0 {
		fmt.Fprintf(stderr, "deadset-go: %s takes no argument, got %q\n", verb, held.set.Arg(0))
		held.set.Usage()
		return nil, vocab.ExitUsage
	}
	return &held, vocab.ExitClean
}

// resolve parses the flags of a verb that reads a configuration and takes no
// argument, and resolves the documents they name.
func resolve(ctx context.Context, verb, verbUsage, dir string, args []string, stderr io.Writer) (req *run.Request, code int) {
	flags, code := parsed(verb, verbUsage, dir, args, stderr)
	if code != vocab.ExitClean {
		return nil, code
	}
	return flags.request(ctx, stderr)
}

// configInputs reads the configuration documents one invocation names. The
// repository configuration at its conventional path is optional; a document the
// invocation named is not.
func configInputs(ctx context.Context, target, repository, central string, set *flag.FlagSet) (*config.Inputs, error) {
	inputs := &config.Inputs{
		Repository: config.Document{Path: repository},
		Central:    config.Document{Path: central},
	}
	if repository == "" {
		inputs.Repository.Path = filepath.Join(target, repositoryDocument)
	}
	var err error
	if inputs.Repository.Data, err = readDocument(ctx, inputs.Repository.Path, repository == ""); err != nil {
		return nil, err
	}
	if central != "" {
		if inputs.Central.Data, err = readDocument(ctx, central, false); err != nil {
			return nil, err
		}
	}
	if inputs.Flags, err = flagSettings(set); err != nil {
		return nil, err
	}
	return inputs, nil
}

// readDocument reads one configuration document, refusing one above the bound
// the Contract sets without reading it whole. An absent optional document is no
// document.
func readDocument(ctx context.Context, path string, optional bool) ([]byte, error) {
	body, err := jsondoc.Read(ctx, path, vocab.DocumentMaxBytes)
	if optional && errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the configuration %s: %w", path, err)
	}
	return body, nil
}

// flagSettings is the settings the command line supplied, by key, each as the
// JSON value its option's kind of value requires.
func flagSettings(set *flag.FlagSet) (map[vocab.Key][]byte, error) {
	settings := map[vocab.Key][]byte{}
	var refused error
	set.Visit(func(f *flag.Flag) {
		option, held := vocab.OptionOf(f.Name)
		if !held || option.Setting == "" {
			return
		}
		encoded, err := settingValue(&option, f.Value.String())
		if err != nil {
			refused = errors.Join(refused, fmt.Errorf("--%s: %w", f.Name, err))
			return
		}
		settings[vocab.Key(option.Setting)] = encoded
	})
	return settings, refused
}

// settingValue is one flag's value as the JSON its option's kind of value
// requires: a number for an integer, a string otherwise.
func settingValue(option *vocab.Option, value string) ([]byte, error) {
	if option.Value != vocab.OptionValueInteger {
		return json.Marshal(value)
	}
	held, err := strconv.Atoi(value)
	if err != nil {
		return nil, fmt.Errorf("%s is a number, and %q is not one", option.Setting, value)
	}
	return json.Marshal(held)
}
