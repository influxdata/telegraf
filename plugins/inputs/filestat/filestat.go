//go:generate ../../../tools/readme_config_includer/generator
package filestat

import (
	"crypto/md5" //nolint:gosec // G501: Blocklisted import crypto/md5: weak cryptographic primitive - md5 hash is what is desired in this case
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"hash"
	"io"
	"os"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/internal/globpath"
	"github.com/influxdata/telegraf/plugins/inputs"
)

//go:embed sample.conf
var sampleConfig string

type FileStat struct {
	Md5    bool     `toml:"md5"`
	Sha256 bool     `toml:"sha256"`
	Files  []string `toml:"files"`

	Log telegraf.Logger `toml:"-"`

	// maps full file paths to globmatch obj
	globs map[string]*globpath.GlobPath

	// files that were missing - we only log the first time it's not found.
	missingFiles map[string]bool
	// files that had an error in Stat - we only log the first error.
	filesWithErrors map[string]bool
}

func (*FileStat) SampleConfig() string {
	return sampleConfig
}

func (f *FileStat) Gather(acc telegraf.Accumulator) error {
	var err error

	for _, filepath := range f.Files {
		// Get the compiled glob object for this filepath
		g, ok := f.globs[filepath]
		if !ok {
			if g, err = globpath.Compile(filepath); err != nil {
				acc.AddError(err)
				continue
			}
			f.globs[filepath] = g
		}

		files := g.Match()
		if len(files) == 0 {
			acc.AddFields("filestat",
				map[string]any{
					"exists": int64(0),
				},
				map[string]string{
					"file": filepath,
				})
			continue
		}

		for _, fileName := range files {
			tags := map[string]string{
				"file": fileName,
			}
			fields := map[string]any{
				"exists": int64(1),
			}
			fileInfo, err := os.Stat(fileName)
			if os.IsNotExist(err) {
				fields["exists"] = int64(0)
				acc.AddFields("filestat", fields, tags)
				if !f.missingFiles[fileName] {
					f.Log.Warnf("File %q not found", fileName)
					f.missingFiles[fileName] = true
				}
				continue
			}
			f.missingFiles[fileName] = false

			if fileInfo == nil {
				if !f.filesWithErrors[fileName] {
					f.filesWithErrors[fileName] = true
					f.Log.Errorf("Unable to get info for file %q: %v",
						fileName, err)
				}
			} else {
				f.filesWithErrors[fileName] = false
				fields["size_bytes"] = fileInfo.Size()
				fields["modification_time"] = fileInfo.ModTime().UnixNano()
			}

			if f.Md5 || f.Sha256 {
				if err := f.addChecksums(fileName, fields); err != nil {
					acc.AddError(err)
				}
			}

			acc.AddFields("filestat", fields, tags)
		}
	}

	return nil
}

// Read given file and calculate enabled checksums in a single pass.
func (f *FileStat) addChecksums(file string, fields map[string]any) error {
	if !f.Md5 && !f.Sha256 {
		return nil
	}

	of, err := os.Open(file)
	if err != nil {
		return err
	}
	defer of.Close()

	var md5Hash, sha256Hash hash.Hash
	writers := make([]io.Writer, 0, 2)
	if f.Md5 {
		//nolint:gosec // G401: Use of weak cryptographic primitive - md5 hash is what is desired in this case
		md5Hash = md5.New()
		writers = append(writers, md5Hash)
	}
	if f.Sha256 {
		sha256Hash = sha256.New()
		writers = append(writers, sha256Hash)
	}

	if _, err := io.Copy(io.MultiWriter(writers...), of); err != nil {
		return err
	}

	if md5Hash != nil {
		fields["md5_sum"] = hex.EncodeToString(md5Hash.Sum(nil))
	}
	if sha256Hash != nil {
		fields["sha256_sum"] = hex.EncodeToString(sha256Hash.Sum(nil))
	}

	return nil
}

func newFileStat() *FileStat {
	return &FileStat{
		globs:           make(map[string]*globpath.GlobPath),
		missingFiles:    make(map[string]bool),
		filesWithErrors: make(map[string]bool),
	}
}

func init() {
	inputs.Add("filestat", func() telegraf.Input {
		return newFileStat()
	})
}
