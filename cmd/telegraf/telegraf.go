package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/coreos/go-systemd/v22/daemon"
	"github.com/fatih/color"
	"github.com/urfave/cli/v2"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/agent"
	"github.com/influxdata/telegraf/cmd/telegraf/commands"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/logger"
	"github.com/influxdata/telegraf/plugins/aggregators"
	"github.com/influxdata/telegraf/plugins/inputs"
	"github.com/influxdata/telegraf/plugins/outputs"
	"github.com/influxdata/telegraf/plugins/parsers"
	"github.com/influxdata/telegraf/plugins/processors"
	"github.com/influxdata/telegraf/plugins/secretstores"
)

var stop chan struct{}

type GlobalFlags struct {
	config                  []string
	configDir               []string
	testWait                int
	configURLRetryAttempts  int
	configURLWatchInterval  time.Duration
	watchConfig             string
	watchInterval           time.Duration
	watchDebounceInterval   time.Duration
	pidFile                 string
	plugindDir              string
	password                string
	oldEnvBehavior          bool
	nonStrictEnvVars        bool
	printPluginConfigSource bool
	test                    bool
	debug                   bool
	once                    bool
	quiet                   bool
	unprotected             bool
}

type WindowFlags struct {
	service             string
	serviceName         string
	serviceDisplayName  string
	serviceRestartDelay string
	serviceAutoRestart  bool
	console             bool
}

type App interface {
	Init(<-chan error, commands.Filters, GlobalFlags, WindowFlags)
	Run() error

	commands.SecretStores
}

type Telegraf struct {
	pprofErr <-chan error

	inputFilters       []string
	outputFilters      []string
	secretstoreFilters []string
	configsToWatch     []string

	cfg *config.Config

	GlobalFlags
	WindowFlags
}

func (t *Telegraf) Init(pprofErr <-chan error, f commands.Filters, g GlobalFlags, w WindowFlags) {
	t.pprofErr = pprofErr
	t.inputFilters = f.Input
	t.outputFilters = f.Output
	t.secretstoreFilters = f.Secretstore
	t.GlobalFlags = g
	t.WindowFlags = w

	// Disable secret protection before performing any other operation
	if g.unprotected {
		log.Println("W! Running without secret protection!")
		config.DisableSecretProtection()
	}

	// Set global password
	if g.password != "" {
		config.Password = config.NewSecret([]byte(g.password))
	}

	// Set environment replacement behavior
	config.OldEnvVarReplacement = g.oldEnvBehavior
	config.NonStrictEnvVarHandling = g.nonStrictEnvVars
	config.PrintPluginConfigSource = g.printPluginConfigSource
}

// InitSecretStores applies the CLI configuration and filters before a secrets command loads its stores.
func (t *Telegraf) InitSecretStores(ctx *cli.Context) {
	filters := commands.Filters{
		Section:     []string{"inputs", "outputs", "processors", "aggregators"},
		Input:       []string{"-"},
		Output:      []string{"-"},
		Processor:   []string{"-"},
		Aggregator:  []string{"-"},
		Secretstore: commands.ProcessFilterFlags(ctx).Secretstore,
	}
	flags := GlobalFlags{
		config:     ctx.StringSlice("config"),
		configDir:  ctx.StringSlice("config-directory"),
		plugindDir: ctx.String("plugin-directory"),
		password:   ctx.String("password"),
		debug:      ctx.Bool("debug"),
	}
	t.Init(nil, filters, flags, WindowFlags{})
}

func (t *Telegraf) ListSecretStores() ([]string, error) {
	c, err := t.loadConfiguration()
	if err != nil {
		return nil, err
	}

	ids := make([]string, 0, len(c.SecretStores))
	for k := range c.SecretStores {
		ids = append(ids, k)
	}
	return ids, nil
}

func (t *Telegraf) GetSecretStore(id string) (telegraf.SecretStore, error) {
	t.quiet = true
	c, err := t.loadConfiguration()
	if err != nil {
		return nil, err
	}

	store, found := c.SecretStores[id]
	if !found {
		return nil, errors.New("unknown secret store")
	}

	return store, nil
}

func (t *Telegraf) reloadLoop() error {
	reloadConfig := false
	reload := make(chan bool, 1)
	reload <- true
	for <-reload {
		reload <- false

		// Listen for signals before loading the configuration, so a signal
		// that arrives while the configuration is being fetched is not lost.
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, os.Interrupt, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)

		// Load the new configuration before starting the watchers, so they
		// start from the revision that is actually running in this round.
		// Otherwise the remote config watcher takes the previous revision as
		// its baseline and triggers a second reload for the same change.
		if reloadConfig {
			c, err := t.loadConfiguration()
			if err != nil {
				return fmt.Errorf("[telegraf] Error running agent: %w", err)
			}
			t.cfg = c
		}

		ctx, cancel := context.WithCancel(context.Background())

		w := newConfigWatcher(&watcherConfig{
			mode:             t.watchConfig,
			pollInterval:     t.watchInterval,
			debounceInterval: t.watchDebounceInterval,
			remoteInterval:   t.configURLWatchInterval,
		}, t.configsToWatch, signals)
		w.start(ctx)

		go func() {
			select {
			case sig := <-signals:
				if sig == syscall.SIGHUP {
					log.Println("I! Reloading Telegraf config")
					// May need to update the list of known config files
					// if a delete or create occurred. That way on the reload
					// we ensure we watch the correct files.
					_, towatch, err := t.getConfigFiles()
					if err != nil {
						log.Println("E! Error loading config files: ", err)
					} else {
						t.configsToWatch = towatch
					}
					<-reload
					reload <- true
				}
				cancel()
			case err := <-t.pprofErr:
				log.Printf("E! pprof server failed: %v", err)
				cancel()
			case <-stop:
				cancel()
			}
		}()

		err := t.runAgent(ctx)
		if err != nil && !errors.Is(err, context.Canceled) {
			return fmt.Errorf("[telegraf] Error running agent: %w", err)
		}
		reloadConfig = true
	}

	return nil
}

func (t *Telegraf) loadConfiguration() (*config.Config, error) {
	// Make sure secrets are cleared
	config.ResetSecrets()

	// If no other options are specified, load the config file and run.
	c := config.NewConfig()
	c.Agent.Quiet = t.quiet
	c.Agent.ConfigURLRetryAttempts = t.configURLRetryAttempts
	c.OutputFilters = t.outputFilters
	c.InputFilters = t.inputFilters
	c.SecretStoreFilters = t.secretstoreFilters
	c.TestMode = !t.once && (t.test || t.testWait != 0)

	configurations, towatch, err := t.getConfigFiles()
	if err != nil {
		return c, err
	}
	t.configsToWatch = towatch

	if err := c.LoadAll(configurations...); err != nil {
		return c, err
	}
	return c, nil
}

func (t *Telegraf) getConfigFiles() (files, watches []string, err error) {
	// If no configuration files are specified use the default locations
	var configurations []string
	var directories []string

	var defaultLocations []string
	defaults := len(t.config) == 0 && len(t.configDir) == 0
	if defaults {
		defaultLocations = make([]string, 0, 4)
		defaultLocations = append(defaultLocations, "$TELEGRAF_CONFIG_PATH")
		if defaultConfigHomeLocation != "" {
			defaultLocations = append(defaultLocations, defaultConfigHomeLocation)
		}
		defaultLocations = append(defaultLocations, defaultConfigFileLocation, defaultConfigDirLocation)

		// Check the default config locations in order:
		//  1. $TELEGRAF_CONFIG_PATH
		//  2. home directory location
		//  3. system-wide locations
		for _, path := range []string{os.Getenv("TELEGRAF_CONFIG_PATH"), os.ExpandEnv(defaultConfigHomeLocation)} {
			if path == "" {
				continue
			}
			if isURL(path) {
				configurations = append(configurations, path)
				break
			}
			if _, err := os.Stat(path); err == nil {
				configurations = append(configurations, path)
				break
			}
		}

		// At this point we should return the default locations for system-wide
		// configurations. Ignore non-existing entries.
		if len(configurations) == 0 {
			fn := os.ExpandEnv(defaultConfigFileLocation)
			if _, err := os.Stat(fn); err == nil {
				configurations = append(configurations, fn)
			}

			// Silently ignore a non-existing default directory
			dir := os.ExpandEnv(defaultConfigDirLocation)
			if _, err := os.Stat(dir); err == nil {
				directories = append(directories, dir)
			}
		}
	} else {
		configurations = slices.Clone(t.config)
		directories = slices.Clone(t.configDir)
	}

	// Walk all given directories and collect all available configuration files
	for _, dir := range directories {
		files, err := config.WalkDirectory(dir)
		if err != nil {
			// Only print a warning if the directory is coming from defaults
			if !defaults {
				return nil, nil, fmt.Errorf("reading config directory failed: %w", err)
			}
			log.Printf("W! Unable to read default config directory %q: %v", dir, err)
		}
		configurations = append(configurations, files...)
	}

	if len(configurations) == 0 {
		var err error
		if !defaults {
			err = fmt.Errorf("no configuration files found in %q", strings.Join(append(t.config, t.configDir...), ","))
		} else {
			err = fmt.Errorf("no configuration files found in default locations %q", strings.Join(defaultLocations, ","))
		}
		return nil, nil, err
	}

	// Watch the directories for new files but also all files individually as
	// the polling watcher only notices changes to the directory entries but
	// not to the content of files within the directory.
	return configurations, slices.Concat(configurations, directories), nil
}

func (t *Telegraf) runAgent(ctx context.Context) error {
	c := t.cfg

	if !t.test && t.testWait == 0 && len(c.Outputs) == 0 {
		return errors.New("no outputs found, probably invalid config file provided")
	}
	if t.plugindDir == "" && len(c.Inputs) == 0 {
		return errors.New("no inputs found, probably invalid config file provided")
	}

	if int64(c.Agent.Interval) <= 0 {
		return fmt.Errorf("agent interval must be positive, found %v", c.Agent.Interval)
	}

	if int64(c.Agent.FlushInterval) <= 0 {
		return fmt.Errorf("agent flush_interval must be positive; found %v", c.Agent.Interval)
	}

	// Setup logging as configured.
	logConfig := &logger.Config{
		Debug:                   c.Agent.Debug || t.debug,
		Quiet:                   c.Agent.Quiet || t.quiet,
		LogTarget:               c.Agent.LogTarget,
		LogFormat:               c.Agent.LogFormat,
		Logfile:                 c.Agent.Logfile,
		StructuredLogMessageKey: c.Agent.StructuredLogMessageKey,
		RotationInterval:        time.Duration(c.Agent.LogfileRotationInterval),
		RotationMaxSize:         int64(c.Agent.LogfileRotationMaxSize),
		RotationMaxArchives:     c.Agent.LogfileRotationMaxArchives,
		LogWithTimezone:         c.Agent.LogWithTimezone,
	}

	if err := logger.SetupLogging(logConfig); err != nil {
		return fmt.Errorf("setting up logging failed: %w", err)
	}

	log.Printf("I! Starting Telegraf %s%s brought to you by InfluxData the makers of InfluxDB", internal.Version, internal.Customized)
	log.Printf("I! Available plugins: %d inputs, %d aggregators, %d processors, %d parsers, %d outputs, %d secret stores",
		len(inputs.Inputs),
		len(aggregators.Aggregators),
		len(processors.Processors),
		len(parsers.Parsers),
		len(outputs.Outputs),
		len(secretstores.SecretStores),
	)
	log.Printf("I! Loaded inputs: %s\n%s", strings.Join(c.InputNames(), " "), c.InputNamesWithSources())
	log.Printf("I! Loaded aggregators: %s\n%s", strings.Join(c.AggregatorNames(), " "), c.AggregatorNamesWithSources())
	log.Printf("I! Loaded processors: %s\n%s", strings.Join(c.ProcessorNames(), " "), c.ProcessorNamesWithSources())
	log.Printf("I! Loaded secretstores: %s\n%s", strings.Join(c.SecretstoreNames(), " "), c.SecretstoreNamesWithSources())
	if !t.once && (t.test || t.testWait != 0) {
		log.Print("W! " + color.RedString("Outputs are not used in testing mode!"))
	} else {
		log.Printf("I! Loaded outputs: %s\n%s", strings.Join(c.OutputNames(), " "), c.OutputNamesWithSources())
	}
	log.Printf("I! Tags enabled: %s", c.ListTags())

	if count, found := c.Deprecations["inputs"]; found && (count[0] > 0 || count[1] > 0) {
		log.Printf("W! Deprecated inputs: %d and %d options", count[0], count[1])
	}
	if count, found := c.Deprecations["aggregators"]; found && (count[0] > 0 || count[1] > 0) {
		log.Printf("W! Deprecated aggregators: %d and %d options", count[0], count[1])
	}
	if count, found := c.Deprecations["processors"]; found && (count[0] > 0 || count[1] > 0) {
		log.Printf("W! Deprecated processors: %d and %d options", count[0], count[1])
	}
	if count, found := c.Deprecations["outputs"]; found && (count[0] > 0 || count[1] > 0) {
		log.Printf("W! Deprecated outputs: %d and %d options", count[0], count[1])
	}
	if count, found := c.Deprecations["secretstores"]; found && (count[0] > 0 || count[1] > 0) {
		log.Printf("W! Deprecated secretstores: %d and %d options", count[0], count[1])
	}

	// Compute the amount of locked memory needed for the secrets
	if !t.GlobalFlags.unprotected {
		required := 3 * c.NumberSecrets * uint64(os.Getpagesize())
		available := getLockedMemoryLimit()
		if required > available {
			required /= 1024
			available /= 1024
			log.Printf("I! Found %d secrets...", c.NumberSecrets)
			msg := fmt.Sprintf("Insufficient lockable memory %dkb when %dkb is required.", available, required)
			msg += " Please increase the limit for Telegraf in your Operating System!"
			log.Print("W! " + color.RedString(msg))
		}
	}
	ag := agent.NewAgent(c)

	// Notify systemd that telegraf is ready
	// SdNotify() only tries to notify if the NOTIFY_SOCKET environment is set, so it's safe to call when systemd isn't present.
	// Ignore the return values here because they're not valid for platforms that don't use systemd.
	// For platforms that use systemd, telegraf doesn't log if the notification failed.
	//nolint:errcheck // see above
	daemon.SdNotify(false, daemon.SdNotifyReady)

	if t.once {
		wait := time.Duration(t.testWait) * time.Second
		return ag.Once(ctx, wait)
	}

	if t.test || t.testWait != 0 {
		wait := time.Duration(t.testWait) * time.Second
		return ag.Test(ctx, wait)
	}

	if t.pidFile != "" {
		f, err := os.OpenFile(t.pidFile, os.O_CREATE|os.O_WRONLY, 0640)
		if err != nil {
			log.Printf("E! Unable to create pidfile: %s", err)
		} else {
			fmt.Fprintf(f, "%d\n", os.Getpid())

			err = f.Close()
			if err != nil {
				return err
			}

			defer func() {
				err := os.Remove(t.pidFile)
				if err != nil {
					log.Printf("E! Unable to remove pidfile: %s", err)
				}
			}()
		}
	}

	return ag.Run(ctx)
}

// isURL checks if string is valid url
func isURL(str string) bool {
	u, err := url.Parse(str)
	return err == nil && u.Scheme != "" && u.Host != ""
}
