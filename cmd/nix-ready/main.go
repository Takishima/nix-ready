// Command nix-ready tells a CI job whether a Nix build result is ready.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/spf13/pflag"
)

// version is replaced at build time.
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := pflag.NewFlagSet("nix-ready", pflag.ContinueOnError)
	flags.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "Usage of nix-ready:\n%s", flags.FlagUsages())
	}
	showVersion := flags.Bool("version", false, "print the version and exit")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return 0
		}
		_, _ = fmt.Fprintln(stderr, "nix-ready:", err)
		flags.Usage()
		return 2
	}
	if *showVersion && flags.NArg() == 0 {
		if _, err := fmt.Fprintln(stdout, "nix-ready", version); err != nil {
			_, _ = fmt.Fprintln(stderr, "nix-ready:", err)
			return 2
		}
		return 0
	}
	flags.Usage()
	return 2
}
