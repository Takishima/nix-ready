// Package check says whether store paths are ready: whether a list of caches holds each of
// them and all that it references.
package check

import (
	"context"
	"errors"

	"github.com/Takishima/nix-ready/internal/cache"
	"github.com/Takishima/nix-ready/internal/closure"
	"github.com/Takishima/nix-ready/internal/input"
	"github.com/Takishima/nix-ready/internal/proxy"
	"github.com/Takishima/nix-ready/internal/storepath"
)

type Request struct {
	StoreDir  storepath.Dir
	NetrcFile string
	Proxies   proxy.Variables
	// A relative path in Paths or MayBeMissing starts here.
	WorkingDir string
	Caches     []string
	Paths      []string
	// A path listed here does not make the answer "not ready" when no cache holds it.
	MayBeMissing []string
	// With OutputsOnly the paths count without what they reference.
	OutputsOnly bool
}

// Report lists full paths, sorted. It is ready when Missing and Unknown are empty.
type Report struct {
	Missing []string
	// What these reference is not checked: only a narinfo names the references of a path.
	MissingOnPurpose []string
	Unknown          []Failure
}

type Failure struct {
	Path string
	Err  error
}

func Run(ctx context.Context, request Request) (Report, error) {
	dir := request.StoreDir
	paths, err := input.StorePaths(dir, request.WorkingDir, request.Paths)
	if err != nil {
		return Report{}, err
	}
	mayBeMissing, err := input.StorePaths(dir, request.WorkingDir, request.MayBeMissing)
	if err != nil {
		return Report{}, err
	}
	switch {
	case len(paths) == 0:
		return Report{}, errors.New("no path to check")
	case len(request.Caches) == 0:
		return Report{}, errors.New("no cache to ask")
	}

	client := cache.NewClient(dir, request.NetrcFile, request.Proxies)
	walked, err := closure.NewWalker(client, request.Caches, paths, request.OutputsOnly).Walk(ctx)
	if err != nil {
		return Report{}, err
	}

	onPurpose := make(map[string]bool, len(mayBeMissing))
	for _, path := range mayBeMissing {
		onPurpose[path.BaseName()] = true
	}
	var report Report
	for _, path := range walked.MissingSoFar {
		if onPurpose[path.BaseName()] {
			report.MissingOnPurpose = append(report.MissingOnPurpose, dir.Join(path))
		} else {
			report.Missing = append(report.Missing, dir.Join(path))
		}
	}
	for _, failure := range walked.Unknown {
		report.Unknown = append(report.Unknown, Failure{dir.Join(failure.Path), failure.Err})
	}
	return report, nil
}
