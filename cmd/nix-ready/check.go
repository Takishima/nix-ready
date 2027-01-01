package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/pflag"

	"github.com/Takishima/nix-ready/internal/check"
	"github.com/Takishima/nix-ready/internal/input"
	"github.com/Takishima/nix-ready/internal/nixsettings"
	"github.com/Takishima/nix-ready/internal/proxy"
)

const (
	checkUsage = `Usage: nix-ready check [flags] [path...]

Says whether the paths are ready: whether the caches hold each of them and all
that it references. A path is a store path, a path below one, or a link to one,
such as ./result. Flags may stand before or after the paths.

Flags:
%s` + environmentUsage + `
Exit codes:
  0  ready
  1  not ready: a path is in no cache
  2  an error, also when a cache gave no answer about a path
`
	environmentUsage = `
Environment:
  http_proxy, https_proxy, all_proxy, no_proxy
      A cache over HTTP or HTTPS is asked through the proxy that these name,
      by the rules of curl, which asks for Nix. All but http_proxy are also
      read in capitals. Unlike curl, nix-ready offers a SOCKS5 proxy no
      login with GSSAPI.
`
	usageWidth = 80
)

type checkFlags struct {
	caches, resultFiles, allowMissing []string
	fromStdin, outputsOnly, asJSON    bool
}

// resultLine names its type, so that wait can print lines of other types before it.
type resultLine struct {
	Type           string        `json:"type"`
	Status         string        `json:"status"`
	Missing        []string      `json:"missing"`
	AllowedMissing []string      `json:"allowedMissing"`
	Unknown        []unknownPath `json:"unknown"`
}

type unknownPath struct {
	Path  string `json:"path"`
	Error string `json:"error"`
}

func (c cli) check(ctx context.Context, args []string) int {
	flags := pflag.NewFlagSet("nix-ready check", pflag.ContinueOnError)
	flags.Usage = func() {
		_, _ = fmt.Fprintf(c.stderr, checkUsage, flags.FlagUsagesWrapped(usageWidth))
	}
	var given checkFlags
	given.register(flags)
	flags.BoolVar(&given.asJSON, "json", false, "print the result as one line of JSON")
	if exitCode, parsed := c.parse(flags, args); !parsed {
		return exitCode
	}

	request, err := c.checkRequest(ctx, given, flags.Args())
	if err != nil {
		return c.fail(err)
	}
	report, err := check.Run(ctx, request)
	if err != nil {
		return c.fail(err)
	}
	return c.printReportAndExitCode(report, given.asJSON)
}

// register leaves out --json, which each command describes itself.
func (given *checkFlags) register(flags *pflag.FlagSet) {
	flags.StringArrayVar(&given.caches, "cache", nil, "ask the cache at this `url`, which starts with http://, https:// or file://. "+
		"Repeat the flag for more caches: they are asked in Nix's order, by priority and then as given. "+
		"Without the flag, the substituters of Nix's configuration are asked, as the user who runs nix-ready has them")
	flags.BoolVar(&given.fromStdin, "stdin", false, "also read paths from standard input, separated by white space")
	flags.StringArrayVar(&given.resultFiles, "from-result", nil, "also take the outputs in this result `file` of nix-fast-build: "+
		"those of each build, and of each evaluation that found them in a cache or in the store. "+
		"A failed build or evaluation in the file is an error. The flag can be repeated")
	flags.StringArrayVar(&given.allowMissing, "allow-missing", nil, "do not fail when no cache holds this `path`. "+
		"It is listed, and what it references is not checked. The flag can be repeated")
	flags.BoolVar(&given.outputsOnly, "outputs-only", false, "check the paths without what they reference")
}

func (c cli) printReportAndExitCode(report check.Report, asJSON bool) int {
	printReport := printText
	if asJSON {
		printReport = printJSON
	}
	if err := printReport(c.stdout, report); err != nil {
		return c.fail(err)
	}
	switch {
	case len(report.Unknown) > 0:
		return c.fail(fmt.Errorf("%s not be looked up", count(len(report.Unknown), "path could", "paths could")))
	case len(report.Missing) > 0:
		return 1
	}
	return 0
}

func (c cli) checkRequest(ctx context.Context, given checkFlags, paths []string) (check.Request, error) {
	if given.fromStdin {
		text, err := readAll(ctx, c.stdin)
		if err != nil {
			return check.Request{}, fmt.Errorf("standard input: %w", err)
		}
		paths = append(paths, input.Words(string(text))...)
	}
	for _, file := range given.resultFiles {
		content, err := os.ReadFile(file)
		if err != nil {
			return check.Request{}, err
		}
		outputs, err := input.ResultFile(content)
		if err != nil {
			return check.Request{}, fmt.Errorf("%s: %w", file, err)
		}
		paths = append(paths, outputs...)
	}
	workingDir, err := os.Getwd()
	if err == nil {
		// Nix starts a relative path where the kernel does. $PWD may name that place through a link.
		workingDir, err = filepath.EvalSymlinks(workingDir)
	}
	if err != nil {
		return check.Request{}, err
	}
	settings, err := nixsettings.Read(ctx, c.runNix)
	if err != nil {
		return check.Request{}, err
	}
	caches := given.caches
	if len(caches) == 0 {
		caches = settings.Substituters
	}
	return check.Request{
		StoreDir:     settings.StoreDir,
		NetrcFile:    settings.NetrcFile,
		Proxies:      proxy.Read(c.getenv),
		WorkingDir:   workingDir,
		Caches:       caches,
		Paths:        paths,
		MayBeMissing: given.allowMissing,
		OutputsOnly:  given.outputsOnly,
	}, nil
}

func status(report check.Report) string {
	switch {
	case len(report.Unknown) > 0:
		return "unknown"
	case len(report.Missing) > 0:
		return "notReady"
	}
	return "ready"
}

func printJSON(stdout io.Writer, report check.Report) error {
	line := resultLine{
		Type:           "result",
		Status:         status(report),
		Missing:        append([]string{}, report.Missing...),
		AllowedMissing: append([]string{}, report.MissingOnPurpose...),
		Unknown:        []unknownPath{},
	}
	for _, failure := range report.Unknown {
		line.Unknown = append(line.Unknown, unknownPath{failure.Path, failure.Err.Error()})
	}
	return json.NewEncoder(stdout).Encode(line)
}

// readAll leaves a reader that does not end once the context is done: no context stops a read.
func readAll(ctx context.Context, reader io.Reader) ([]byte, error) {
	type outcome struct {
		content []byte
		err     error
	}
	read := make(chan outcome, 1)
	go func() {
		content, err := io.ReadAll(reader)
		read <- outcome{content, err}
	}()
	select {
	case done := <-read:
		return done.content, done.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func unknownLine(failure check.Failure) string {
	return "unknown " + failure.Path + ": " + strings.ReplaceAll(failure.Err.Error(), "\n", "; ")
}

func printText(stdout io.Writer, report check.Report) error {
	type line struct{ path, text string }
	var lines []line
	for _, path := range report.Missing {
		lines = append(lines, line{path, "missing " + path})
	}
	for _, path := range report.MissingOnPurpose {
		lines = append(lines, line{path, "missing on purpose " + path})
	}
	for _, failure := range report.Unknown {
		lines = append(lines, line{failure.Path, unknownLine(failure)})
	}
	slices.SortFunc(lines, func(a, b line) int { return cmp.Compare(a.path, b.path) })

	var text strings.Builder
	for _, line := range lines {
		text.WriteString(line.text + "\n")
	}
	switch status(report) {
	case "ready":
		text.WriteString("ready\n")
	case "notReady":
		text.WriteString("not ready: " + count(len(report.Missing), "path is", "paths are") + " in no cache\n")
	}
	_, err := io.WriteString(stdout, text.String())
	return err
}

func count(number int, one, several string) string {
	if number == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", number, several)
}
