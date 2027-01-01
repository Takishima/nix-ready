package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/pflag"

	"github.com/Takishima/nix-ready/internal/check"
)

const (
	waitUsage = `Usage: nix-ready wait [flags] [path...]

Waits until the paths are ready, as "nix-ready check" says it. It looks at
once, then after 1 second, and after twice as long each time, up to 30 seconds.
A look asks only for what the look before did not find. Each look that another
follows prints one line, and the last look prints what check prints.

The time limit starts with the first look. With --stdin, standard input is
read to its end before that, however long it takes, since a build may still
be writing the paths.

The last look starts before the time limit by 1 second, or by twice the time
that the look before it took, whichever is longer. A look that ends later than
that is followed at once by another, while one as long as it still fits. If
the time limit cuts a look off, the look before it decides, unless the look
that was cut off had found a path: then the result is an error.

The wait ends at once when a path is in no cache and a cache gives an error
for it that asking again does not change, such as a login that it refuses.

Flags:
%s` + environmentUsage + `
Exit codes:
  0  ready
  1  at the last look before the time limit, a path is still in no cache, in
     none with a trusted signature, or with --nar-files in none with its NAR
     file
  2  an error, also when a cache gave no answer about a path at the last look,
     when the time limit passed during the first look or during a look that
     had found a path, and after SIGINT or SIGTERM
`
	defaultTimeout = 10 * time.Minute
)

// progressLine stands before the resultLine, once for each look that another look follows.
type progressLine struct {
	Type            string       `json:"type"`
	MissingCount    int          `json:"missingCount"`
	UntrustedCount  int          `json:"untrustedCount"`
	NoNARFileCount  int          `json:"noNarFileCount"`
	UnknownCount    int          `json:"unknownCount"`
	FirstUnknown    *unknownPath `json:"firstUnknown,omitempty"`
	NextLookSeconds int          `json:"nextLookSeconds"`
}

func (c cli) wait(ctx context.Context, args []string) int {
	flags := pflag.NewFlagSet("nix-ready wait", pflag.ContinueOnError)
	flags.Usage = func() {
		_, _ = fmt.Fprintf(c.stderr, waitUsage, flags.FlagUsagesWrapped(usageWidth))
	}
	var given checkFlags
	given.register(flags)
	flags.BoolVar(&given.asJSON, "json", false, "print each look, and then the result, as a line of JSON")
	timeout := flags.Duration("timeout", defaultTimeout, "give up once this `duration` has passed, such as 90s or 1h30m")
	if exitCode, parsed := c.parse(flags, args); !parsed {
		return exitCode
	}
	if *timeout <= 0 {
		return c.fail(fmt.Errorf("the --timeout of %s is not more than zero", *timeout))
	}

	ctx, stop := c.untilSignal(ctx)
	defer stop()
	report, err := c.waitFor(ctx, given, flags.Args(), *timeout)
	if err != nil {
		if stopped := context.Cause(ctx); stopped != nil {
			err = stopped
		}
		return c.fail(err)
	}
	return c.printReportAndExitCode(report, given.asJSON)
}

func (c cli) waitFor(ctx context.Context, given checkFlags, paths []string, timeout time.Duration) (check.Report, error) {
	request, err := c.checkRequest(ctx, given, paths)
	if err != nil {
		return check.Report{}, err
	}
	printProgress := printProgressText
	if given.asJSON {
		printProgress = printProgressJSON
	}
	return check.Wait(ctx, request, timeout, func(progress check.Progress) error {
		return printProgress(c.stdout, progress)
	})
}

// untilSignal names SIGINT or SIGTERM as the cause of the context that it cancels.
// A second signal then ends the program at once, as it does without a handler.
func untilSignal(parent context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancelCause(parent)
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case received := <-signals:
			signal.Stop(signals)
			name := "SIGTERM"
			if received == os.Interrupt {
				name = "SIGINT"
			}
			cancel(fmt.Errorf("stopped by %s", name))
		case <-ctx.Done():
		}
	}()
	return ctx, func() {
		signal.Stop(signals)
		cancel(nil)
	}
}

// wholeSeconds rounds up a pause that the time limit shortened: the look comes no later than said.
func wholeSeconds(pause time.Duration) int {
	return int((pause + time.Second - 1) / time.Second)
}

func printProgressText(stdout io.Writer, progress check.Progress) error {
	waiting := notReady(progress.Report)
	if unknown := len(progress.Unknown); unknown > 0 {
		waiting = append(waiting, count(unknown, "path could", "paths could")+" not be looked up")
	}
	text := fmt.Sprintf("waiting: %s; next look in %ds\n", strings.Join(waiting, ", "), wholeSeconds(progress.NextLook))
	if len(progress.Unknown) > 0 {
		text += unknownLine(progress.Unknown[0]) + "\n"
	}
	_, err := io.WriteString(stdout, text)
	return err
}

func printProgressJSON(stdout io.Writer, progress check.Progress) error {
	line := progressLine{
		Type:            "progress",
		MissingCount:    len(progress.Missing),
		UntrustedCount:  len(progress.Untrusted),
		NoNARFileCount:  len(progress.NoNARFile),
		UnknownCount:    len(progress.Unknown),
		NextLookSeconds: wholeSeconds(progress.NextLook),
	}
	if len(progress.Unknown) > 0 {
		first := progress.Unknown[0]
		line.FirstUnknown = &unknownPath{first.Path, first.Err.Error()}
	}
	return json.NewEncoder(stdout).Encode(line)
}
