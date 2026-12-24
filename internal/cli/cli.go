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

// Run executes one command and returns a stable exit code (0/1/2/3).
func (a *App) Run(ctx context.Context, args []string) int {
	human := EffectiveHumanFlag(args)
	if err := a.run(ctx, args, human); err != nil {
		return WriteError(ctx, a.Stderr, human, err)
	}
	return ExitOK
}

func (a *App) run(ctx context.Context, args []string, human bool) error {
	for _, arg := range args {
		if safe.HasControlChars(arg) {
			return usageError("arguments must not contain control or formatting characters")
		}
	}
	if len(args) == 0 {
		return a.print(ctx, rootUsage)
	}
	name, rest := args[0], args[1:]
	switch name {
	case "help", "-h", "--help":
		return a.help(ctx, rest)
	case "--version":
		name = "version"
	}
	cmd, ok := commands()[name]
	if !ok {
		return usageError("unknown command %q; run 'cis help' for usage", safe.Label(name))
	}
	f, err := parseFlags(rest, cmd.flags)
	if err != nil {
		return err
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
	if !human {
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
}

// parseFlags accepts --name value and --name=value, and rejects unknown, repeated, and blank
// flags. Boolean values are validated here and read through EffectiveHumanFlag.
func parseFlags(args []string, specs map[string]bool) (*flags, error) {
	f := &flags{values: map[string]string{}}
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "--":
			f.args = append(f.args, args[i+1:]...)
			return f, nil
		case arg == "-h" || arg == "--help":
			f.help = true
			continue
		case !strings.HasPrefix(arg, "-") || arg == "-":
			f.args = append(f.args, arg)
			continue
		}
		name, val, hasValue := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		isBool, ok := specs[name]
		if !ok || !strings.HasPrefix(arg, "--") {
			return nil, usageError("unknown flag %q", safe.Label(arg))
		}
		if seen[name] {
			return nil, usageError("flag --%s must not be repeated", name)
		}
		seen[name] = true
		if isBool {
			if _, err := strconv.ParseBool(val); hasValue && err != nil {
				return nil, usageError("flag --%s expects true or false", name)
			}
			continue
		}
		if !hasValue {
			if i++; i >= len(args) {
				return nil, usageError("flag --%s requires a value", name)
			}
			val = args[i]
		}
		if strings.TrimSpace(val) == "" {
			return nil, usageError("flag --%s must not be empty", name)
		}
		f.values[name] = val
	}
	return f, nil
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
