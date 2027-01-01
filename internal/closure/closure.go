// Package closure finds the paths of a closure that Nix's substitution goal would get from no cache in a list:
// https://github.com/NixOS/nix/blob/f9d3391f588f2b77a7b57d692d082b464d60cf91/src/libstore/build/store-object-substitution-goal.cc
package closure

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"

	"github.com/Takishima/nix-ready/internal/cache"
	"github.com/Takishima/nix-ready/internal/storepath"
	"github.com/Takishima/nix-ready/internal/trust"
)

// Walker remembers the paths that Nix would take from a cache, so a later Walk asks only for the rest.
type Walker struct {
	client      *cache.Client
	addresses   []string
	outputsOnly bool
	// A cache that no walk could open yet is nil.
	caches  []*cache.Cache
	reached map[string]struct{}
	toAsk   []storepath.Path
}

// Result lists the paths that Nix would take from no cache. What they reference is unknown
// until it would.
type Result struct {
	// No cache holds these.
	MissingSoFar []storepath.Path
	// A cache holds these, but none in a form that Nix would take: a trusted key has to sign them.
	Untrusted []storepath.Path
	// A cache failed for these, and Nix would take them from no other cache.
	Unknown []Failure
}

type Failure struct {
	Path storepath.Path
	Err  error
}

type answer struct {
	path       storepath.Path
	found      found
	references []storepath.Path
	failure    error
}

// found is how far the cache that went furthest came for a path.
type found int

const (
	nowhere found = iota
	untrusted
	accepted
)

// NewWalker takes the caches as Nix takes its substituters, and asks one that is given twice
// once. With outputsOnly it follows no reference.
func NewWalker(client *cache.Client, addresses []string, roots []storepath.Path, outputsOnly bool) *Walker {
	addresses = withoutRepeats(addresses)
	walker := &Walker{
		client:      client,
		addresses:   addresses,
		outputsOnly: outputsOnly,
		caches:      make([]*cache.Cache, len(addresses)),
		reached:     make(map[string]struct{}),
	}
	walker.reach(roots)
	return walker
}

// Walk asks for the paths that no earlier walk found, and for what the ones it finds reference.
func (w *Walker) Walk(ctx context.Context) (Result, error) {
	notOpen := errors.Join(w.openCaches(ctx)...)
	open := w.inNixOrder()

	var result Result
	answers := make(chan answer)
	asking := 0
	for {
		for asking < cache.MaxParallelRequests && len(w.toAsk) > 0 && ctx.Err() == nil {
			last := len(w.toAsk) - 1
			path := w.toAsk[last]
			w.toAsk = w.toAsk[:last]
			asking++
			go func() { answers <- ask(ctx, path, open, notOpen) }()
		}
		if asking == 0 {
			break
		}
		answer := <-answers
		asking--
		switch {
		case answer.failure != nil:
			result.Unknown = append(result.Unknown, Failure{answer.path, answer.failure})
		case answer.found == nowhere:
			result.MissingSoFar = append(result.MissingSoFar, answer.path)
		case answer.found == untrusted:
			result.Untrusted = append(result.Untrusted, answer.path)
		case !w.outputsOnly:
			w.reach(answer.references)
		}
	}

	for _, failure := range result.Unknown {
		w.toAsk = append(w.toAsk, failure.Path)
	}
	w.toAsk = append(w.toAsk, result.MissingSoFar...)
	w.toAsk = append(w.toAsk, result.Untrusted...)
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	slices.SortFunc(result.MissingSoFar, byBaseName)
	slices.SortFunc(result.Untrusted, byBaseName)
	slices.SortFunc(result.Unknown, func(a, b Failure) int { return byBaseName(a.Path, b.Path) })
	return result, nil
}

// Held counts the paths that the walks have found in a cache in a form that Nix would take, also
// a walk that its context cut off.
func (w *Walker) Held() int {
	return len(w.reached) - len(w.toAsk)
}

// reach queues each path that no walk has reached before, so every path is asked for once.
func (w *Walker) reach(paths []storepath.Path) {
	for _, path := range paths {
		if _, reached := w.reached[path.BaseName()]; reached {
			continue
		}
		// A path cut from a narinfo would keep that whole file in memory.
		path = path.Clone()
		w.reached[path.BaseName()] = struct{}{}
		w.toAsk = append(w.toAsk, path)
	}
}

// openCaches tries all caches that are not open at once, as Nix opens its substituters.
func (w *Walker) openCaches(ctx context.Context) []error {
	failures := make([]error, len(w.addresses))
	var opening sync.WaitGroup
	for i, address := range w.addresses {
		if w.caches[i] == nil {
			opening.Go(func() { w.caches[i], failures[i] = w.client.Open(ctx, address) })
		}
	}
	opening.Wait()
	return failures
}

// inNixOrder lists the open caches by priority, and those of one priority in the order given:
// https://github.com/NixOS/nix/blob/f9d3391f588f2b77a7b57d692d082b464d60cf91/src/libstore/store-registration.cc#L117-L161
func (w *Walker) inNixOrder() []*cache.Cache {
	open := slices.DeleteFunc(slices.Clone(w.caches), func(opened *cache.Cache) bool { return opened == nil })
	slices.SortStableFunc(open, func(a, b *cache.Cache) int { return cmp.Compare(a.Priority(), b.Priority()) })
	return open
}

// ask stops at the first cache from which Nix would take path, and at an error at which Nix
// would ask no further cache. Unlike Nix, it counts a cache that is not open as failed.
func ask(ctx context.Context, path storepath.Path, open []*cache.Cache, notOpen error) answer {
	failures := []error{notOpen}
	furthest := nowhere
	for _, opened := range open {
		info, held, err := opened.Lookup(ctx, path)
		taken := false
		if err == nil && held {
			taken, err = opened.Accepts(info)
		}
		switch {
		case trust.StopsNix(err):
			return answer{path: path, failure: errors.Join(append(failures, err)...)}
		case err != nil:
			failures = append(failures, err)
		case taken:
			return answer{path: path, found: accepted, references: info.References}
		case held:
			furthest = untrusted
		}
	}
	return answer{path: path, found: furthest, failure: errors.Join(failures...)}
}

func withoutRepeats(addresses []string) []string {
	var once []string
	for _, address := range addresses {
		if !slices.Contains(once, address) {
			once = append(once, address)
		}
	}
	return once
}

func byBaseName(a, b storepath.Path) int {
	return strings.Compare(a.BaseName(), b.BaseName())
}
