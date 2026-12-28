// Command nix-ready tells a CI job whether a Nix build result is ready.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
)

// version is replaced at build time.
var version = "dev"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("nix-ready", flag.ContinueOnError)
	flags.SetOutput(stderr)
	showVersion := flags.Bool("version", false, "print the version and exit")

	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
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
