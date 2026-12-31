package globpath

import (
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHasUnescapedMeta(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		unix    bool
		windows bool
	}{
		{name: "literal", path: "metrics.out", unix: false, windows: false},
		{name: "star", path: "*.log", unix: true, windows: true},
		{name: "escaped star", path: `foo\*.log`, unix: false, windows: true},
		{name: "star after escaped backslash", path: `foo\\*.log`, unix: true, windows: true},
		{name: "braces", path: "{one,two}.log", unix: true, windows: true},
		{name: "escaped braces", path: `\{one,two}.log`, unix: false, windows: true},
		{name: "escaped brackets", path: `foo\[bar\].log`, unix: false, windows: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			expected := test.unix
			if runtime.GOOS == "windows" {
				expected = test.windows
			}
			require.Equal(t, expected, HasUnescapedMeta(test.path))
		})
	}
}
