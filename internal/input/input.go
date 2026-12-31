// Package input turns what a user hands to a command into store paths.
package input

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"syscall"

	"github.com/Takishima/nix-ready/internal/storepath"
)

// Nix follows as many links and then gives up.
const maxLinks = 1023

type result struct {
	Type        string
	Attr        string
	Success     bool
	Outputs     map[string]string
	CacheStatus string
}

// StorePaths takes each path as nix path-info does: from the working directory, through
// symbolic links into the store, and without what follows the store path.
func StorePaths(dir storepath.Dir, workingDir string, given []string) ([]storepath.Path, error) {
	var (
		paths   []storepath.Path
		refused []error
	)
	for _, one := range given {
		inStore, err := intoStore(dir, workingDir, one)
		if err != nil {
			refused = append(refused, err)
			continue
		}
		parsed, err := dir.Parse(inStore)
		if err != nil {
			refused = append(refused, err)
			continue
		}
		paths = append(paths, parsed)
	}
	if len(refused) > 0 {
		return nil, errors.Join(refused...)
	}
	return paths, nil
}

// intoStore follows a link only where the whole path is one, as Nix does.
func intoStore(dir storepath.Dir, workingDir, given string) (string, error) {
	if given == "" {
		return "", errors.New(`"" is not a store path: it is empty`)
	}
	current := given
	if !path.IsAbs(current) {
		current = path.Join(workingDir, current)
	}
	for links := 0; ; links++ {
		current = path.Clean(current)
		if storePath, inStore := withoutWhatFollows(dir, current); inStore {
			return storePath, nil
		}
		target, err := os.Readlink(current)
		if errors.Is(err, syscall.EINVAL) {
			err = fmt.Errorf("%s is not a link", current)
		}
		switch {
		case err != nil:
			return "", fmt.Errorf("%q is not a store path: it is not in %s, and it could not be followed there: %w", given, dir, err)
		case links == maxLinks:
			return "", fmt.Errorf("%q is not a store path: it leads through more than %d links", given, maxLinks)
		case !path.IsAbs(target):
			target = path.Join(path.Dir(current), target)
		}
		current = target
	}
}

func withoutWhatFollows(dir storepath.Dir, clean string) (storePath string, inStore bool) {
	for inside, parent := clean, path.Dir(clean); parent != inside; inside, parent = parent, path.Dir(parent) {
		if parent == string(dir) {
			return inside, true
		}
	}
	return "", false
}

// Words splits a text where nix path-info --stdin does.
func Words(text string) []string {
	return strings.FieldsFunc(text, func(char rune) bool { return strings.ContainsRune(" \t\n\v\f\r", char) })
}

// ResultFile lists the outputs of a run of nix-fast-build, from the file that its
// --result-file names: what it built, and what it found in a cache or in the local store.
func ResultFile(content []byte) ([]string, error) {
	var file struct{ Results *[]result }
	if err := json.Unmarshal(content, &file); err != nil {
		return nil, err
	}
	if file.Results == nil {
		return nil, errors.New(`it has no "results", as a result file of nix-fast-build has`)
	}
	var outputs []string
	for _, result := range *file.Results {
		counts, err := result.counts()
		switch {
		case err != nil:
			return nil, err
		case counts && len(result.Outputs) == 0:
			return nil, fmt.Errorf("the file names no output of %q, so they are unknown", result.Attr)
		case !counts:
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(result.Outputs)) {
			if result.Outputs[name] == "" {
				return nil, fmt.Errorf("the file names no path for the output %q of %q, so it is unknown", name, result.Attr)
			}
			outputs = append(outputs, result.Outputs[name])
		}
	}
	return outputs, nil
}

// counts leaves out an evaluation that a build follows, and one for a system that the run
// did not build for. The file does not tell the two apart.
func (r result) counts() (bool, error) {
	kinds := map[string]string{"BUILD": "build", "EVAL": "evaluation"}
	kind, buildsOrEvaluates := kinds[r.Type]
	switch {
	case !buildsOrEvaluates:
		return false, nil
	case !r.Success:
		// With --fail-fast, nix-fast-build leaves the jobs after a failure out of the file.
		return false, fmt.Errorf("the %s of %q failed, so the file may not list every output of the run", kind, r.Attr)
	case r.Type == "BUILD":
		return true, nil
	}
	switch r.CacheStatus {
	case "cached", "local":
		return true, nil
	case "notBuilt", "":
		return false, nil
	}
	return false, fmt.Errorf("%q has the cacheStatus %q, which is none of cached, local and notBuilt", r.Attr, r.CacheStatus)
}
