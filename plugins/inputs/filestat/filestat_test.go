//go:build !windows

// TODO: Windows - should be enabled for Windows when super asterisk is fixed on Windows
// https://github.com/influxdata/telegraf/issues/6248

package filestat

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/testutil"
)

const (
	emptyMD5       = "d41d8cd98f00b204e9800998ecf8427e"
	emptySHA256    = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	testFileMD5    = "5a7e9b77fa25e7bb411dbd17cf403c1f"
	testFileSHA256 = "9b17fa34411e1ee1f1795b0e326f187ba7acde5ab6fc8e011ff3b0a550f9dbe2"
)

var testdataDir = getTestdataDir()

func TestGatherNoChecksums(t *testing.T) {
	fs := newFileStat()
	fs.Log = testutil.Logger{}
	fs.Files = []string{
		filepath.Join(testdataDir, "log1.log"),
		filepath.Join(testdataDir, "log2.log"),
		filepath.Join(testdataDir, "non_existent_file"),
	}

	acc := testutil.Accumulator{}
	require.NoError(t, acc.GatherError(fs.Gather))
	require.False(t, acc.HasField("filestat", "md5_sum"))
	require.False(t, acc.HasField("filestat", "sha256_sum"))

	tags1 := map[string]string{
		"file": filepath.Join(testdataDir, "log1.log"),
	}
	require.True(t, acc.HasPoint("filestat", tags1, "size_bytes", int64(0)))
	require.True(t, acc.HasPoint("filestat", tags1, "exists", int64(1)))

	tags2 := map[string]string{
		"file": filepath.Join(testdataDir, "log2.log"),
	}
	require.True(t, acc.HasPoint("filestat", tags2, "size_bytes", int64(0)))
	require.True(t, acc.HasPoint("filestat", tags2, "exists", int64(1)))

	tags3 := map[string]string{
		"file": filepath.Join(testdataDir, "non_existent_file"),
	}
	require.True(t, acc.HasPoint("filestat", tags3, "exists", int64(0)))
}

func TestGatherExplicitFiles(t *testing.T) {
	tests := []struct {
		name   string
		md5    bool
		sha256 bool
	}{
		{name: "md5 only", md5: true},
		{name: "sha256 only", sha256: true},
		{name: "both checksums", md5: true, sha256: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := newFileStat()
			fs.Log = testutil.Logger{}
			fs.Md5 = tt.md5
			fs.Sha256 = tt.sha256
			fs.Files = []string{
				filepath.Join(testdataDir, "log1.log"),
				filepath.Join(testdataDir, "log2.log"),
				filepath.Join(testdataDir, "non_existent_file"),
			}

			acc := testutil.Accumulator{}
			require.NoError(t, acc.GatherError(fs.Gather))
			require.Len(t, acc.Metrics, len(fs.Files))
			require.Equal(t, tt.md5, acc.HasField("filestat", "md5_sum"))
			require.Equal(t, tt.sha256, acc.HasField("filestat", "sha256_sum"))

			for _, name := range []string{"log1.log", "log2.log"} {
				tags := map[string]string{"file": filepath.Join(testdataDir, name)}
				require.True(t, acc.HasPoint("filestat", tags, "size_bytes", int64(0)))
				require.True(t, acc.HasPoint("filestat", tags, "exists", int64(1)))
				if tt.md5 {
					require.True(t, acc.HasPoint("filestat", tags, "md5_sum", emptyMD5))
				}
				if tt.sha256 {
					require.True(t, acc.HasPoint("filestat", tags, "sha256_sum", emptySHA256))
				}
			}

			tags := map[string]string{"file": filepath.Join(testdataDir, "non_existent_file")}
			require.True(t, acc.HasPoint("filestat", tags, "exists", int64(0)))
		})
	}
}

func TestNonExistentFile(t *testing.T) {
	fs := newFileStat()
	fs.Log = testutil.Logger{}
	fs.Md5 = true
	fs.Sha256 = true
	fs.Files = []string{
		"/non/existant/file",
	}
	acc := testutil.Accumulator{}
	require.NoError(t, acc.GatherError(fs.Gather))

	acc.AssertContainsFields(t, "filestat", map[string]any{"exists": int64(0)})
	require.False(t, acc.HasField("filestat", "error"))
	require.False(t, acc.HasField("filestat", "md5_sum"))
	require.False(t, acc.HasField("filestat", "sha256_sum"))
	require.False(t, acc.HasField("filestat", "size_bytes"))
	require.False(t, acc.HasField("filestat", "modification_time"))
}

func TestGatherGlob(t *testing.T) {
	fs := newFileStat()
	fs.Log = testutil.Logger{}
	fs.Md5 = true
	fs.Sha256 = true
	fs.Files = []string{
		filepath.Join(testdataDir, "*.log"),
	}

	acc := testutil.Accumulator{}
	require.NoError(t, acc.GatherError(fs.Gather))

	tags1 := map[string]string{
		"file": filepath.Join(testdataDir, "log1.log"),
	}
	require.True(t, acc.HasPoint("filestat", tags1, "size_bytes", int64(0)))
	require.True(t, acc.HasPoint("filestat", tags1, "exists", int64(1)))
	require.True(t, acc.HasPoint("filestat", tags1, "md5_sum", emptyMD5))
	require.True(t, acc.HasPoint("filestat", tags1, "sha256_sum", emptySHA256))

	tags2 := map[string]string{
		"file": filepath.Join(testdataDir, "log2.log"),
	}
	require.True(t, acc.HasPoint("filestat", tags2, "size_bytes", int64(0)))
	require.True(t, acc.HasPoint("filestat", tags2, "exists", int64(1)))
	require.True(t, acc.HasPoint("filestat", tags2, "md5_sum", emptyMD5))
	require.True(t, acc.HasPoint("filestat", tags2, "sha256_sum", emptySHA256))
}

func TestGatherSuperAsterisk(t *testing.T) {
	fs := newFileStat()
	fs.Log = testutil.Logger{}
	fs.Md5 = true
	fs.Sha256 = true
	fs.Files = []string{
		filepath.Join(testdataDir, "**"),
	}

	acc := testutil.Accumulator{}
	require.NoError(t, acc.GatherError(fs.Gather))

	tags1 := map[string]string{
		"file": filepath.Join(testdataDir, "log1.log"),
	}
	require.True(t, acc.HasPoint("filestat", tags1, "size_bytes", int64(0)))
	require.True(t, acc.HasPoint("filestat", tags1, "exists", int64(1)))
	require.True(t, acc.HasPoint("filestat", tags1, "md5_sum", emptyMD5))
	require.True(t, acc.HasPoint("filestat", tags1, "sha256_sum", emptySHA256))

	tags2 := map[string]string{
		"file": filepath.Join(testdataDir, "log2.log"),
	}
	require.True(t, acc.HasPoint("filestat", tags2, "size_bytes", int64(0)))
	require.True(t, acc.HasPoint("filestat", tags2, "exists", int64(1)))
	require.True(t, acc.HasPoint("filestat", tags2, "md5_sum", emptyMD5))
	require.True(t, acc.HasPoint("filestat", tags2, "sha256_sum", emptySHA256))

	tags3 := map[string]string{
		"file": filepath.Join(testdataDir, "test.conf"),
	}
	require.True(t, acc.HasPoint("filestat", tags3, "size_bytes", int64(104)))
	require.True(t, acc.HasPoint("filestat", tags3, "exists", int64(1)))
	require.True(t, acc.HasPoint("filestat", tags3, "md5_sum", testFileMD5))
	require.True(t, acc.HasPoint("filestat", tags3, "sha256_sum", testFileSHA256))
}

func TestModificationTime(t *testing.T) {
	fs := newFileStat()
	fs.Log = testutil.Logger{}
	fs.Files = []string{
		filepath.Join(testdataDir, "log1.log"),
	}

	acc := testutil.Accumulator{}
	require.NoError(t, acc.GatherError(fs.Gather))

	tags1 := map[string]string{
		"file": filepath.Join(testdataDir, "log1.log"),
	}
	require.True(t, acc.HasPoint("filestat", tags1, "size_bytes", int64(0)))
	require.True(t, acc.HasPoint("filestat", tags1, "exists", int64(1)))
	require.True(t, acc.HasInt64Field("filestat", "modification_time"))
}

func TestNoModificationTime(t *testing.T) {
	fs := newFileStat()
	fs.Log = testutil.Logger{}
	fs.Files = []string{
		filepath.Join(testdataDir, "non_existent_file"),
	}

	acc := testutil.Accumulator{}
	require.NoError(t, acc.GatherError(fs.Gather))

	tags1 := map[string]string{
		"file": filepath.Join(testdataDir, "non_existent_file"),
	}
	require.True(t, acc.HasPoint("filestat", tags1, "exists", int64(0)))
	require.False(t, acc.HasInt64Field("filestat", "modification_time"))
}

func TestAddChecksums(t *testing.T) {
	tests := []struct {
		name     string
		md5      bool
		sha256   bool
		expected map[string]any
	}{
		{name: "no checksums", expected: map[string]any{}},
		{name: "md5 only", md5: true, expected: map[string]any{"md5_sum": testFileMD5}},
		{name: "sha256 only", sha256: true, expected: map[string]any{"sha256_sum": testFileSHA256}},
		{
			name:     "both checksums",
			md5:      true,
			sha256:   true,
			expected: map[string]any{"md5_sum": testFileMD5, "sha256_sum": testFileSHA256},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fs := newFileStat()
			fs.Md5 = tt.md5
			fs.Sha256 = tt.sha256

			fields := make(map[string]any)
			require.NoError(t, fs.addChecksums(filepath.Join(testdataDir, "test.conf"), fields))
			require.Equal(t, tt.expected, fields)
		})
	}

	t.Run("missing file", func(t *testing.T) {
		fs := newFileStat()
		fs.Md5 = true
		fs.Sha256 = true
		missing := filepath.Join(t.TempDir(), "missing")
		require.ErrorIs(t, fs.addChecksums(missing, make(map[string]any)), os.ErrNotExist)
	})
}

func getTestdataDir() string {
	dir, err := os.Getwd()
	if err != nil {
		// if we cannot even establish the test directory, further progress is meaningless
		panic(err)
	}

	return filepath.Join(dir, "testdata")
}
