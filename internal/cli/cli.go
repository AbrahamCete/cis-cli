// Package cli implements the cis command line.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"strconv"
	"strings"

	"github.com/AbrahamCete/cis-cli/internal/cis"
	"github.com/AbrahamCete/cis-cli/internal/safe"
)

// App wires dependencies for command execution.
type App struct {
	Version string
	Client  *cis.Client
	Stdin   io.Reader
	Stdout  io.Writer
	Stderr  io.Writer
	RunMCP  func(ctx context.Context, client *cis.Client, stdin io.Reader, stdout io.Writer) error
}

func usageError(format string, args ...any) error {
	return &cis.ValidationError{Message: fmt.Sprintf(format, args...)}
}

// command describes one subcommand. run returns the JSON payload and its text rendering.
type command struct {
	usage string
	// flags maps each flag to true when it is boolean.
	flags map[string]bool
	// args is the accepted range of positional arguments.
	minArgs, maxArgs int
	run              func(ctx context.Context, a *App, f *flags) (any, func(*printer), error)
}

func flagSet(names ...string) map[string]bool {
	set := map[string]bool{"human": true}
	for _, n := range names {
		set[n] = false
	}
	return set
}

func commands() map[string]command {
	paged := flagSet("query", "category", "sort", "page", "page-size")
	dated := maps.Clone(paged)
	dated["since"], dated["until"] = false, false
	ofSurvey := maps.Clone(dated)
	ofSurvey["survey"] = false

	return map[string]command{
		"surveys": {usage: surveysUsage, flags: dated,
			run: func(ctx context.Context, a *App, f *flags) (any, func(*printer), error) {
				o, err := f.search()
				if err != nil {
					return nil, nil, err
				}
				r, err := a.Client.SearchSurveys(ctx, o)
				return r, func(p *printer) { p.surveys(r) }, err
			}},
		"survey": {usage: surveyUsage, flags: flagSet(), minArgs: 1, maxArgs: 1,
			run: func(ctx context.Context, a *App, f *flags) (any, func(*printer), error) {
				r, err := a.Client.GetSurvey(ctx, f.args[0])
				return r, func(p *printer) { p.survey(r) }, err
			}},
		"questions": {usage: questionsUsage, flags: ofSurvey,
			run: func(ctx context.Context, a *App, f *flags) (any, func(*printer), error) {
				o, err := f.search()
				if err != nil {
					return nil, nil, err
				}
				r, err := a.Client.SearchQuestions(ctx, o)
				return r, func(p *printer) { p.questions(r) }, err
			}},
		"question": {usage: questionUsage, flags: flagSet(), minArgs: 1, maxArgs: 1,
			run: func(ctx context.Context, a *App, f *flags) (any, func(*printer), error) {
				r, err := a.Client.GetQuestion(ctx, f.args[0])
				return r, func(p *printer) { p.question(r) }, err
			}},
		"series": {usage: seriesUsage, flags: paged,
			run: func(ctx context.Context, a *App, f *flags) (any, func(*printer), error) {
				o, err := f.search()
				if err != nil {
					return nil, nil, err
				}
				r, err := a.Client.SearchSeries(ctx, o)
				return r, func(p *printer) { p.seriesList(r) }, err
			}},
		"series-get": {usage: seriesGetUsage, flags: flagSet(), minArgs: 1, maxArgs: 1,
			run: func(ctx context.Context, a *App, f *flags) (any, func(*printer), error) {
				r, err := a.Client.GetSeries(ctx, f.args[0])
				return r, func(p *printer) { p.series(r) }, err
			}},
		"taxonomies": {usage: taxonomiesUsage, flags: flagSet("contains"), maxArgs: 1,
			run: func(ctx context.Context, a *App, f *flags) (any, func(*printer), error) {
				vocabulary := ""
				if len(f.args) == 1 {
					// Checked here so that an empty argument is not taken for "no argument".
					var err error
					if vocabulary, err = cis.ValidateVocabulary(f.args[0]); err != nil {
						return nil, nil, err
					}
				}
				r, err := a.Client.Taxonomies(ctx, vocabulary, f.values["contains"])
				return r, func(p *printer) { p.taxonomies(r) }, err
			}},
		"version": {usage: versionUsage, flags: flagSet(),
			run: func(_ context.Context, a *App, _ *flags) (any, func(*printer), error) {
				return map[string]string{"name": "cis", "version": a.Version},
					func(p *printer) { p.linef("cis %s", a.Version) }, nil
			}},
		"mcp": {usage: mcpUsage, flags: map[string]bool{}},
	}
}

// invocation is a parsed command line. It is parsed once, so that the output mode and the
// command always agree on which arguments are flags and which are values.
type invocation struct {
	name  string
	cmd   command
	known bool
	flags *flags
	// flagErr is the first flag error. flags is usable even when it is set.
	flagErr error
}

func parse(args []string) invocation {
	if len(args) == 0 {
		return invocation{flags: &flags{}}
	}
	inv := invocation{name: args[0]}
	if inv.name == "--version" {
		inv.name = "version"
	}
	inv.cmd, inv.known = commands()[inv.name]
	rest := args[1:]
	if !inv.known && strings.HasPrefix(inv.name, "-") {
		rest = args // a flag where the command should be, as in "cis --human"
	}
	inv.flags, inv.flagErr = parseFlags(rest, inv.cmd.flags)
	return inv
}

// EffectiveHumanFlag reports whether --human applies to a command line, even an invalid one, so
// that errors found before Run (such as CIS_BASE_URL validation) use the right format.
func EffectiveHumanFlag(args []string) bool { return parse(args).flags.human }

// Run executes one command and returns a stable exit code (0/1/2/3).
func (a *App) Run(ctx context.Context, args []string) int {
	inv := parse(args)
	if err := a.run(ctx, args, inv); err != nil {
		return WriteError(ctx, a.Stderr, inv.flags.human, err)
	}
	return ExitOK
}

func (a *App) run(ctx context.Context, args []string, inv invocation) error {
	for _, arg := range args {
		if safe.HasControlChars(arg) {
			return usageError("arguments must not contain control or formatting characters")
		}
	}
	if len(args) == 0 {
		return a.print(ctx, rootUsage)
	}
	name, cmd, f := inv.name, inv.cmd, inv.flags
	switch name {
	case "help", "-h", "--help":
		return a.help(ctx, args[1:])
	}
	if !inv.known {
		return usageError("unknown command %q; run 'cis help' for usage", safe.Label(name))
	}
	if inv.flagErr != nil {
		return inv.flagErr
	}
	if f.help {
		return a.print(ctx, cmd.usage)
	}
	if len(f.args) < cmd.minArgs || len(f.args) > cmd.maxArgs {
		return usageError("wrong number of arguments; run 'cis help %s' for usage", name)
	}
	if name == "mcp" {
		return a.RunMCP(ctx, a.Client, a.Stdin, a.Stdout)
	}
	payload, render, err := cmd.run(ctx, a, f)
	if err != nil {
		return err
	}
	if !f.human {
		return outputError(writeJSON(ctx, a.Stdout, payload))
	}
	var p printer
	render(&p)
	return outputError(writeContext(ctx, a.Stdout, p.buf.Bytes()))
}

func (a *App) help(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return a.print(ctx, rootUsage)
	}
	cmd, ok := commands()[args[0]]
	if len(args) > 1 || !ok {
		return usageError("help accepts one command name; run 'cis help' for the list")
	}
	return a.print(ctx, cmd.usage)
}

func (a *App) print(ctx context.Context, text string) error {
	return outputError(writeContext(ctx, a.Stdout, []byte(text)))
}

func outputError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) {
		return err
	}
	return fmt.Errorf("failed writing output: %w", err)
}

// flags holds parsed arguments. An absent flag has no entry in values.
type flags struct {
	values map[string]string
	args   []string
	help   bool
	human  bool
}

// parseFlags accepts --name value and --name=value, and rejects unknown, repeated, and blank
// flags. A separate value must not start with "--": that is a forgotten value, not a value. After
// an error it keeps scanning, so that a later --human still selects how the error is printed; it
// returns the first error along with the flags.
func parseFlags(args []string, specs map[string]bool) (*flags, error) {
	f := &flags{values: map[string]string{}}
	seen := map[string]bool{}
	var firstErr error
	fail := func(format string, a ...any) {
		if firstErr == nil {
			firstErr = usageError(format, a...)
		}
	}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			f.args = append(f.args, args[i+1:]...)
			return f, firstErr
		case arg == "-h" || arg == "--help":
			f.help = true
			continue
		case !strings.HasPrefix(arg, "-") || arg == "-":
			f.args = append(f.args, arg)
			continue
		}
		name, val, hasValue := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		on, boolErr := strconv.ParseBool(val)
		if !hasValue {
			on, boolErr = true, nil
		}
		// Read even where --human is not accepted, because it still formats the error.
		if name == "human" && boolErr == nil {
			f.human = on
		}
		isBool, ok := specs[name]
		if !ok || !strings.HasPrefix(arg, "--") {
			fail("unknown flag %q", safe.Label(arg))
			continue
		}
		if seen[name] {
			fail("flag --%s must not be repeated", name)
		}
		seen[name] = true
		if isBool {
			if boolErr != nil {
				fail("flag --%s expects true or false", name)
			}
			continue
		}
		if !hasValue {
			if i+1 >= len(args) || strings.HasPrefix(args[i+1], "--") {
				fail("flag --%s requires a value; for one that starts with --, write --%s=<value>", name, name)
				continue
			}
			i++
			val = args[i]
		}
		if strings.TrimSpace(val) == "" {
			fail("flag --%s must not be empty", name)
		}
		f.values[name] = val
	}
	return f, firstErr
}

func (f *flags) integer(name string, def int) (int, error) {
	val, ok := f.values[name]
	if !ok {
		return def, nil
	}
	n, err := cis.ParseStrictInt(val)
	if err != nil {
		return 0, usageError("flag --%s must be a positive integer", name)
	}
	return n, nil
}

// search reads the common search flags; the client validates their values.
func (f *flags) search() (cis.SearchOptions, error) {
	o := cis.SearchOptions{
		Query:    f.values["query"],
		Since:    f.values["since"],
		Until:    f.values["until"],
		Category: f.values["category"],
		Survey:   f.values["survey"],
		Sort:     f.values["sort"],
	}
	var err error
	if o.Page, err = f.integer("page", 1); err != nil {
		return o, err
	}
	o.PageSize, err = f.integer("page-size", cis.DefaultPageSize)
	return o, err
}
