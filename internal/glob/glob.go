// Package glob implements the broker's single glob syntax, used for policy matches, process
// paths and connector selectors. '*' matches any run of characters, including '/' and '\',
// and '?' matches exactly one character. Matching is case-insensitive because tool names,
// Windows paths and connector names are all compared case-insensitively.
package glob

import (
	"slices"
	"strings"
)

// Match reports whether s matches pattern.
func Match(pattern, s string) bool {
	p := []rune(strings.ToLower(pattern))
	t := []rune(strings.ToLower(s))

	// Iterative wildcard match with single-star backtracking: linear in practice and
	// immune to the exponential blowup of naive recursion on patterns like "*a*a*a*".
	pi, ti := 0, 0
	star, mark := -1, 0
	for ti < len(t) {
		switch {
		case pi < len(p) && (p[pi] == '?' || p[pi] == t[ti]):
			pi++
			ti++
		case pi < len(p) && p[pi] == '*':
			star, mark = pi, ti
			pi++
		case star >= 0:
			pi = star + 1
			mark++
			ti = mark
		default:
			return false
		}
	}
	for pi < len(p) && p[pi] == '*' {
		pi++
	}
	return pi == len(p)
}

// SamePrefix reports whether pattern treats strings starting with a exactly as it treats
// strings starting with b, whatever follows: after reading either, the same positions in
// the pattern are still live. It may say false for an oddly written pattern that happens to
// be equivalent, never true for one that isn't.
func SamePrefix(pattern, a, b string) bool {
	return slices.Equal(after(pattern, a), after(pattern, b))
}

// after returns which positions in pattern can be reached by reading all of s.
func after(pattern, s string) []bool {
	p := []rune(strings.ToLower(pattern))
	// A star may match nothing, so reaching one also reaches what follows it.
	reach := func(live []bool, i int) {
		for ; i < len(p) && p[i] == '*'; i++ {
			live[i] = true
		}
		live[i] = true
	}
	live := make([]bool, len(p)+1)
	reach(live, 0)
	for _, c := range strings.ToLower(s) {
		next := make([]bool, len(p)+1)
		for i, on := range live[:len(p)] {
			switch {
			case !on:
			case p[i] == '*':
				reach(next, i)
			case p[i] == '?' || p[i] == c:
				reach(next, i+1)
			}
		}
		live = next
	}
	return live
}
