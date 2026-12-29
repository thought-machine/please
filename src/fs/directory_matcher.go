package fs

import (
	"path/filepath"
	"strings"
)

// NewDirectoryMatcher compiles directory patterns once for a tree walk. Like
// glob exclusions, patterns without a slash match the basename at any depth.
func NewDirectoryMatcher(patterns []string) func(string) bool {
	var literals []string
	var names, paths []matcher
	for _, pattern := range patterns {
		if !IsGlob(pattern) {
			literals = append(literals, pattern)
			continue
		}
		root := ""
		if strings.ContainsRune(pattern, '/') {
			// Anchor at a separator so a leading **/ can also match zero
			// components, just like a **/ in the middle of a glob.
			root = "/"
		}
		m, err := patternToMatcher(root, pattern)
		if err == nil {
			_, err = m.Match("") // Validate filepath.Match patterns too.
		}
		if err != nil {
			log.Warning("Treating invalid directory pattern %q as a literal: %s", pattern, err)
			literals = append(literals, pattern)
			continue
		}
		if root == "" {
			names = append(names, m)
		} else {
			paths = append(paths, m)
		}
	}
	return func(dir string) bool {
		base := filepath.Base(dir)
		for _, literal := range literals {
			if base == literal || dir == literal {
				return true
			}
		}
		if matchesAny(names, base) {
			return true
		}
		return len(paths) > 0 && matchesAny(paths, "/"+dir)
	}
}

func matchesAny(patterns []matcher, name string) bool {
	for _, pattern := range patterns {
		if matched, _ := pattern.Match(name); matched {
			return true
		}
	}
	return false
}
