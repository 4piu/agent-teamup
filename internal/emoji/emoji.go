// Package emoji decides which strings are standard emoji, for message
// reactions.
//
// Decision: a generated, pinned set of fully-qualified emoji, checked by
// exact lookup. Serves: owner decision 2, any standard emoji from a picker.
// Evidence: a "one grapheme cluster" rule accepts "a" (review R4); the exact
// set covers flags, skin tones, keycaps and ZWJ sequences without a
// heuristic. Alternative: a fixed short set, which the owner rejected. Cost:
// one generated table, and a manual bump when a newer Emoji version is
// wanted; until then a browser's newer emoji is refused as invalid, never
// changed silently. The version is pinned in third_party/unicode.
package emoji

import "sort"

//go:generate go run ./gen

// Valid reports whether s is exactly one fully-qualified emoji of the pinned
// Emoji version. Unqualified forms such as a bare U+2764, components on their
// own, and anything else are not.
func Valid(s string) bool {
	index := sort.SearchStrings(fullyQualified[:], s)
	return index < len(fullyQualified) && fullyQualified[index] == s
}

// Version returns the pinned Unicode Emoji version, such as "18.0".
func Version() string {
	return version
}
