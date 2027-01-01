// Command nix-ready tells a CI job whether a Nix build result is ready.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"time"

	"github.com/spf13/pflag"

	"github.com/Takishima/nix-ready/internal/nixsettings"
)

// version is replaced at build time.
var version = "dev"

const usage = `Usage: nix-ready <command> [flags]

Commands:
  check   say whether store paths are ready; "nix-ready check --help" says more
  wait    wait until store paths are ready; "nix-ready wait --help" says more

Flags:
%s`

const nixWaitDelay = 5 * time.Second

// cli holds what a command reaches outside the program.
type cli struct {
	stdin          io.Reader
	stdout, stderr io.Writer
	runNix         nixsettings.RunNix
	getenv         func(string) string
	// untilSignal returns a context that a signal to stop the program cancels.
	untilSignal func(context.Context) (context.Context, context.CancelFunc)
}

func main() {
	program := cli{os.Stdin, os.Stdout, os.Stderr, runNix(nixWaitDelay), os.Getenv, untilSignal}
	os.Exit(program.run(context.Background(), os.Args[1:]))
}

func (c cli) run(ctx context.Context, args []string) int {
	// Go's HTTP client logs what a server sends on an idle connection.
	log.SetOutput(io.Discard)
	flags := pflag.NewFlagSet("nix-ready", pflag.ContinueOnError)
	// The flags after a command are that command's.
	flags.SetInterspersed(false)
	flags.Usage = func() {
		_, _ = fmt.Fprintf(c.stderr, usage, flags.FlagUsages())
	}
	showVersion := flags.Bool("version", false, "print the version and exit")

	if exitCode, parsed := c.parse(flags, args); !parsed {
		return exitCode
	}
	switch {
	case *showVersion && flags.NArg() == 0:
		if _, err := fmt.Fprintln(c.stdout, "nix-ready", version); err != nil {
			return c.fail(err)
		}
		return 0
	case !*showVersion && flags.Arg(0) == "check":
		return c.check(ctx, flags.Args()[1:])
	case !*showVersion && flags.Arg(0) == "wait":
		return c.wait(ctx, flags.Args()[1:])
	}
	flags.Usage()
	return 2
}

func (c cli) parse(flags *pflag.FlagSet, args []string) (exitCode int, parsed bool) {
	err := flags.Parse(args)
	switch {
	case err == nil:
		return 0, true
	case errors.Is(err, pflag.ErrHelp):
		return 0, false
	}
	_, _ = fmt.Fprintln(c.stderr, "nix-ready:", err)
	flags.Usage()
	return 2, false
}

func (c cli) fail(err error) int {
	_, _ = fmt.Fprintln(c.stderr, "nix-ready:", err)
	return 2
}

// runNix gives up on the output of a program once waitDelay has passed since the program
// ended or was stopped: what it started may hold that output open.
func runNix(waitDelay time.Duration) nixsettings.RunNix {
	return func(ctx context.Context, program string, arguments ...string) ([]byte, error) {
		command := exec.CommandContext(ctx, program, arguments...)
		command.WaitDelay = waitDelay
		var stderr bytes.Buffer
		command.Stderr = &stderr
		output, err := command.Output()
		if said := bytes.TrimSpace(stderr.Bytes()); err != nil && len(said) > 0 {
			return nil, fmt.Errorf("%w: %s", err, said)
		}
		return output, err
	}
}
