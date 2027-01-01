package cache

import (
	"errors"
	"fmt"
	"slices"

	"github.com/Takishima/nix-ready/internal/proxy"
)

// lasting marks an error that asking again does not change.
type lasting struct{ error }

func (l lasting) Unwrap() error { return l.error }

func lastingf(format string, values ...any) error {
	return lasting{fmt.Errorf(format, values...)}
}

// notAsked is the error of a lookup in a cache that is skipped. It holds the error of another
// file, which says nothing about the file of this lookup.
type notAsked struct{ error }

// WillNotPass is the one list for the attempts of a lookup and for a wait: an error that
// asking again does not change. Of the errors joined for a path, one such error is enough.
func WillNotPass(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		return slices.ContainsFunc(joined.Unwrap(), WillNotPass)
	}
	var (
		skipped  notAsked
		status   httpStatus
		refused  tunnelRefused
		socks    proxy.SOCKSError
		unusable *proxy.VariableError
		marked   lasting
	)
	switch {
	case errors.As(err, &skipped):
		return false
	case errors.As(err, &status):
		return !mayPassLater(int(status))
	case errors.As(err, &refused):
		return !mayPassLater(int(refused))
	case errors.As(err, &socks):
		return socks.WillNotPass()
	}
	return errors.As(err, &unusable) || errors.As(err, &marked)
}
