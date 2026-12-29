//go:build linux

package journald

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/testutil"
)

const helperEnv = "TELEGRAF_JOURNALD_HELPER"

func TestMain(m *testing.M) {
	if os.Getenv(helperEnv) == "1" {
		os.Exit(runHelper())
	}
	os.Exit(m.Run())
}

func runHelper() int {
	args := os.Args[1:]
	if path := os.Getenv("TELEGRAF_JOURNALD_HELPER_ARGS"); path != "" {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			fmt.Fprintf(os.Stderr, "recording args failed: %v\n", err)
			return 1
		}
		fmt.Fprintln(f, strings.Join(args, " "))
		_ = f.Close()
	}

	if slices.Contains(args, "--version") {
		fmt.Println("systemd 255 ( Telegraf journald test helper)")
		return 0
	}

	if path := os.Getenv("TELEGRAF_JOURNALD_HELPER_ENTRIES"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "reading entries failed: %v\n", err)
			return 1
		}
		if _, err := os.Stdout.Write(data); err != nil {
			return 1
		}
	}

	if slices.Contains(args, "--follow") {
		// Block until the plugin cancels the subprocess.
		select {}
	}
	return 0
}

func TestParseEntryMapsSyslogSchema(t *testing.T) {
	line := []byte(`{` +
		`"__CURSOR":"s=abc;i=1",` +
		`"__REALTIME_TIMESTAMP":"1700000000123456",` +
		`"MESSAGE":"service started",` +
		`"PRIORITY":"6",` +
		`"SYSLOG_FACILITY":"3",` +
		`"SYSLOG_IDENTIFIER":"nginx",` +
		`"_HOSTNAME":"web1",` +
		`"_SYSTEMD_UNIT":"nginx.service",` +
		`"_PID":"4242",` +
		`"_UID":"33",` +
		`"_GID":"33"` +
		`}`)

	m, cursor, err := parseEntry(line)
	require.NoError(t, err)
	require.Equal(t, "s=abc;i=1", cursor)
	require.Equal(t, "journald", m.Name())
	require.Equal(t, "web1", m.Tags()["hostname"])
	require.Equal(t, "nginx.service", m.Tags()["unit"])
	require.Equal(t, "nginx", m.Tags()["appname"])
	require.Equal(t, "info", m.Tags()["severity"])
	require.Equal(t, "daemon", m.Tags()["facility"])
	require.Equal(t, "service started", m.Fields()["message"])
	require.Equal(t, int64(6), m.Fields()["severity_code"])
	require.Equal(t, int64(3), m.Fields()["facility_code"])
	require.Equal(t, int64(4242), m.Fields()["pid"])
	require.Equal(t, int64(33), m.Fields()["uid"])
	require.Equal(t, int64(33), m.Fields()["gid"])
	require.Equal(t, int64(1700000000123456000), m.Fields()["timestamp"])
	require.Equal(t, time.Unix(0, 1700000000123456000).UTC(), m.Time().UTC())
}

func TestParseEntryBinaryMessage(t *testing.T) {
	line := []byte(`{"__CURSOR":"s=abc;i=2","MESSAGE":[104,105],"PRIORITY":"4"}`)
	m, _, err := parseEntry(line)
	require.NoError(t, err)
	require.Equal(t, "hi", m.Fields()["message"])
	require.Equal(t, "warning", m.Tags()["severity"])
}

func TestFollowArgsIncludeFiltersAndCursor(t *testing.T) {
	plugin := &Journald{
		Seek:      "beginning",
		Units:     []string{"nginx.service", "ssh.service"},
		UserUnits: []string{"dbus.service"},
		Priority:  "info",
		Matches:   []string{"_UID=1000"},
	}
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.SetState("s=saved;i=9"))

	args := plugin.followArgs()
	require.Equal(t, []string{
		"--output=json",
		"--follow",
		"--no-pager",
		"--after-cursor=s=saved;i=9",
		"--unit=nginx.service",
		"--unit=ssh.service",
		"--user-unit=dbus.service",
		"--priority=info",
		"_UID=1000",
	}, args)
}

func TestFollowArgsSeekEndWithoutCursor(t *testing.T) {
	plugin := &Journald{}
	require.NoError(t, plugin.Init())
	require.Equal(t, []string{
		"--output=json",
		"--follow",
		"--no-pager",
		"--lines=0",
	}, plugin.followArgs())
}

func TestStartMissingBinaryReturnsStartupError(t *testing.T) {
	plugin := &Journald{
		Path: filepath.Join(t.TempDir(), "missing-journalctl"),
		Log:  testutil.Logger{},
	}
	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	err := plugin.Start(&acc)
	require.Error(t, err)

	var serr *internal.StartupError
	require.ErrorAs(t, err, &serr)
}

func TestCursorAdvancesOnlyAfterDelivery(t *testing.T) {
	helper := helperBinary(t)
	entries := filepath.Join(t.TempDir(), "entries.jsonl")
	content := strings.Join([]string{
		`{"__CURSOR":"s=1;i=1","__REALTIME_TIMESTAMP":"1700000000000001",` +
			`"MESSAGE":"one","PRIORITY":"6","SYSLOG_IDENTIFIER":"app",` +
			`"_HOSTNAME":"h1","_SYSTEMD_UNIT":"app.service"}`,
		`{"__CURSOR":"s=1;i=2","__REALTIME_TIMESTAMP":"1700000000000002",` +
			`"MESSAGE":"two","PRIORITY":"3","SYSLOG_IDENTIFIER":"app",` +
			`"_HOSTNAME":"h1","_SYSTEMD_UNIT":"app.service"}`,
		"",
	}, "\n")
	require.NoError(t, os.WriteFile(entries, []byte(content), 0o600))

	t.Setenv(helperEnv, "1")
	t.Setenv("TELEGRAF_JOURNALD_HELPER_ENTRIES", entries)

	plugin := &Journald{
		Path:                   helper,
		MaxUndeliveredMessages: 10,
		Log:                    testutil.Logger{},
	}
	require.NoError(t, plugin.Init())

	var acc testutil.Accumulator
	require.NoError(t, plugin.Start(&acc))
	defer plugin.Stop()

	require.Eventually(t, func() bool {
		return acc.NMetrics() >= 2
	}, 5*time.Second, 20*time.Millisecond)

	require.Empty(t, plugin.GetState())

	metrics := acc.GetTelegrafMetrics()
	require.Len(t, metrics, 2)
	metrics[0].Accept()

	require.Eventually(t, func() bool {
		state, _ := plugin.GetState().(string)
		return state == "s=1;i=1"
	}, 5*time.Second, 20*time.Millisecond)

	metrics[1].Accept()
	require.Eventually(t, func() bool {
		state, _ := plugin.GetState().(string)
		return state == "s=1;i=2"
	}, 5*time.Second, 20*time.Millisecond)

	require.Equal(t, "one", metrics[0].Fields()["message"])
	require.Equal(t, "app", metrics[0].Tags()["appname"])
	require.Equal(t, "info", metrics[0].Tags()["severity"])
	require.Equal(t, "err", metrics[1].Tags()["severity"])
}

func TestResumeUsesAfterCursor(t *testing.T) {
	helper := helperBinary(t)
	argsFile := filepath.Join(t.TempDir(), "args.txt")
	entries := filepath.Join(t.TempDir(), "entries.jsonl")
	require.NoError(t, os.WriteFile(entries, []byte(
		`{"__CURSOR":"s=2;i=1","MESSAGE":"resumed","PRIORITY":"6"}`+"\n",
	), 0o600))

	t.Setenv(helperEnv, "1")
	t.Setenv("TELEGRAF_JOURNALD_HELPER_ARGS", argsFile)
	t.Setenv("TELEGRAF_JOURNALD_HELPER_ENTRIES", entries)

	plugin := &Journald{
		Path: helper,
		Log:  testutil.Logger{},
	}
	require.NoError(t, plugin.Init())
	require.NoError(t, plugin.SetState("s=prev;i=7"))

	var acc testutil.Accumulator
	require.NoError(t, plugin.Start(&acc))
	defer plugin.Stop()

	require.Eventually(t, func() bool {
		return acc.NMetrics() >= 1
	}, 5*time.Second, 20*time.Millisecond)

	data, err := os.ReadFile(argsFile)
	require.NoError(t, err)
	require.Contains(t, string(data), "--after-cursor=s=prev;i=7")
	require.Contains(t, string(data), "--output=json")
	require.Contains(t, string(data), "--follow")

	for _, m := range acc.GetTelegrafMetrics() {
		m.Accept()
	}
}

func helperBinary(t *testing.T) string {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	resolved, err := exec.LookPath(exe)
	require.NoError(t, err)
	return resolved
}
