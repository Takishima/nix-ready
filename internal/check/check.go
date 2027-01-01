// Package check says whether store paths are ready: whether Nix would take each of them, and
// all that it references, from a cache in a list.
package check

import (
	"context"
	"errors"
	"slices"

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
	// With AcceptUnsigned no path needs a signature, and no key is read.
	AcceptUnsigned bool
	// A path needs a signature by one of the keys. Without Keys no signature counts.
	Keys *trust.Keys
	// With NARFiles a path also needs its NAR file in the cache that Nix would take it from.
	NARFiles bool
}

// Report lists full paths, sorted. It is ready when Missing, Untrusted, NoNARFile and Unknown are empty.
type Report struct {
	Missing []string
	// A cache holds these, but Nix would not take them: they need a signature by a trusted key.
	Untrusted []string
	// Nix would take these from a cache, but no such cache has their NAR file.
	NoNARFile []string
	// These are missing, untrusted or without a NAR file. What they reference is not checked.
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
	keys      *trust.Keys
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

	policy := trust.Policy{AcceptUnsigned: request.AcceptUnsigned, Keys: request.Keys}
	client := cache.NewClient(dir, request.NetrcFile, request.Proxies, policy)
	onPurpose := make(map[string]bool, len(mayBeMissing))
	for _, path := range mayBeMissing {
		onPurpose[path.BaseName()] = true
	}
	options := closure.Options{OutputsOnly: request.OutputsOnly, NARFiles: request.NARFiles}
	return &looker{dir, closure.NewWalker(client, request.Caches, paths, options), request.Keys, onPurpose}, nil
}

func (l *looker) look(ctx context.Context) (Report, error) {
	heldBefore := l.walker.Held()
	walked, err := l.walker.Walk(ctx)
	if keysErr := l.keys.Err(); keysErr != nil {
		return Report{}, damagedKeys{keysErr}
	}
	switch {
	case err != nil && l.walker.Held() > heldBefore:
		return Report{}, cutOffAfterFinding{err}
	case err != nil:
		return Report{}, err
	}
	missing, missingOnPurpose := l.split(walked.MissingSoFar)
	untrusted, untrustedOnPurpose := l.split(walked.Untrusted)
	noNARFile, noNARFileOnPurpose := l.split(walked.NoNARFile)
	report := Report{
		Missing: missing, Untrusted: untrusted, NoNARFile: noNARFile,
		MissingOnPurpose: slices.Concat(missingOnPurpose, untrustedOnPurpose, noNARFileOnPurpose),
	}
	slices.Sort(report.MissingOnPurpose)
	for _, failure := range walked.Unknown {
		report.Unknown = append(report.Unknown, Failure{l.dir.Join(failure.Path), failure.Err})
	}
	return report, nil
}

func (l *looker) split(paths []storepath.Path) (rest, onPurpose []string) {
	for _, path := range paths {
		if l.onPurpose[path.BaseName()] {
			onPurpose = append(onPurpose, l.dir.Join(path))
		} else {
			rest = append(rest, l.dir.Join(path))
		}
	}
	return rest, onPurpose
}
