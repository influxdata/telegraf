package persister

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

type testStatefulPlugin struct {
	state any
}

func (p *testStatefulPlugin) GetState() any {
	return p.state
}

func (p *testStatefulPlugin) SetState(state any) error {
	p.state = state
	return nil
}

type testStructState struct {
	Count int
	Name  string
}

func TestLoadNullJSONState(t *testing.T) {
	tests := []struct {
		name     string
		initial  any
		expected any
	}{
		{name: "byte slice", initial: []byte(nil), expected: []byte(nil)},
		{name: "map", initial: map[string]int{"a": 1}, expected: map[string]int(nil)},
		{name: "struct", initial: testStructState{Count: 5, Name: "x"}, expected: testStructState{}},
		{name: "pointer to struct", initial: &testStructState{Count: 5}, expected: (*testStructState)(nil)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			filename := filepath.Join(t.TempDir(), "state.json")
			// "bnVsbA==" is base64("null"), matching how Persister.Store encodes a nil slice/map/pointer.
			require.NoError(t, os.WriteFile(filename, []byte(`{"plugin":"bnVsbA=="}`), 0o600))

			plugin := &testStatefulPlugin{state: tt.initial}
			p := &Persister{Filename: filename}
			require.NoError(t, p.Init())
			require.NoError(t, p.Register("plugin", plugin))

			require.NoError(t, p.Load())
			require.Equal(t, tt.expected, plugin.state)
		})
	}
}

func TestLoadNilInitialState(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "state.json")
	require.NoError(t, os.WriteFile(filename, []byte(`{"plugin":"bnVsbA=="}`), 0o600))

	p := &Persister{Filename: filename}
	require.NoError(t, p.Init())
	require.NoError(t, p.Register("plugin", &testStatefulPlugin{state: nil}))

	require.ErrorContains(t, p.Load(), `initial state for "plugin" is nil`)
}

func TestStoreAndLoadRoundTrip(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "state.json")

	src := &testStatefulPlugin{state: testStructState{Count: 42, Name: "ok"}}
	saver := &Persister{Filename: filename}
	require.NoError(t, saver.Init())
	require.NoError(t, saver.Register("plugin", src))
	require.NoError(t, saver.Store())

	dst := &testStatefulPlugin{state: testStructState{}}
	loader := &Persister{Filename: filename}
	require.NoError(t, loader.Init())
	require.NoError(t, loader.Register("plugin", dst))
	require.NoError(t, loader.Load())
	require.Equal(t, testStructState{Count: 42, Name: "ok"}, dst.state)
}
