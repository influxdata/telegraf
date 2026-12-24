package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/influxdata/tail/watch"
	"gopkg.in/tomb.v1"

	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
)

type watcherConfig struct {
	// mode selects the local watch mechanism, either "poll" or "inotify";
	// an empty mode disables watching local configurations.
	mode string
	// pollInterval is the polling interval in "poll" mode, zero uses the
	// default interval.
	pollInterval time.Duration
	// debounceInterval delays reloads until no more changes occurred for the
	// given duration, zero triggers reloads immediately.
	debounceInterval time.Duration
	// remoteInterval is the interval for checking remote configurations for
	// changes, zero disables watching remote configurations.
	remoteInterval time.Duration
}

// watcher monitors local configuration files and directories as well
// as remote configuration URLs and requests a reload by sending SIGHUP to
// the signals channel whenever a change is detected.
type watcher struct {
	files       []string
	directories []string
	remotes     []string
	signals     chan os.Signal
	*watcherConfig
}

func newConfigWatcher(cfg *watcherConfig, configurations []string, signals chan os.Signal) *watcher {
	// Construct the watcher
	w := &watcher{
		signals:       signals,
		watcherConfig: cfg,
	}

	// Determine configuration type
	for _, c := range configurations {
		if isURL(c) {
			w.remotes = append(w.remotes, c)
			continue
		}

		// If filesystem watching is disabled, we don't need to touch the FS
		if w.mode == "" {
			continue
		}

		fi, err := os.Stat(c)
		if err != nil {
			log.Printf("W! Cannot watch %q: %s", c, err)
			continue
		}

		if fi.IsDir() {
			w.directories = append(w.directories, c)
		} else {
			w.files = append(w.files, c)
		}
	}

	return w
}

// start launches the watchers for the given configuration files and
// directories in the background. The watchers stop when ctx is cancelled.
func (w *watcher) start(ctx context.Context) {
	if w.mode != "" {
		for _, f := range w.files {
			go w.watchLocal(ctx, f)
		}
		for _, d := range w.directories {
			go w.watchLocal(ctx, d)
		}
	}

	if w.remoteInterval > 0 && len(w.remotes) > 0 {
		go w.watchRemote(ctx, w.remotes)
	}
}

func (w *watcher) watchLocal(ctx context.Context, path string) {
	var mytomb tomb.Tomb
	var fw watch.FileWatcher
	if w.mode == "poll" {
		if w.pollInterval > 0 {
			fw = watch.NewPollingFileWatcherWithDuration(path, w.pollInterval)
		} else {
			fw = watch.NewPollingFileWatcher(path)
		}
	} else {
		fw = watch.NewInotifyFileWatcher(path)
	}
	changes, err := fw.ChangeEvents(&mytomb, 0)
	if err != nil {
		log.Printf("E! Error watching config file/directory %q: %s", path, err)
		return
	}
	log.Printf("I! Config watcher started for %s", path)

	// Setup debounce timer
	var reloadTimer *time.Timer
	var reloadPending bool

	if w.debounceInterval > 0 {
		reloadTimer = time.NewTimer(w.debounceInterval)
		if !reloadTimer.Stop() {
			<-reloadTimer.C // Drain if already fired
		}
	}

	// Update resetTimer function:
	resetTimer := func(reason string) {
		log.Printf("%s", reason)

		if w.debounceInterval == 0 {
			// No debouncing - trigger immediately
			select {
			case w.signals <- syscall.SIGHUP:
			case <-ctx.Done():
				return
			}
			return
		}

		if !reloadPending {
			reloadPending = true
		}

		// Properly drain and reset timer
		if !reloadTimer.Stop() {
			select {
			case <-reloadTimer.C:
			default:
			}
		}
		reloadTimer.Reset(w.debounceInterval)
	}

	for {
		select {
		case <-ctx.Done():
			if reloadTimer != nil {
				reloadTimer.Stop()
			}
			mytomb.Done()
			return
		case <-changes.Modified:
			resetTimer(fmt.Sprintf("I! Config file/directory %q modified", path))
		case <-changes.Deleted:
			// Use select with timeout instead of blocking wait
			timer := time.NewTimer(time.Second)
			select {
			case <-timer.C:
				// Proceed with file existence check
			case <-ctx.Done():
				timer.Stop()
				return
			}

			var reason string
			if _, err := os.Stat(path); err == nil {
				reason = fmt.Sprintf("I! Config file/directory %q overwritten", path)
			} else {
				reason = fmt.Sprintf("W! Config file/directory %q deleted", path)
			}
			resetTimer(reason)
		case <-changes.Truncated:
			resetTimer(fmt.Sprintf("I! Config file/directory %q truncated", path))
		case <-changes.Created:
			resetTimer(fmt.Sprintf("I! Config directory %q has new file(s)", path))
		case <-func() <-chan time.Time {
			if reloadTimer != nil {
				return reloadTimer.C
			}
			// Return a channel that never fires when debouncing is disabled
			return make(<-chan time.Time)
		}():
			if reloadPending {
				log.Printf("I! Debounce period elapsed, triggering config reload for %q", path)
				select {
				case w.signals <- syscall.SIGHUP:
				case <-ctx.Done():
					return
				}
				reloadPending = false
			}
		case <-mytomb.Dying():
			if reloadTimer != nil {
				reloadTimer.Stop()
			}
			log.Printf("I! Config watcher %q ended", path)
			return
		}
	}
}

func (w *watcher) watchRemote(ctx context.Context, remoteConfigs []string) {
	configs := strings.Join(remoteConfigs, ", ")
	log.Printf("I! Remote config watcher started for: %s", configs)

	ticker := time.NewTicker(w.remoteInterval)
	defer ticker.Stop()

	// Start from the revision that was actually loaded, so a change made
	// between loading the config and the first check is not missed.
	lastModified := make(map[string]string, len(remoteConfigs))
	for _, configURL := range remoteConfigs {
		lastModified[configURL] = config.RemoteConfigLastModified(configURL)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			active := make([]string, 0, len(remoteConfigs))
			for _, configURL := range remoteConfigs {
				req, err := http.NewRequestWithContext(ctx, "HEAD", configURL, nil)
				if err != nil {
					log.Printf("W! Creating request for fetching config from %q failed: %v", configURL, err)
					active = append(active, configURL)
					continue
				}

				if v, exists := os.LookupEnv("TELEGRAF_CONTROLLER_TOKEN"); exists {
					req.Header.Add("Authorization", "Bearer "+v)
				} else if v, exists := os.LookupEnv("INFLUX_TOKEN"); exists {
					req.Header.Add("Authorization", "Token "+v)
				}
				req.Header.Set("User-Agent", internal.ProductToken())

				resp, err := http.DefaultClient.Do(req)
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					log.Printf("W! Fetching config from %q failed: %v", configURL, err)
					active = append(active, configURL)
					continue
				}
				resp.Body.Close()

				// Keep watching on errors, e.g. a proxy or controller being restarted
				if resp.StatusCode < 200 || resp.StatusCode > 299 {
					log.Printf("W! Fetching config from %q failed: %s", configURL, resp.Status)
					active = append(active, configURL)
					continue
				}

				modified := resp.Header.Get("Last-Modified")
				if modified == "" {
					log.Printf("E! Last-Modified header not found, stopping the watcher for %s", configURL)
					continue
				}
				active = append(active, configURL)

				if lastModified[configURL] == "" {
					lastModified[configURL] = modified
				} else if lastModified[configURL] != modified {
					log.Printf("I! Remote config modified: %s", configURL)
					select {
					case w.signals <- syscall.SIGHUP:
					case <-ctx.Done():
					}
					return
				}
			}

			if len(active) == 0 {
				log.Println("W! No remote configs left to watch, stopping the remote config watcher")
				return
			}
			remoteConfigs = active
		}
	}
}
