// Package untrusted quotes text that this program did not write, so that an error can hold it.
package untrusted

import "strconv"

const maxBytes = 64

// Quote cuts text to its first 64 bytes: a cache may send any length.
func Quote(text string) string {
	if len(text) <= maxBytes {
		return strconv.Quote(text)
	}
	return strconv.Quote(text[:maxBytes]) + "..."
}
