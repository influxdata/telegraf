//go:build !windows

package globpath

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMatchWithErrorAcceptsDoublestarPatterns(t *testing.T) {
	for _, pattern := range []string{
		"foo[a-z0-9_].log",
		`foo[\-].log`,
		"foo[!].log",
		"foo[^].log",
		"foo[^]].log",
		"foo\ufffd.log",
		"{one,two}/foo.log",
	} {
		t.Run(pattern, func(t *testing.T) {
			g, err := Compile(filepath.Join(t.TempDir(), "missing", pattern))
			require.NoError(t, err)
			_, err = g.MatchWithError()
			require.NoError(t, err)
		})
	}
}

func TestMatchWithErrorRejectsMalformedPatterns(t *testing.T) {
	for _, pattern := range []string{
		"foo[",
		"foo[-]",
		"foo[-x]",
		"foo[!-a]",
		"foo[^a-]",
		`foo[\]`,
		"prefix/*foo[-]",
		"prefix/{one,two}foo[-]",
		"prefix/{one,two}/foo[-]",
		"[a]*foo[-]",
		`foo\a*bar[-]`,
		`foo[a\\]`,
		"prefix/{one,two",
		"prefix/{one,{two,three}/foo",
		`prefix/foo\`,
	} {
		t.Run(pattern, func(t *testing.T) {
			g, err := Compile(filepath.Join(t.TempDir(), "missing", pattern))
			require.NoError(t, err)
			_, err = g.MatchWithError()
			require.Error(t, err)
		})
	}
}
