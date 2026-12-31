package globpath

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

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
	normalized := []byte(pattern)
	alternatives := 0

	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '\\':
			if os.PathSeparator != '\\' {
				i++
				if i >= len(pattern) {
					return doublestar.ErrBadPattern
				}
			}
		case '[':
			// Doublestar accepts ! as class negation while filepath.Match
			// accepts ^. Preserve a lone literal ! class.
			if i+2 < len(pattern) && pattern[i+1] == '!' && pattern[i+2] != ']' {
				normalized[i+1] = '^'
			}

			closed := false
			for i++; i < len(pattern); i++ {
				if os.PathSeparator != '\\' && pattern[i] == '\\' {
					i++
					continue
				}
				if pattern[i] == ']' {
					closed = true
					break
				}
			}
			if !closed {
				return doublestar.ErrBadPattern
			}
		case '{':
			alternatives++
		case '}':
			if alternatives > 0 {
				alternatives--
			}
		}
	}

	if alternatives > 0 {
		return doublestar.ErrBadPattern
	}
	_, err := filepath.Match(string(normalized), string(normalized))
	return err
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
