//go:generate ../../../tools/readme_config_includer/generator
//go:build linux

package journald

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"sync"
	"time"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/plugins/inputs"
)

//go:embed sample.conf
var sampleConfig string

const (
	defaultPath                   = "journalctl"
	defaultSeek                   = "end"
	defaultMaxUndeliveredMessages = 1000
	restartDelay                  = time.Second
	maxLineSize                   = 1024 * 1024
)

type Journald struct {
	Path                   string          `toml:"path"`
	Seek                   string          `toml:"seek"`
	Units                  []string        `toml:"units"`
	UserUnits              []string        `toml:"user_units"`
	Priority               string          `toml:"priority"`
	Matches                []string        `toml:"matches"`
	MaxUndeliveredMessages int             `toml:"max_undelivered_messages"`
	Log                    telegraf.Logger `toml:"-"`

	binary string

	mu             sync.Mutex
	cursor         string
	deliveryFailed bool
	pending        map[telegraf.TrackingID]*pendingEntry
	order          []telegraf.TrackingID

	acc    telegraf.TrackingAccumulator
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

type empty struct{}

type pendingEntry struct {
	cursor    string
	done      bool
	delivered bool
}

func (*Journald) SampleConfig() string {
	return sampleConfig
}

func (j *Journald) Init() error {
	if j.Path == "" {
		j.Path = defaultPath
	}
	switch j.Seek {
	case "":
		j.Seek = defaultSeek
	case "end", "beginning":
	default:
		return fmt.Errorf("invalid 'seek' %q", j.Seek)
	}
	if j.MaxUndeliveredMessages == 0 {
		j.MaxUndeliveredMessages = defaultMaxUndeliveredMessages
	}
	if j.MaxUndeliveredMessages < 0 {
		return errors.New("max_undelivered_messages must be positive")
	}
	j.pending = make(map[telegraf.TrackingID]*pendingEntry)
	return nil
}

func (j *Journald) Start(acc telegraf.Accumulator) error {
	if err := j.checkBinary(); err != nil {
		return &internal.StartupError{Err: err}
	}

	j.acc = acc.WithTracking(j.MaxUndeliveredMessages)
	ctx, cancel := context.WithCancel(context.Background())
	j.cancel = cancel

	j.wg.Go(func() {
		j.run(ctx)
	})
	return nil
}

func (*Journald) Gather(telegraf.Accumulator) error {
	return nil
}

func (j *Journald) Stop() {
	if j.cancel != nil {
		j.cancel()
	}
	j.wg.Wait()
}

func (j *Journald) Probe() error {
	return j.checkBinary()
}

func (j *Journald) GetState() any {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.cursor
}

func (j *Journald) SetState(state any) error {
	cursor, ok := state.(string)
	if !ok {
		return fmt.Errorf("state has to be of type 'string', got %T", state)
	}
	j.mu.Lock()
	j.cursor = cursor
	j.mu.Unlock()
	return nil
}

func (j *Journald) checkBinary() error {
	path := j.Path
	if path == "" {
		path = defaultPath
	}
	resolved, err := exec.LookPath(path)
	if err != nil {
		return fmt.Errorf("journalctl binary %q not found: %w", path, err)
	}

	cmd := exec.Command(resolved, "--version")
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := bytes.TrimSpace(out)
		if len(msg) == 0 {
			return fmt.Errorf("running %q --version failed: %w", resolved, err)
		}
		return fmt.Errorf("running %q --version failed: %w (%s)", resolved, err, msg)
	}
	j.binary = resolved
	return nil
}

func (j *Journald) followArgs() []string {
	args := make([]string, 0, 8+len(j.Units)+len(j.UserUnits)+len(j.Matches))
	args = append(args, "--output=json", "--follow", "--no-pager")

	j.mu.Lock()
	cursor := j.cursor
	j.mu.Unlock()

	if cursor != "" {
		args = append(args, "--after-cursor="+cursor)
	} else if j.Seek == "beginning" {
		args = append(args, "--no-tail")
	} else {
		args = append(args, "--lines=0")
	}

	for _, unit := range j.Units {
		args = append(args, "--unit="+unit)
	}
	for _, unit := range j.UserUnits {
		args = append(args, "--user-unit="+unit)
	}
	if j.Priority != "" {
		args = append(args, "--priority="+j.Priority)
	}
	args = append(args, j.Matches...)
	return args
}

func (j *Journald) run(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		if err := j.follow(ctx); err != nil && ctx.Err() == nil {
			j.Log.Errorf("journalctl exited: %v", err)
		}
		if ctx.Err() != nil {
			return
		}
		timer := time.NewTimer(restartDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (j *Journald) follow(ctx context.Context) error {
	j.mu.Lock()
	if len(j.pending) == 0 {
		j.deliveryFailed = false
	}
	j.mu.Unlock()

	binary := j.binary
	if binary == "" {
		binary = j.Path
	}
	cmd := exec.CommandContext(ctx, binary, j.followArgs()...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return err
	}

	readErr := j.readLoop(ctx, stdout)
	waitErr := cmd.Wait()
	if readErr != nil && !errors.Is(readErr, context.Canceled) && ctx.Err() == nil {
		return readErr
	}
	if waitErr != nil && ctx.Err() == nil {
		msg := bytes.TrimSpace(stderr.Bytes())
		if len(msg) > 0 {
			return fmt.Errorf("%w (%s)", waitErr, msg)
		}
		return waitErr
	}
	return nil
}

func (j *Journald) readLoop(ctx context.Context, r io.Reader) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)

	sem := make(chan empty, j.MaxUndeliveredMessages)
	lines := make(chan []byte)
	scanErr := make(chan error, 1)

	j.wg.Go(func() {
		defer close(lines)
		for scanner.Scan() {
			line := bytes.Clone(scanner.Bytes())
			select {
			case <-ctx.Done():
				scanErr <- ctx.Err()
				return
			case lines <- line:
			}
		}
		scanErr <- scanner.Err()
	})

	for {
		select {
		case <-ctx.Done():
			j.drainDeliveries()
			return ctx.Err()
		case info := <-j.acc.Delivered():
			j.onDelivery(info)
			<-sem
		case line, ok := <-lines:
			if !ok {
				j.drainDeliveries()
				err := <-scanErr
				if err != nil && !errors.Is(err, context.Canceled) {
					return err
				}
				return nil
			}
			if len(bytes.TrimSpace(line)) == 0 {
				continue
			}
			select {
			case <-ctx.Done():
				j.drainDeliveries()
				return ctx.Err()
			case sem <- empty{}:
			}
			if err := j.handleLine(line); err != nil {
				j.acc.AddError(err)
				<-sem
			}
		}
	}
}

func (j *Journald) handleLine(line []byte) error {
	m, cursor, err := parseEntry(line)
	if err != nil {
		return err
	}
	id := j.acc.AddTrackingMetric(m)

	j.mu.Lock()
	j.pending[id] = &pendingEntry{cursor: cursor}
	j.order = append(j.order, id)
	j.mu.Unlock()
	return nil
}

func (j *Journald) onDelivery(info telegraf.DeliveryInfo) {
	j.mu.Lock()
	defer j.mu.Unlock()

	entry, ok := j.pending[info.ID()]
	if !ok {
		return
	}
	entry.done = true
	entry.delivered = info.Delivered()
	if !entry.delivered {
		// Keep the cursor behind this entry so a restart can replay it.
		j.deliveryFailed = true
	}

	for len(j.order) > 0 {
		front := j.order[0]
		item := j.pending[front]
		if item == nil || !item.done {
			break
		}
		if item.delivered && !j.deliveryFailed {
			j.cursor = item.cursor
		}
		delete(j.pending, front)
		j.order = j.order[1:]
	}
}

func (j *Journald) drainDeliveries() {
	for {
		select {
		case info := <-j.acc.Delivered():
			j.onDelivery(info)
		default:
			return
		}
	}
}

func init() {
	inputs.Add("journald", func() telegraf.Input {
		return &Journald{
			MaxUndeliveredMessages: defaultMaxUndeliveredMessages,
		}
	})
}
