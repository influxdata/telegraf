package globpath

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"

	"github.com/bmatcuk/doublestar/v3"
	"github.com/gobwas/glob"
)

type GlobPath struct {
	path         string
	hasMeta      bool
	HasSuperMeta bool
	rootGlob     string
	g            *glob.Pattern
}

func Compile(path string) (*GlobPath, error) {
	out := GlobPath{
		hasMeta:      hasMeta(path),
		HasSuperMeta: hasSuperMeta(path),
		path:         filepath.FromSlash(path),
	}

	// if there are no glob meta characters in the path, don't bother compiling
	// a glob object
	if !out.hasMeta || !out.HasSuperMeta {
		return &out, nil
	}

	// find the root elements of the object path, the entry point for recursion
	// when you have a super-meta in your path (which are :
	// glob(/your/expression/until/first/star/of/super-meta))
	out.rootGlob = path[:strings.Index(path, "**")+1]
	var err error
	if out.g, err = glob.Compile(path, os.PathSeparator); err != nil {
		return nil, err
	}
	return &out, nil
}

// Match returns all files matching the expression.
// If it's a static path, returns path.
// All returned path will have the host platform separator.
func (g *GlobPath) Match() []string {
	g.normalizePath()
	//nolint:errcheck // Match keeps its historical best-effort behavior.
	files, _ := doublestar.Glob(g.path)
	return files
}

// MatchWithError returns all files matching the expression or reports a
// malformed pattern. Returned paths use the host platform separator.
func (g *GlobPath) MatchWithError() ([]string, error) {
	g.normalizePath()

	// Glob can return before parsing a malformed pattern when a parent
	// directory is missing. Validate independently of filesystem traversal.
	if err := validatePattern(g.path); err != nil {
		return nil, err
	}
	return doublestar.Glob(g.path)
}

func validatePattern(pattern string) error {
	// GlobOS expands leading alternatives before normalizing separators. Do the
	// same so escaped commas and platform-specific paths retain their meaning.
	if strings.HasPrefix(pattern, "{") {
		options, endOptions := splitAlternatives(pattern[1:])
		if endOptions == -1 {
			return doublestar.ErrBadPattern
		}
		for _, option := range options {
			if err := validatePattern(option + pattern[endOptions+1:]); err != nil {
				return err
			}
		}
		return nil
	}

	pattern = filepath.ToSlash(pattern)
	for index := 0; index < len(pattern); {
		char, size := utf8.DecodeRuneInString(pattern[index:])
		switch char {
		case '*', '?':
			index += size
		case '\\':
			index += size
			if index >= len(pattern) {
				return doublestar.ErrBadPattern
			}
			escaped, escapedSize := utf8.DecodeRuneInString(pattern[index:])
			if escaped == utf8.RuneError {
				return doublestar.ErrBadPattern
			}
			index += escapedSize
		case '[':
			classEnd := indexRuneWithEscaping(pattern[index+size:], ']')
			if classEnd == -1 {
				return doublestar.ErrBadPattern
			}
			classEnd += index + size
			if err := validateCharacterClass(pattern[index+size : classEnd]); err != nil {
				return err
			}
			index = classEnd + 1
		case '{':
			options, endOptions := splitAlternatives(pattern[index+size:])
			if endOptions == -1 {
				return doublestar.ErrBadPattern
			}
			for _, option := range options {
				if err := validatePattern(option + pattern[index+size+endOptions:]); err != nil {
					return err
				}
			}
			return nil
		default:
			index += size
		}
	}
	return nil
}

func indexRuneWithEscaping(pattern string, target rune) int {
	for index, char := range pattern {
		if char == target && (index == 0 || pattern[index-1] != '\\') {
			return index
		}
	}
	return -1
}

func validateCharacterClass(pattern string) error {
	class := []rune(pattern)
	if len(class) == 0 {
		return doublestar.ErrBadPattern
	}
	index := 0
	if class[0] == '^' || class[0] == '!' {
		index++
	}
	for index < len(class) {
		low := class[index]
		if low == '-' {
			return doublestar.ErrBadPattern
		}
		index++
		if low == '\\' {
			if index >= len(class) {
				return doublestar.ErrBadPattern
			}
			index++
		}
		if index < len(class) && class[index] == '-' {
			index++
			if index >= len(class) {
				return doublestar.ErrBadPattern
			}
			high := class[index]
			index++
			if high == '-' {
				return doublestar.ErrBadPattern
			}
			if high == '\\' {
				if index >= len(class) {
					return doublestar.ErrBadPattern
				}
				index++
			}
		}
	}
	return nil
}

func splitAlternatives(pattern string) ([]string, int) {
	options := make([]string, 0, 2)
	depth := 1
	escaped := false
	start := 0
	index := 0
	for depth > 0 {
		if index >= len(pattern) {
			return nil, -1
		}
		char, size := utf8.DecodeRuneInString(pattern[index:])
		switch {
		case escaped:
			escaped = false
		case char == '\\':
			escaped = true
		case char == '{':
			depth++
		case char == '}':
			depth--
		case char == ',' && depth == 1:
			options = append(options, pattern[start:index])
			start = index + size
		}
		index += size
	}
	return append(options, pattern[start:index-1]), index
}

func (g *GlobPath) normalizePath() {
	// This string replacement is for backwards compatibility support
	// The original implementation allowed **.txt but the double star package requires **/**.txt
	g.path = strings.ReplaceAll(g.path, "**/**", "**")
	g.path = strings.ReplaceAll(g.path, "**", "**/**")
}

// MatchString tests the path string against the glob.  The path should contain
// the host platform separator.
func (g *GlobPath) MatchString(path string) bool {
	if !g.HasSuperMeta {
		//nolint:errcheck // pattern is known
		res, _ := filepath.Match(g.path, path)
		return res
	}
	return g.g.Match(path)
}

// GetRoots returns a list of files and directories which should be optimal
// prefixes of matching files when you have a super-meta in your expression :
// - any directory under these roots may contain a matching file
// - no file outside of these roots can match the pattern
// Note that it returns both files and directories.
// All returned path will have the host platform separator.
func (g *GlobPath) GetRoots() []string {
	if !g.hasMeta {
		return []string{g.path}
	}
	if !g.HasSuperMeta {
		//nolint:errcheck // pattern is known
		matches, _ := filepath.Glob(g.path)
		return matches
	}
	//nolint:errcheck // pattern is known
	roots, _ := filepath.Glob(g.rootGlob)
	return roots
}

// HasUnescapedMeta reports whether path contains unescaped magic glob characters.
// Backslash escapes metacharacters except on Windows, where it is a separator.
func HasUnescapedMeta(path string) bool {
	escaped := false
	for _, char := range path {
		if escaped {
			escaped = false
			continue
		}
		if runtime.GOOS != "windows" && char == '\\' {
			escaped = true
			continue
		}
		if strings.ContainsRune("*?[{", char) {
			return true
		}
	}
	return false
}

// hasMeta reports whether path contains any magic glob characters.
func hasMeta(path string) bool {
	return strings.ContainsAny(path, "*?[")
}

// hasSuperMeta reports whether path contains any super magic glob characters (**).
func hasSuperMeta(path string) bool {
	return strings.Contains(path, "**")
}
