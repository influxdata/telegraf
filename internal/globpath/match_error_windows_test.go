//go:build windows

package globpath

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestValidatePatternLeadingAlternative(t *testing.T) {
	pattern := filepath.FromSlash("{a[/,b]}")
	require.NoError(t, validatePattern(pattern))
}
