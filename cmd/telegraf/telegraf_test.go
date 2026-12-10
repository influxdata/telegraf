//go:build linux

package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
)

func TestGetConfigFiles(t *testing.T) {
	// Drop privileges as user root as root can access any file despite
	// restricted permissions
	if os.Geteuid() == 0 {
		if runtime.GOOS != "linux" {
			t.Skip("Dropping privileges is only supported on Linux")
		}
		u, err := user.Lookup("nobody")
		if u == nil || err != nil {
			t.Skip("Skipping as user 'nobody' is not known!")
		}
		uid, err := strconv.Atoi(u.Uid)
		require.NoError(t, err)
		require.NoError(t, syscall.Setfsuid(uid))
		defer func() {
			//nolint:errcheck // We cannot do anything if this call fails
			syscall.Setfsuid(0)
		}()
	}

	// Create a test case where we create a temporary configuration file
	// structure with one directory having insufficient permissions.
	root := t.TempDir()

	// Top-level configuration file containing a minimal agent section
	content := `
[agent]
  interval = "10s"
`
	require.NoError(t, os.WriteFile(filepath.Join(root, "telegraf.conf"), []byte(content), 0600))

	// Create a configuration directory containing two files
	require.NoError(t, os.Mkdir(filepath.Join(root, "telegraf.d"), 0700))
	content = `
[[inputs.cpu]]
`
	require.NoError(t, os.WriteFile(filepath.Join(root, "telegraf.d", "inputs.conf"), []byte(content), 0600))
	content = `
[[outputs.discard]]
`
	require.NoError(t, os.WriteFile(filepath.Join(root, "telegraf.d", "outputs.conf"), []byte(content), 0600))

	// Setup Telegraf
	agent := &Telegraf{
		config:    []string{filepath.Join(root, "telegraf.conf")},
		configDir: []string{filepath.Join(root, "telegraf.d")},
	}

	// Fill the configuration files and check the result
	expected := []string{
		filepath.Join(root, "telegraf.conf"),
		filepath.Join(root, "telegraf.d", "inputs.conf"),
		filepath.Join(root, "telegraf.d", "outputs.conf"),
	}
	actual, watch, err := agent.getConfigFiles()
	require.NoError(t, err)
	require.ElementsMatch(t, expected, actual)
	require.ElementsMatch(t, append(expected, filepath.Join(root, "telegraf.d")), watch)
}

func TestLoadConfigurationsPermissions(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("Dropping privileges is only supported on Linux")
	}

	tests := []struct {
		name        string
		permissions map[string]os.FileMode
		expected    []string
		expectedErr string
	}{
		{
			name: "agent -w----",
			permissions: map[string]os.FileMode{
				"telegraf.conf": 0200,
			},
			expectedErr: "telegraf.conf: permission denied",
		},
		{
			name: "inputs -w----",
			permissions: map[string]os.FileMode{
				filepath.Join("telegraf.d", "inputs.conf"): 0200,
			},
			expectedErr: "inputs.conf: permission denied",
		},
		{
			name: "outputs -w----",
			permissions: map[string]os.FileMode{
				filepath.Join("telegraf.d", "outputs.conf"): 0200,
			},
			expectedErr: "outputs.conf: permission denied",
		},
		{
			name: "telegraf.d  -w----",
			permissions: map[string]os.FileMode{
				"telegraf.d": 0200,
			},
			expectedErr: "telegraf.d: permission denied",
		},
		{
			name: "telegraf.d  -wx---",
			permissions: map[string]os.FileMode{
				"telegraf.d": 0300,
			},
			expectedErr: "telegraf.d: permission denied",
		},
		{
			name: "telegraf.d  rw----",
			permissions: map[string]os.FileMode{
				"telegraf.d": 0400,
			},
			expected: []string{
				"telegraf.conf",
			},
		},
		{
			name: "telegraf.d rwx---",
			permissions: map[string]os.FileMode{
				"telegraf.d": 0700,
			},
			expected: []string{
				"telegraf.conf",
				filepath.Join("telegraf.d", "inputs.conf"),
				filepath.Join("telegraf.d", "outputs.conf"),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Drop privileges as user root as root can access any file despite
			// restricted permissions
			if os.Geteuid() == 0 {
				u, err := user.Lookup("nobody")
				if u == nil || err != nil {
					t.Skip("Skipping as user 'nobody' is not known!")
				}
				uid, err := strconv.Atoi(u.Uid)
				require.NoError(t, err)
				require.NoError(t, syscall.Setfsuid(uid))
				defer func() {
					//nolint:errcheck // We cannot do anything if this call fails
					syscall.Setfsuid(0)
				}()
			}

			// Create a test case where we create a temporary configuration file
			// structure with one directory having insufficient permissions.
			root := t.TempDir()

			// Top-level configuration file containing a minimal agent section
			content := `
[agent]
  interval = "10s"
`
			require.NoError(t, os.WriteFile(filepath.Join(root, "telegraf.conf"), []byte(content), 0600))

			// Create a configuration directory containing two files
			require.NoError(t, os.Mkdir(filepath.Join(root, "telegraf.d"), 0700))
			content = `
[[inputs.cpu]]
`
			require.NoError(t, os.WriteFile(filepath.Join(root, "telegraf.d", "inputs.conf"), []byte(content), 0600))
			content = `
[[outputs.discard]]
`
			require.NoError(t, os.WriteFile(filepath.Join(root, "telegraf.d", "outputs.conf"), []byte(content), 0600))

			// Apply the permissions
			for entry, perm := range tt.permissions {
				require.NoError(t, os.Chmod(filepath.Join(root, entry), perm))
			}
			// Make sure we can delete the directory
			defer func() {
				//nolint:gosec // It's okay to set permissions to rwx------ for the temporary dir
				require.NoError(t, os.Chmod(filepath.Join(root, "telegraf.d"), 0700))
			}()

			// Define a version to prevent Telegraf startup failure
			savedVersion := internal.Version
			internal.Version = "0.0.0"
			defer func() {
				internal.Version = savedVersion
			}()

			// Setup Telegraf
			agent := &Telegraf{
				config:    []string{filepath.Join(root, "telegraf.conf")},
				configDir: []string{filepath.Join(root, "telegraf.d")},
			}

			// Fill the configuration files and check the resulting error
			_, err := agent.loadConfiguration()
			if tt.expectedErr != "" {
				require.ErrorContains(t, err, tt.expectedErr)
			} else {
				require.NoError(t, err)
				expectedFiles := make([]string, 0, len(tt.expected))
				for _, p := range tt.expected {
					expectedFiles = append(expectedFiles, filepath.Join(root, p))
				}
				expectedFiles = append(expectedFiles, filepath.Join(root, "telegraf.d"))
				require.ElementsMatch(t, expectedFiles, agent.configsToWatch)
			}
		})
	}
}

func TestGetConfigFilesDefaults(t *testing.T) {
	tests := []struct {
		name        string
		file        bool
		dirMode     os.FileMode
		remote      string
		nonRoot     bool
		envVar      bool
		expected    []string
		expectedErr string
	}{
		{
			name:    "file and directory",
			file:    true,
			dirMode: 0700,
			expected: []string{
				"telegraf.conf",
				filepath.Join("telegraf.d", "inputs.conf"),
				filepath.Join("telegraf.d", "outputs.conf"),
			},
		},
		{
			name:     "file only",
			file:     true,
			expected: []string{"telegraf.conf"},
		},
		{
			name:    "directory only",
			dirMode: 0700,
			expected: []string{
				filepath.Join("telegraf.d", "inputs.conf"),
				filepath.Join("telegraf.d", "outputs.conf"),
			},
		},
		{
			name:     "unreadable directory",
			file:     true,
			dirMode:  0200,
			nonRoot:  true,
			expected: []string{"telegraf.conf"},
		},
		{
			name:        "unreadable directory without file",
			dirMode:     0200,
			nonRoot:     true,
			expectedErr: "no configuration files found",
		},
		{
			name:        "nothing found",
			expectedErr: "no configuration files found",
		},
		{
			name:    "environment variable in locations",
			file:    true,
			dirMode: 0700,
			envVar:  true,
			expected: []string{
				"telegraf.conf",
				filepath.Join("telegraf.d", "inputs.conf"),
				filepath.Join("telegraf.d", "outputs.conf"),
			},
		},
		{
			name:     "remote",
			remote:   "http://localhost/telegraf.conf",
			expected: []string{"http://localhost/telegraf.conf"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.nonRoot && os.Geteuid() == 0 {
				t.Skip("Skipping as root can access any file despite restricted permissions")
			}

			root := t.TempDir()
			fn, dir := filepath.Join(root, "telegraf.conf"), filepath.Join(root, "telegraf.d")
			if tt.file {
				require.NoError(t, os.WriteFile(fn, []byte("[agent]\n"), 0600))
			}
			if tt.dirMode != 0 {
				require.NoError(t, os.Mkdir(dir, 0700))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "inputs.conf"), []byte("[[inputs.cpu]]\n"), 0600))
				require.NoError(t, os.WriteFile(filepath.Join(dir, "outputs.conf"), []byte("[[outputs.discard]]\n"), 0600))
				require.NoError(t, os.Chmod(dir, tt.dirMode))
				defer func() {
					//nolint:gosec // It's okay to set permissions to rwx------ for the temporary dir
					require.NoError(t, os.Chmod(dir, 0700))
				}()
			}

			// Point the default locations to the test directory, optionally
			// using an environment variable as done for Windows
			defaultFile, defaultDir := fn, dir
			if tt.envVar {
				t.Setenv("TELEGRAF_TEST_DEFAULT_ROOT", root)
				defaultFile = filepath.Join("${TELEGRAF_TEST_DEFAULT_ROOT}", "telegraf.conf")
				defaultDir = filepath.Join("${TELEGRAF_TEST_DEFAULT_ROOT}", "telegraf.d")
			}
			setDefaultConfigLocations(t, defaultFile, defaultDir)
			if tt.remote != "" {
				t.Setenv("TELEGRAF_CONFIG_PATH", tt.remote)
			}

			agent := &Telegraf{}
			actual, watch, err := agent.getConfigFiles()
			if tt.expectedErr != "" {
				require.ErrorContains(t, err, tt.expectedErr)
				return
			}
			require.NoError(t, err)

			expected := make([]string, 0, len(tt.expected))
			for _, e := range tt.expected {
				if tt.remote != "" {
					expected = append(expected, e)
				} else {
					expected = append(expected, filepath.Join(root, e))
				}
			}
			require.ElementsMatch(t, expected, actual)

			// All configurations plus the existing default directory must be
			// watched
			expectedWatch := expected
			if tt.dirMode != 0 && tt.remote == "" {
				expectedWatch = append(expectedWatch, dir)
			}
			require.ElementsMatch(t, expectedWatch, watch)
		})
	}
}

func TestGetConfigFilesExplicitSkipsDefaults(t *testing.T) {
	// Provide valid default locations which must never be used if the user
	// explicitly specifies configurations
	defaults := t.TempDir()
	defaultFile := filepath.Join(defaults, "telegraf.conf")
	require.NoError(t, os.WriteFile(defaultFile, []byte("[agent]\n"), 0600))
	setDefaultConfigLocations(t, defaultFile, defaults)

	root := t.TempDir()
	fn := filepath.Join(root, "explicit.conf")
	require.NoError(t, os.WriteFile(fn, []byte("[agent]\n"), 0600))
	emptyDir := filepath.Join(root, "empty")
	require.NoError(t, os.Mkdir(emptyDir, 0700))

	tests := []struct {
		name        string
		config      []string
		configDir   []string
		expected    []string
		expectedErr string
	}{
		{
			name:     "config file",
			config:   []string{fn},
			expected: []string{fn},
		},
		{
			name:        "empty directory",
			configDir:   []string{emptyDir},
			expectedErr: "no configuration files found",
		},
		{
			name:        "missing directory",
			configDir:   []string{filepath.Join(root, "missing")},
			expectedErr: "reading config directory failed",
		},
		{
			name:      "config file and empty directory",
			config:    []string{fn},
			configDir: []string{emptyDir},
			expected:  []string{fn},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent := &Telegraf{
				GlobalFlags: GlobalFlags{
					config:    tt.config,
					configDir: tt.configDir,
				},
			}
			actual, watch, err := agent.getConfigFiles()
			if tt.expectedErr != "" {
				require.ErrorContains(t, err, tt.expectedErr)
				return
			}
			require.NoError(t, err)
			require.ElementsMatch(t, tt.expected, actual)
			require.ElementsMatch(t, slices.Concat(tt.expected, tt.configDir), watch)
		})
	}
}

func TestGetConfigFilesEnvironmentAndHome(t *testing.T) {
	// Provide valid default locations which must not be used if either the
	// environment variable or the home directory file is present
	defaults := t.TempDir()
	defaultFile := filepath.Join(defaults, "telegraf.conf")
	require.NoError(t, os.WriteFile(defaultFile, []byte("[agent]\n"), 0600))
	setDefaultConfigLocations(t, defaultFile, defaults)

	home := t.TempDir()
	t.Setenv("HOME", home)

	// Environment variable takes precedence over the home directory
	homeFile := filepath.Join(home, ".telegraf", "telegraf.conf")
	require.NoError(t, os.Mkdir(filepath.Join(home, ".telegraf"), 0700))
	require.NoError(t, os.WriteFile(homeFile, []byte("[agent]\n"), 0600))

	envFile := filepath.Join(t.TempDir(), "env.conf")
	require.NoError(t, os.WriteFile(envFile, []byte("[agent]\n"), 0600))
	t.Setenv("TELEGRAF_CONFIG_PATH", envFile)

	agent := &Telegraf{}
	actual, watch, err := agent.getConfigFiles()
	require.NoError(t, err)
	require.Equal(t, []string{envFile}, actual)
	require.Equal(t, []string{envFile}, watch)

	// Without the environment variable the home directory file is used
	t.Setenv("TELEGRAF_CONFIG_PATH", "")
	actual, watch, err = agent.getConfigFiles()
	require.NoError(t, err)
	require.Equal(t, []string{homeFile}, actual)
	require.Equal(t, []string{homeFile}, watch)
}

func TestCommandConfigCheckUsesConfigFlag(t *testing.T) {
	// Point the default locations to a broken configuration which must not
	// be used if a configuration is explicitly given
	broken := filepath.Join(t.TempDir(), "broken.conf")
	require.NoError(t, os.WriteFile(broken, []byte("[[inputs.does_not_exist]]\n"), 0600))
	setDefaultConfigLocations(t, broken, "")

	// Define a version to prevent Telegraf startup failure
	savedVersion := internal.Version
	internal.Version = "0.0.0"
	defer func() {
		internal.Version = savedVersion
	}()

	root := t.TempDir()
	valid := filepath.Join(root, "valid.conf")
	require.NoError(t, os.WriteFile(valid, []byte("[agent]\n  interval = \"10s\"\n"), 0600))

	// A valid explicit configuration must succeed
	args := []string{os.Args[0], "config", "check", "--config", valid}
	buf := new(bytes.Buffer)
	require.NoError(t, runApp(args, buf, NewMockServer(), NewMockConfig(buf), NewMockTelegraf()))

	// A missing explicit configuration must fail mentioning that file
	missing := filepath.Join(root, "missing.conf")
	args = []string{os.Args[0], "config", "check", "--config", missing}
	err := runApp(args, buf, NewMockServer(), NewMockConfig(buf), NewMockTelegraf())
	require.ErrorContains(t, err, missing)
}

func TestCommandConfigMigrateUsesConfigFlag(t *testing.T) {
	// Point the default locations to a configuration which must not be used
	// if a configuration is explicitly given
	defaultFile := filepath.Join(t.TempDir(), "default.conf")
	require.NoError(t, os.WriteFile(defaultFile, []byte("[agent]\n"), 0600))
	setDefaultConfigLocations(t, defaultFile, "")

	missing := filepath.Join(t.TempDir(), "missing.conf")
	args := []string{os.Args[0], "config", "migrate", "--config", missing}
	buf := new(bytes.Buffer)
	err := runApp(args, buf, NewMockServer(), NewMockConfig(buf), NewMockTelegraf())
	if err != nil && strings.Contains(err.Error(), "no migrations available") {
		t.Skip("Skipping as no migrations are available in this build")
	}
	require.ErrorContains(t, err, missing)
}

func TestGetDefaultConfigPathFromEnvURL(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		if _, err := w.Write([]byte("[agent]\ndebug = true")); err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			t.Error(err)
			return
		}
	}))
	defer ts.Close()

	// Define a version to prevent Telegraf startup failure
	savedVersion := internal.Version
	internal.Version = "0.0.0"
	defer func() {
		internal.Version = savedVersion
	}()

	app := &Telegraf{}
	t.Setenv("TELEGRAF_CONFIG_PATH", ts.URL)
	locations, watch, err := app.getConfigFiles()
	require.NoError(t, err)
	require.ElementsMatch(t, []string{ts.URL}, locations)
	require.ElementsMatch(t, []string{ts.URL}, watch)

	c := config.NewConfig()
	require.NoError(t, c.LoadConfig(locations[0]))
}

// setDefaultConfigLocations overrides the default configuration locations for
// the duration of the test. The environment variable and home directory are
// isolated to make sure the given locations are used.
func setDefaultConfigLocations(t *testing.T, file, dir string) {
	t.Helper()

	t.Setenv("TELEGRAF_CONFIG_PATH", "")
	t.Setenv("HOME", t.TempDir())

	savedFile, savedDir := defaultConfigFileLocation, defaultConfigDirLocation
	defaultConfigFileLocation, defaultConfigDirLocation = file, dir
	t.Cleanup(func() {
		defaultConfigFileLocation, defaultConfigDirLocation = savedFile, savedDir
	})
}
