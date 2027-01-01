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
	"github.com/Takishima/nix-ready/internal/trust"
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
	looker, err := newLooker(request)
	if err != nil {
		return Report{}, err
	}
	return looker.look(ctx)
}

// looker remembers what the caches held at an earlier look, so a later look asks only for the rest.
type looker struct {
	dir       storepath.Dir
	walker    *closure.Walker
	onPurpose map[string]bool
}

func newLooker(request Request) (*looker, error) {
	dir := request.StoreDir
	paths, err := input.StorePaths(dir, request.WorkingDir, request.Paths)
	if err != nil {
		return nil, err
	}
	mayBeMissing, err := input.StorePaths(dir, request.WorkingDir, request.MayBeMissing)
	if err != nil {
		return nil, err
	}
	switch {
	case len(paths) == 0:
		return nil, errors.New("no path to check")
	case len(request.Caches) == 0:
		return nil, errors.New("no cache to ask")
	}

	client := cache.NewClient(dir, request.NetrcFile, request.Proxies, trust.Policy{AcceptUnsigned: true})
	onPurpose := make(map[string]bool, len(mayBeMissing))
	for _, path := range mayBeMissing {
		onPurpose[path.BaseName()] = true
	}
	return &looker{dir, closure.NewWalker(client, request.Caches, paths, request.OutputsOnly), onPurpose}, nil
}

func (l *looker) look(ctx context.Context) (Report, error) {
	heldBefore := l.walker.Held()
	walked, err := l.walker.Walk(ctx)
	switch {
	case err != nil && l.walker.Held() > heldBefore:
		return Report{}, cutOffAfterFinding{err}
	case err != nil:
		return Report{}, err
	}
	var report Report
	for _, path := range walked.MissingSoFar {
		if l.onPurpose[path.BaseName()] {
			report.MissingOnPurpose = append(report.MissingOnPurpose, l.dir.Join(path))
		} else {
			report.Missing = append(report.Missing, l.dir.Join(path))
		}
	}
	for _, failure := range walked.Unknown {
		report.Unknown = append(report.Unknown, Failure{l.dir.Join(failure.Path), failure.Err})
	}
	return report, nil
}
