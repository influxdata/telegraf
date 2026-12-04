package keba_datarecorder

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/internal"
	"github.com/influxdata/telegraf/metric"
)

type runState struct {
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	acc       telegraf.Accumulator
	session   *session
	ready     chan struct{}
	readyOnce sync.Once
}

type frame struct {
	kind int
	data []byte
}

type frameQueue struct {
	mu       sync.Mutex
	frames   chan frame
	bytes    int64
	maxBytes int64
}

var errQueueOverflow = errors.New("incoming WebSocket queue overflow")

func (q *frameQueue) offer(value frame) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if int64(len(value.data)) > q.maxBytes-q.bytes {
		return false
	}
	select {
	case q.frames <- value:
		q.bytes += int64(len(value.data))
		return true
	default:
		return false
	}
}

func (q *frameQueue) release(value frame) {
	q.mu.Lock()
	q.bytes -= int64(len(value.data))
	q.mu.Unlock()
}

func (q *frameQueue) snapshot() (int, int64) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.frames), q.bytes
}

type subscribedProfile struct {
	config      Profile
	subscribed  bool
	layout      *layout
	variables   []column
	variableErr error
	samples     bool
	bsonFields  map[string]any
}

type session struct {
	input     *Datarecorder
	run       *runState
	conn      *websocket.Conn
	ctx       context.Context
	cancel    context.CancelFunc
	queue     frameQueue
	wg        sync.WaitGroup
	failOnce  sync.Once
	closeOnce sync.Once
	errMu     sync.Mutex
	err       error
	nextID    uint64
	catalog   map[string]bool
	profiles  map[string]*subscribedProfile
	started   time.Time
}

type unavailableProfileError struct{ name string }

func (e *unavailableProfileError) Error() string {
	return fmt.Sprintf("configured profile %q is not available", e.name)
}

func (d *Datarecorder) Start(acc telegraf.Accumulator) error {
	d.mu.Lock()
	if d.run != nil {
		d.mu.Unlock()
		return errors.New("datarecorder input is already running")
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &runState{ctx: ctx, cancel: cancel, done: make(chan struct{}), acc: acc, ready: make(chan struct{})}
	d.run = run
	d.fatal = nil
	d.mu.Unlock()

	active, err := d.connect(run, true)
	// Reject invalid selections at initial startup, not during reconnect.
	if err == nil {
		for _, profile := range active.profiles {
			if profile.variableErr != nil {
				err = profile.variableErr
				break
			}
		}
	}
	if err != nil {
		cancel()
		if active != nil {
			active.close()
			d.clearSession(run, active)
		}
		d.finish(run)
		return &internal.StartupError{Err: err, Retry: retryableSetup(err)}
	}
	go d.supervise(run, active)
	return nil
}

func (d *Datarecorder) Stop() {
	d.mu.Lock()
	run := d.run
	d.mu.Unlock()
	if run == nil {
		return
	}
	run.cancel()
	<-run.done
	d.http.CloseIdleConnections()
}

func (d *Datarecorder) Gather(acc telegraf.Accumulator) error {
	d.mu.Lock()
	if d.run != nil && d.run.ctx.Err() == nil {
		d.run.readyOnce.Do(func() { close(d.run.ready) })
	}
	fatal := d.fatal
	if !d.CollectStatus {
		d.mu.Unlock()
		if fatal != nil {
			return &internal.FatalError{Err: fatal}
		}
		return nil
	}
	connection := map[string]any{
		"connected": d.status.connected, "reconnects": d.status.reconnects,
		"receive_errors": d.status.receiveErrors, "queue_overflows": d.status.queueOverflows,
		"messages_discarded": d.status.messagesDiscarded,
		"auth_state":         d.status.authState, "auth_errors": d.status.authErrors,
		"queue_messages": int64(0), "queue_bytes": int64(0),
	}
	if d.run != nil && d.run.session != nil {
		count, size := d.run.session.queue.snapshot()
		connection["queue_messages"] = int64(count)
		connection["queue_bytes"] = size
	}
	snapshots := make(map[string]map[string]any, len(d.profileStats))
	for name, status := range d.profileStats {
		fields := map[string]any{
			"available": status.available, "subscribed": status.subscribed,
			"schema_valid": status.schemaValid, "rows_received": status.rowsReceived,
			"metrics_emitted": status.metricsEmitted, "rows_rejected": status.rowsRejected,
			"empty_rows": status.emptyRows,
		}
		if status.state != "" {
			fields["state"] = status.state
		}
		if !status.lastArrival.IsZero() {
			fields["last_sample_age_seconds"] = time.Since(status.lastArrival).Seconds()
		}
		snapshots[name] = fields
	}
	d.mu.Unlock()
	acc.AddFields("keba_datarecorder_connection", connection, map[string]string{"source": d.source})
	for name, fields := range snapshots {
		acc.AddFields("keba_datarecorder_profile", fields, map[string]string{"source": d.source, "profile": name})
	}
	if fatal != nil {
		return &internal.FatalError{Err: fatal}
	}
	return nil
}

func (d *Datarecorder) connect(run *runState, requireProfiles bool) (*session, error) {
	d.mu.Lock()
	d.status.authState = "login"
	d.mu.Unlock()
	token, err := d.login(run.ctx)
	if err != nil {
		d.mu.Lock()
		d.status.authErrors++
		d.status.authState = "failed"
		d.mu.Unlock()
		return nil, err
	}
	defer token.Destroy()
	buffer, err := token.Get()
	if err != nil {
		return nil, fmt.Errorf("getting handshake token failed: %w", err)
	}
	header := http.Header{"Authorization": {"Bearer " + buffer.String()}}
	buffer.Destroy()
	dialer := websocket.Dialer{
		HandshakeTimeout: time.Duration(d.ConnectTimeout),
		TLSClientConfig:  d.transport.TLSClientConfig,
		Proxy:            d.transport.Proxy,
	}
	conn, response, err := dialer.DialContext(run.ctx, d.socketURL, header)
	if response != nil && response.Body != nil {
		_ = response.Body.Close()
	}
	if err != nil {
		if response != nil {
			return nil, &remoteError{operation: "WebSocket handshake", status: response.StatusCode}
		}
		return nil, fmt.Errorf("websocket connection failed: %w", err)
	}
	ctx, cancel := context.WithCancel(run.ctx)
	active := &session{
		input: d, run: run, conn: conn, ctx: ctx, cancel: cancel,
		queue: frameQueue{
			frames: make(chan frame, d.MaxQueuedMessages), maxBytes: int64(d.MaxQueuedBytes),
		},
		profiles: make(map[string]*subscribedProfile, len(d.Profiles)),
		started:  time.Now(),
	}
	for _, profile := range d.Profiles {
		active.profiles[profile.Name] = &subscribedProfile{config: profile}
	}
	d.mu.Lock()
	run.session = active
	d.mu.Unlock()
	active.startReader()
	if err := active.initialize(requireProfiles); err != nil {
		active.close()
		d.clearSession(run, active)
		return nil, err
	}
	d.mu.Lock()
	d.status.connected = true
	d.status.authState = "connected"
	d.mu.Unlock()
	return active, nil
}

func (d *Datarecorder) supervise(run *runState, active *session) {
	defer d.finish(run)
	// Gather begins only after the agent has finished starting all inputs.
	select {
	case <-run.ctx.Done():
		active.close()
		d.clearSession(run, active)
		return
	case <-run.ready:
	}
	delay := time.Second
	for {
		err := active.consume()
		healthyDuration := time.Since(active.started)
		active.close()
		d.clearSession(run, active)
		if run.ctx.Err() != nil {
			return
		}
		d.mu.Lock()
		d.status.receiveErrors++
		d.mu.Unlock()
		run.acc.AddError(err)
		var remote *remoteError
		if errors.As(err, &remote) && remote.status >= 400 && remote.status < 500 &&
			remote.status != 429 {
			d.setFatal(err)
			return
		}
		if healthyDuration >= 30*time.Second {
			delay = time.Second
		}
		for {
			//nolint:gosec // Reconnect jitter does not require cryptographic randomness.
			wait := time.Duration(float64(delay) * (0.8 + 0.2*rand.Float64()))
			timer := time.NewTimer(wait)
			select {
			case <-run.ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
			d.mu.Lock()
			d.status.reconnects++
			d.mu.Unlock()
			next, err := d.connect(run, false)
			if run.ctx.Err() != nil {
				if next != nil {
					next.close()
					d.clearSession(run, next)
				}
				return
			}
			if err != nil {
				run.acc.AddError(err)
				if !retryableSetup(err) {
					d.setFatal(err)
					return
				}
			}
			maximum := time.Duration(d.MaxReconnectInterval)
			if delay >= maximum/2 {
				delay = maximum
			} else {
				delay *= 2
			}
			if err == nil {
				active = next
				break
			}
		}
	}
}

func (d *Datarecorder) setFatal(err error) {
	d.mu.Lock()
	d.fatal = err
	d.status.authState = "failed"
	d.mu.Unlock()
}

func (d *Datarecorder) clearSession(run *runState, active *session) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if run.session == active {
		run.session = nil
	}
	d.status.connected = false
	d.status.authState = "disconnected"
	for _, profile := range d.profileStats {
		profile.available = false
		profile.subscribed = false
		profile.schemaValid = false
		profile.state = ""
	}
}

func (d *Datarecorder) finish(run *runState) {
	run.cancel()
	d.http.CloseIdleConnections()
	d.mu.Lock()
	d.status.connected = false
	if d.run == run {
		d.run = nil
	}
	close(run.done)
	d.mu.Unlock()
}

func retryableSetup(err error) bool {
	var certificateInvalid x509.CertificateInvalidError
	var unknownAuthority x509.UnknownAuthorityError
	var hostnameError x509.HostnameError
	if errors.As(err, &certificateInvalid) || errors.As(err, &unknownAuthority) ||
		errors.As(err, &hostnameError) {
		return false
	}
	if remote, ok := errors.AsType[*remoteError](err); ok {
		return remote.status >= 500 || remote.status == 429
	}
	var missing *unavailableProfileError
	var network net.Error
	var closed *websocket.CloseError
	return errors.As(err, &missing) || errors.As(err, &network) ||
		errors.As(err, &closed) || errors.Is(err, io.EOF) ||
		errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errQueueOverflow)
}

func (s *session) startReader() {
	s.conn.SetReadLimit(int64(s.input.MaxMessageSize))
	if s.input.PingInterval > 0 {
		if err := s.conn.SetReadDeadline(time.Now().Add(time.Duration(s.input.PongTimeout))); err != nil {
			s.fail(err)
		}
		s.conn.SetPongHandler(func(string) error {
			return s.conn.SetReadDeadline(time.Now().Add(time.Duration(s.input.PongTimeout)))
		})
		s.wg.Go(func() {
			ticker := time.NewTicker(time.Duration(s.input.PingInterval))
			defer ticker.Stop()
			for {
				select {
				case <-s.ctx.Done():
					return
				case <-ticker.C:
					if err := s.conn.WriteControl(websocket.PingMessage, nil,
						time.Now().Add(time.Duration(s.input.WriteTimeout))); err != nil {
						s.fail(err)
						return
					}
				}
			}
		})
	}
	s.wg.Go(func() {
		<-s.ctx.Done()
		_ = s.conn.Close()
	})
	s.wg.Go(func() {
		for {
			kind, payload, err := s.conn.ReadMessage()
			if err != nil {
				s.fail(err)
				return
			}
			if !s.queue.offer(frame{kind: kind, data: payload}) {
				s.input.mu.Lock()
				s.input.status.queueOverflows++
				s.input.status.messagesDiscarded++
				s.input.mu.Unlock()
				s.fail(errQueueOverflow)
				return
			}
		}
	})
}

func (s *session) fail(err error) {
	s.failOnce.Do(func() {
		s.errMu.Lock()
		s.err = err
		s.errMu.Unlock()
		s.cancel()
	})
}

func (s *session) failure() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	if s.err != nil {
		return s.err
	}
	return s.ctx.Err()
}

func (s *session) close() {
	s.closeOnce.Do(func() {
		s.cancel()
		_ = s.conn.Close()
		s.wg.Wait()
		var discarded uint64
		for {
			select {
			case value := <-s.queue.frames:
				s.queue.release(value)
				discarded++
			default:
				s.input.mu.Lock()
				s.input.status.messagesDiscarded += discarded
				s.input.mu.Unlock()
				if discarded > 0 {
					s.run.acc.AddError(fmt.Errorf("discarded %d queued messages from closed connection", discarded))
				}
				return
			}
		}
	})
}

func (s *session) read(ctx context.Context) (*message, error) {
	if s.ctx.Err() != nil {
		return nil, s.failure()
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.ctx.Done():
		return nil, s.failure()
	case value := <-s.queue.frames:
		return s.decodeFrame(value)
	}
}

func (s *session) decodeFrame(value frame) (*message, error) {
	s.queue.release(value)
	if s.ctx.Err() != nil {
		return nil, s.failure()
	}
	return decodeStreamingMessage(value.kind, value.data)
}

func (s *session) command(name string, arguments any) (*message, error) {
	s.nextID++
	id := s.nextID
	if err := s.conn.SetWriteDeadline(time.Now().Add(time.Duration(s.input.WriteTimeout))); err != nil {
		return nil, err
	}
	err := s.conn.WriteJSON(struct {
		Request uint64 `json:"request"`
		Cmd     string `json:"cmd"`
		Args    any    `json:"args,omitempty"`
	}{Request: id, Cmd: name, Args: arguments})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Duration(s.input.RequestTimeout))
	defer cancel()
	for {
		value, err := s.read(ctx)
		if err != nil {
			return nil, err
		}
		if value.response != nil {
			if *value.response != id {
				return nil, errors.New("unexpected command response ID")
			}
			if *value.status != 200 {
				return nil, &remoteError{operation: name, status: *value.status, key: value.errorKey}
			}
			return value, nil
		}
		if err := s.publication(value); err != nil {
			return nil, err
		}
	}
}

func (s *session) initialize(requireProfiles bool) error {
	version, err := s.command("get_version", nil)
	if err != nil {
		return err
	}
	info, ok := version.result.(map[string]any)
	if !ok {
		return errors.New("get_version did not return a version object")
	}
	name, ok := info["version"].(string)
	if !ok || name == "" {
		return errors.New("get_version did not return a version")
	}
	if s.input.Log != nil {
		s.input.Log.Debugf("KEBA service version %q", boundedRemoteName(name))
	}
	_, err = s.command("subscribe_topic", map[string]any{
		"name": "profiles", "cycle_time_ms": time.Duration(s.input.SubscriptionInterval).Milliseconds(),
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Duration(s.input.RequestTimeout))
	defer cancel()
	for s.catalog == nil {
		value, err := s.read(ctx)
		if err != nil {
			return err
		}
		if err := s.publication(value); err != nil {
			return err
		}
	}
	for _, configured := range s.input.Profiles {
		if !s.catalog[configured.Name] {
			if requireProfiles {
				return &unavailableProfileError{name: configured.Name}
			}
			s.reportProfileError(configured.Name, &unavailableProfileError{name: configured.Name})
			continue
		}
		if err := s.subscribe(s.profiles[configured.Name], false); err != nil {
			if remote, ok := errors.AsType[*remoteError](err); ok &&
				remote.status == 404 && remote.operation == "subscribe_topic" {
				if requireProfiles {
					return &unavailableProfileError{name: configured.Name}
				}
				s.input.mu.Lock()
				s.input.profileStats[configured.Name].available = false
				s.input.mu.Unlock()
				s.reportProfileError(configured.Name, &unavailableProfileError{name: configured.Name})
				continue
			}
			return err
		}
	}
	for name, profile := range s.profiles {
		if requireProfiles && (!s.catalog[name] || !profile.subscribed || profile.variables == nil) {
			return &unavailableProfileError{name: name}
		}
		if !profile.subscribed {
			continue
		}
		if profile.variables == nil {
			return &unavailableProfileError{name: name}
		}
	}
	return nil
}

func (s *session) subscribe(profile *subscribedProfile, samples bool) error {
	profile.layout = nil
	profile.variables = nil
	profile.variableErr = nil
	profile.samples = samples
	s.input.mu.Lock()
	s.input.profileStats[profile.config.Name].schemaValid = false
	s.input.mu.Unlock()
	_, err := s.command("subscribe_topic", map[string]any{
		"name": "profiles/" + profile.config.Name, "samples": samples, "binary": s.input.Binary,
		"cycle_time_ms": time.Duration(s.input.SubscriptionInterval).Milliseconds(),
	})
	if err != nil {
		return err
	}
	profile.subscribed = true
	s.input.mu.Lock()
	s.input.profileStats[profile.config.Name].available = true
	s.input.profileStats[profile.config.Name].subscribed = true
	s.input.mu.Unlock()
	if samples {
		return nil
	}
	ctx, cancel := context.WithTimeout(s.ctx, time.Duration(s.input.RequestTimeout))
	defer cancel()
	for profile.variables == nil {
		value, err := s.read(ctx)
		if err != nil {
			return err
		}
		if err := s.publication(value); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) publication(value *message) error {
	if value.response != nil {
		return errors.New("unexpected command response outside an active request")
	}
	if err := value.publicationError(); err != nil {
		name := strings.TrimPrefix(value.topic, "profiles/")
		var remote *remoteError
		if profile, found := s.profiles[name]; found && errors.As(err, &remote) && remote.status == 404 {
			profile.subscribed = false
			profile.layout = nil
			profile.variables = nil
			profile.variableErr = nil
			s.input.mu.Lock()
			status := s.input.profileStats[name]
			status.available, status.subscribed, status.schemaValid = false, false, false
			status.state = ""
			s.input.mu.Unlock()
			s.reportProfileError(name, err)
			return nil
		}
		return err
	}
	if value.topic == "profiles" {
		catalog, err := decodeCatalog(value.data)
		if err != nil {
			return err
		}
		s.catalog = catalog
		s.input.mu.Lock()
		for name, status := range s.input.profileStats {
			status.available = catalog[name]
		}
		s.input.mu.Unlock()
		return nil
	}
	profile, found := s.profiles[strings.TrimPrefix(value.topic, "profiles/")]
	if !strings.HasPrefix(value.topic, "profiles/") || !found {
		return errors.New("publication for an unconfigured topic")
	}
	data, ok := value.data.(map[string]any)
	if !ok {
		return errors.New("profile publication data must be an object")
	}
	name := profile.config.Name
	if variables, found := data["variables"]; found && !profile.samples {
		metadata, err := decodeColumns(variables)
		if err != nil {
			return err
		}
		profile.variables = metadata
		_, profile.variableErr = selectColumns(metadata, profile.config)
		s.input.mu.Lock()
		s.input.profileStats[name].schemaValid = profile.variableErr == nil
		s.input.mu.Unlock()
		if profile.variableErr != nil {
			s.reportProfileError(name, profile.variableErr)
		}
	}
	if metadata, found := data["profile"]; found {
		info, ok := metadata.(map[string]any)
		if !ok {
			return errors.New("profile metadata must be an object")
		}
		if value, found := info["state"]; found {
			state, ok := value.(map[string]any)
			if !ok {
				return errors.New("invalid recorder state object")
			}
			text, ok := state["state"].(string)
			if !ok || (text != "stopped" && text != "waiting" && text != "recording") {
				return errors.New("invalid recorder state")
			}
			s.input.mu.Lock()
			s.input.profileStats[name].state = text
			s.input.mu.Unlock()
		}
	}
	if headers, found := data["columns"]; found {
		columns, err := decodeColumns(headers)
		var next *layout
		if err == nil {
			next, err = compileLayout(columns, profile.config)
		}
		if err != nil {
			next = &layout{invalid: err}
		}
		s.input.mu.Lock()
		status := s.input.profileStats[name]
		newFields := 0
		if next.invalid == nil {
			for _, col := range next.values {
				if col.typ == "none" {
					continue
				}
				if previous, found := status.fieldTypes[col.field]; found {
					if previous != col.typ {
						next.invalid = fmt.Errorf("recorded type changed for field %q", col.field)
					}
				} else {
					newFields++
				}
			}
			if len(status.fieldTypes)+newFields > 65536 {
				next.invalid = errors.New("profile field-type history exceeds 65536 unique fields")
			}
		}
		if next.invalid == nil {
			for _, col := range next.values {
				if col.typ == "none" {
					continue
				}
				status.fieldTypes[col.field] = col.typ
			}
		}
		profile.layout = next
		status.schemaValid = next.invalid == nil
		s.input.mu.Unlock()
		if next.invalid != nil {
			s.reportProfileError(name, next.invalid)
		}
	}
	if samples, found := data["samples"]; found {
		rows, ok := samples.([]any)
		encodedRows, encoded := samples.(bsonSamples)
		if !ok && !encoded {
			return errors.New("samples must be an array")
		}
		if !profile.samples {
			if len(rows) != 0 || len(encodedRows) != 0 {
				return errors.New("metadata-only subscription unexpectedly published samples")
			}
			return nil
		}
		if len(rows) == 0 && len(encodedRows) == 0 {
			return nil
		}
		if profile.layout == nil {
			profile.layout = &layout{invalid: errors.New("samples require established columns")}
			s.input.mu.Lock()
			s.input.profileStats[name].schemaValid = false
			s.input.mu.Unlock()
			s.reportProfileError(name, profile.layout.invalid)
		}
		for index := 0; index < len(rows) || len(encodedRows) > 0; index++ {
			if s.ctx.Err() != nil {
				return s.failure()
			}
			s.input.mu.Lock()
			s.input.profileStats[name].rowsReceived++
			s.input.mu.Unlock()
			var fields map[string]any
			var timestamp time.Time
			var err error
			if encoded {
				var row []byte
				row, err = encodedRows.next()
				if err == nil {
					fields, timestamp, err = profile.layout.metricFieldsBSON(row, profile.bsonFields)
					if err == nil && len(fields) > 0 {
						profile.bsonFields = fields
					}
				}
			} else {
				if row, ok := rows[index].([]any); ok {
					fields, timestamp, err = profile.layout.metricFields(row)
				} else {
					err = errors.New("sample row must be an array")
				}
			}
			if err != nil {
				s.input.mu.Lock()
				s.input.profileStats[name].rowsRejected++
				s.input.mu.Unlock()
				s.reportProfileError(name, err)
				continue
			}
			if len(fields) == 0 {
				s.input.mu.Lock()
				s.input.profileStats[name].emptyRows++
				s.input.mu.Unlock()
				continue
			}
			tags := map[string]string{"source": s.input.source, "profile": name}
			if encoded {
				// metric.New copies the map before it is reused for another row.
				s.run.acc.AddMetric(metric.New("keba_datarecorder", tags, fields, timestamp))
			} else {
				s.run.acc.AddFields("keba_datarecorder", fields, tags, timestamp)
			}
			s.input.mu.Lock()
			s.input.profileStats[name].metricsEmitted++
			s.input.profileStats[name].lastArrival = time.Now()
			s.input.mu.Unlock()
		}
	}
	return nil
}

func (s *session) reportProfileError(name string, err error) {
	s.input.mu.Lock()
	status := s.input.profileStats[name]
	report := status.lastError.IsZero() || time.Since(status.lastError) >= 30*time.Second
	if report {
		status.lastError = time.Now()
	}
	s.input.mu.Unlock()
	if report {
		s.run.acc.AddError(fmt.Errorf("profile %q: %w", name, err))
	}
}

func (s *session) reconcile() error {
	for name, profile := range s.profiles {
		if !s.catalog[name] && profile.subscribed {
			_, err := s.command("unsubscribe_topic", map[string]any{"name": "profiles/" + name})
			var remote *remoteError
			if err != nil && (!errors.As(err, &remote) || remote.status != 404 || remote.operation != "unsubscribe_topic") {
				return err
			}
			profile.subscribed = false
			profile.layout = nil
			s.input.mu.Lock()
			s.input.profileStats[name].subscribed = false
			s.input.profileStats[name].schemaValid = false
			s.input.profileStats[name].state = ""
			s.input.mu.Unlock()
			s.reportProfileError(name, &unavailableProfileError{name: name})
		} else if s.catalog[name] && !profile.subscribed {
			if err := s.subscribe(profile, true); err != nil {
				var remote *remoteError
				if !errors.As(err, &remote) || remote.status != 404 || remote.operation != "subscribe_topic" {
					return err
				}
				s.reportProfileError(name, err)
			}
		}
	}
	return nil
}

func (s *session) consume() error {
	ordered := make([]*subscribedProfile, 0, len(s.input.Profiles))
	for _, configured := range s.input.Profiles {
		ordered = append(ordered, s.profiles[configured.Name])
	}
	// Large publishers can delay socket command replies, so enable them last.
	slices.SortStableFunc(ordered, func(a, b *subscribedProfile) int {
		return len(a.variables) - len(b.variables)
	})
	for _, profile := range ordered {
		name := profile.config.Name
		if !profile.subscribed || !s.catalog[name] {
			continue
		}
		_, err := s.command("unsubscribe_topic", map[string]any{"name": "profiles/" + name})
		var remote *remoteError
		if err != nil && (!errors.As(err, &remote) || remote.status != 404 || remote.operation != "unsubscribe_topic") {
			return err
		}
		profile.subscribed = false
		s.input.mu.Lock()
		s.input.profileStats[name].subscribed = false
		s.input.mu.Unlock()
		if err := s.reconcile(); err != nil {
			return err
		}
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return s.failure()
		case <-ticker.C:
			if err := s.reconcile(); err != nil {
				return err
			}
		case value := <-s.queue.frames:
			message, err := s.decodeFrame(value)
			if err != nil {
				return err
			}
			if err := s.publication(message); err != nil {
				return err
			}
		}
	}
}
