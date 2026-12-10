package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestConfigWatcherClassification(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "telegraf.conf")
	require.NoError(t, os.WriteFile(file, []byte("[agent]\n"), 0o600))
	missing := filepath.Join(dir, "missing.conf")
	remote := "http://localhost:8086/api/v2/telegrafs/0000000000000000"

	configs := []string{file, dir, remote, missing}

	// With file system watching enabled all configurations are classified
	w := newConfigWatcher(&watcherConfig{mode: "inotify"}, configs, make(chan os.Signal, 1))
	require.Equal(t, []string{file}, w.files)
	require.Equal(t, []string{dir}, w.directories)
	require.Equal(t, []string{remote}, w.remotes)

	// With file system watching disabled only remote configurations are kept
	w = newConfigWatcher(&watcherConfig{}, configs, make(chan os.Signal, 1))
	require.Empty(t, w.files)
	require.Empty(t, w.directories)
	require.Equal(t, []string{remote}, w.remotes)
}

func TestConfigWatcherRemoteModified(t *testing.T) {
	var calls atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Change the modification time after the first request
		if calls.Add(1) == 1 {
			w.Header().Set("Last-Modified", "Mon, 07 Dec 2026 10:00:00 GMT")
		} else {
			w.Header().Set("Last-Modified", "Tue, 08 Dec 2026 10:00:00 GMT")
		}
	}))
	defer ts.Close()

	signals := make(chan os.Signal, 1)
	w := newConfigWatcher(&watcherConfig{remoteInterval: 10 * time.Millisecond}, []string{ts.URL}, signals)

	done := make(chan struct{})
	go func() {
		w.watchRemote(t.Context(), w.remotes)
		close(done)
	}()

	select {
	case sig := <-signals:
		require.Equal(t, syscall.SIGHUP, sig)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "no reload signal received")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "watcher did not stop after triggering a reload")
	}
}

func TestConfigWatcherRemoteErrorRetries(t *testing.T) {
	var calls atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Fail the second request without a header and change the modification time afterwards
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Last-Modified", "Mon, 07 Dec 2026 10:00:00 GMT")
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			w.Header().Set("Last-Modified", "Tue, 08 Dec 2026 10:00:00 GMT")
		}
	}))
	defer ts.Close()

	signals := make(chan os.Signal, 1)
	w := newConfigWatcher(&watcherConfig{remoteInterval: 10 * time.Millisecond}, []string{ts.URL}, signals)

	done := make(chan struct{})
	go func() {
		w.watchRemote(t.Context(), w.remotes)
		close(done)
	}()

	select {
	case sig := <-signals:
		require.Equal(t, syscall.SIGHUP, sig)
	case <-time.After(5 * time.Second):
		require.FailNow(t, "no reload signal received")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "watcher did not stop after triggering a reload")
	}
	require.Equal(t, int64(3), calls.Load())
}

func TestConfigWatcherRemoteMissingHeaderStops(t *testing.T) {
	var calls atomic.Int64
	ts := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		calls.Add(1)
	}))
	defer ts.Close()

	signals := make(chan os.Signal, 1)
	w := newConfigWatcher(&watcherConfig{remoteInterval: 10 * time.Millisecond}, []string{ts.URL}, signals)

	done := make(chan struct{})
	go func() {
		w.watchRemote(t.Context(), w.remotes)
		close(done)
	}()

	// The watcher must give up on the URL and, as no other URL is left, stop
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "watcher did not stop")
	}
	require.Equal(t, int64(1), calls.Load())
	require.Empty(t, signals)
}

func TestConfigWatcherRemoteKeepsSignals(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Last-Modified", "Mon, 07 Dec 2026 10:00:00 GMT")
	}))
	defer ts.Close()

	signals := make(chan os.Signal, 1)
	w := newConfigWatcher(&watcherConfig{remoteInterval: 10 * time.Millisecond}, []string{ts.URL}, signals)

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		w.watchRemote(ctx, w.remotes)
		close(done)
	}()

	// A signal destined for the main loop must not be consumed by the watcher
	signals <- syscall.SIGTERM
	require.Never(t, func() bool { return len(signals) != 1 }, 500*time.Millisecond, 100*time.Millisecond)
	require.Equal(t, syscall.SIGTERM, <-signals)

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "watcher did not stop on context cancellation")
	}
}
