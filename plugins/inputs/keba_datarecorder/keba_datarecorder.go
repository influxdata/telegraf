//go:generate ../../../tools/readme_config_includer/generator
package keba_datarecorder

import (
	_ "embed"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	httpconfig "github.com/influxdata/telegraf/plugins/common/http"
	"github.com/influxdata/telegraf/plugins/common/tls"
	"github.com/influxdata/telegraf/plugins/inputs"
)

//go:embed sample.conf
var sampleConfig string

type Profile struct {
	Name       string            `toml:"name"`
	Variables  []string          `toml:"variables"`
	FieldNames map[string]string `toml:"field_names"`
}

type Datarecorder struct {
	Host                 string          `toml:"host"`
	Username             config.Secret   `toml:"username"`
	Password             *config.Secret  `toml:"password"`
	Profiles             []Profile       `toml:"profiles"`
	SubscriptionInterval config.Duration `toml:"subscription_interval"`
	Binary               bool            `toml:"binary"`
	ConnectTimeout       config.Duration `toml:"connect_timeout"`
	RequestTimeout       config.Duration `toml:"request_timeout"`
	WriteTimeout         config.Duration `toml:"write_timeout"`
	PingInterval         config.Duration `toml:"ping_interval"`
	PongTimeout          config.Duration `toml:"pong_timeout"`
	MaxReconnectInterval config.Duration `toml:"max_reconnect_interval"`
	MaxMessageSize       config.Size     `toml:"max_message_size"`
	MaxQueuedMessages    int             `toml:"max_queued_messages"`
	MaxQueuedBytes       config.Size     `toml:"max_queued_bytes"`
	CollectStatus        bool            `toml:"collect_status"`
	Log                  telegraf.Logger `toml:"-"`
	tls.ClientConfig

	loginURL  string
	socketURL string
	source    string
	http      *http.Client
	transport *http.Transport

	mu           sync.Mutex
	run          *runState
	fatal        error
	status       connectionStatus
	profileStats map[string]*profileStatus
}

type connectionStatus struct {
	connected         bool
	authState         string
	reconnects        uint64
	receiveErrors     uint64
	queueOverflows    uint64
	messagesDiscarded uint64
	authErrors        uint64
}

type profileStatus struct {
	available      bool
	subscribed     bool
	schemaValid    bool
	state          string
	rowsReceived   uint64
	metricsEmitted uint64
	rowsRejected   uint64
	emptyRows      uint64
	lastArrival    time.Time
	lastError      time.Time
	fieldTypes     map[string]string
}

func (*Datarecorder) SampleConfig() string {
	return sampleConfig
}

func (d *Datarecorder) Init() error {
	if err := d.configureEndpoints(); err != nil {
		return err
	}
	if d.Username.Empty() {
		return errors.New("username is required")
	}
	if d.Password == nil {
		return errors.New("password must be explicitly configured")
	}
	if len(d.Profiles) == 0 {
		return errors.New("at least one existing profile must be configured")
	}
	names := make(map[string]struct{}, len(d.Profiles))
	for _, profile := range d.Profiles {
		if profile.Name == "" || utf8.RuneCountInString(profile.Name) > 32 {
			return errors.New("profile names must contain between 1 and 32 characters")
		}
		if _, found := names[profile.Name]; found {
			return fmt.Errorf("duplicate profile %q", profile.Name)
		}
		names[profile.Name] = struct{}{}
		selected := make(map[string]struct{}, len(profile.Variables))
		for _, variable := range profile.Variables {
			if variable == "" || utf8.RuneCountInString(variable) > 160 {
				return fmt.Errorf("invalid variable name in profile %q", profile.Name)
			}
			if _, found := selected[variable]; found {
				return fmt.Errorf("duplicate variable in profile %q", profile.Name)
			}
			selected[variable] = struct{}{}
		}
		aliases := make(map[string]struct{}, len(profile.FieldNames))
		for variable, alias := range profile.FieldNames {
			if variable == "" || utf8.RuneCountInString(variable) > 160 || alias == "" || reservedField(alias) {
				return fmt.Errorf("invalid field alias in profile %q", profile.Name)
			}
			if len(selected) > 0 {
				if _, found := selected[variable]; !found {
					return fmt.Errorf("alias for unselected variable in profile %q", profile.Name)
				}
			}
			if _, found := aliases[alias]; found {
				return fmt.Errorf("duplicate field alias in profile %q", profile.Name)
			}
			aliases[alias] = struct{}{}
		}
	}
	if d.SubscriptionInterval < config.Duration(10*time.Millisecond) ||
		time.Duration(d.SubscriptionInterval)%time.Millisecond != 0 {
		return errors.New("subscription_interval must be whole milliseconds and at least 10ms")
	}
	if d.ConnectTimeout <= 0 || d.RequestTimeout <= 0 || d.WriteTimeout <= 0 {
		return errors.New("connection, request, and write timeouts must be positive")
	}
	if d.PingInterval < 0 || (d.PingInterval > 0 && d.PongTimeout <= d.PingInterval) {
		return errors.New("pong_timeout must exceed a positive ping_interval")
	}
	if d.MaxReconnectInterval < config.Duration(time.Second) {
		return errors.New("max_reconnect_interval must be at least 1s")
	}
	if int64(d.MaxMessageSize) <= 0 || d.MaxQueuedMessages <= 0 ||
		int64(d.MaxQueuedBytes) < int64(d.MaxMessageSize) {
		return errors.New("queue limits must be positive and max_queued_bytes must accommodate max_message_size")
	}
	transport, err := (&httpconfig.TransportConfig{ClientConfig: d.ClientConfig}).CreateTransport()
	if err != nil {
		return err
	}
	d.transport = transport
	d.http = &http.Client{
		Transport: transport,
		Timeout:   time.Duration(d.RequestTimeout),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("authentication redirects are not supported")
		},
	}
	if !*d.Enable && d.Log != nil {
		d.Log.Warn("TLS is disabled; device credentials and samples are transmitted without encryption")
	}
	d.profileStats = make(map[string]*profileStatus, len(d.Profiles))
	for _, profile := range d.Profiles {
		d.profileStats[profile.Name] = &profileStatus{fieldTypes: make(map[string]string)}
	}
	return nil
}

func (d *Datarecorder) configureEndpoints() error {
	if d.Host == "" || strings.ContainsAny(d.Host, "/\\?#@ \t\r\n") ||
		(strings.Count(d.Host, ":") > 1 && !strings.HasPrefix(d.Host, "[")) {
		return errors.New("host must be a hostname or IP address with an optional port, without a scheme or path")
	}
	parsed, err := url.Parse("https://" + d.Host)
	if err != nil || parsed.Hostname() == "" || strings.HasSuffix(d.Host, ":") {
		return errors.New("invalid device host")
	}
	if strings.HasPrefix(d.Host, "[") {
		address, _, _ := strings.Cut(parsed.Hostname(), "%")
		if net.ParseIP(address) == nil {
			return errors.New("invalid bracketed device IP address")
		}
	}
	if d.Enable == nil {
		enabled := true
		d.Enable = &enabled
	}
	authority := parsed.Host
	port := parsed.Port()
	if port != "" {
		number, err := strconv.ParseUint(port, 10, 16)
		if err != nil || number == 0 {
			return errors.New("invalid device port")
		}
	} else {
		port = "443"
		if !*d.Enable {
			port = "80"
		}
		authority = net.JoinHostPort(parsed.Hostname(), port)
	}
	httpScheme, socketScheme := "https", "wss"
	if !*d.Enable {
		httpScheme, socketScheme = "http", "ws"
	}
	d.source = parsed.Host
	d.loginURL = (&url.URL{Scheme: httpScheme, Host: authority, Path: "/api/v4/access-service/login"}).String()
	d.socketURL = (&url.URL{Scheme: socketScheme, Host: authority, Path: "/api/v4/datarecorder-service"}).String()
	return nil
}

func newDatarecorder() *Datarecorder {
	enabled := true
	return &Datarecorder{
		SubscriptionInterval: config.Duration(250 * time.Millisecond),
		Binary:               true,
		ConnectTimeout:       config.Duration(10 * time.Second),
		RequestTimeout:       config.Duration(10 * time.Second),
		WriteTimeout:         config.Duration(5 * time.Second),
		PingInterval:         config.Duration(15 * time.Second),
		PongTimeout:          config.Duration(30 * time.Second),
		MaxReconnectInterval: config.Duration(30 * time.Second),
		MaxMessageSize:       config.Size(16 * 1024 * 1024),
		MaxQueuedMessages:    256,
		MaxQueuedBytes:       config.Size(16 * 1024 * 1024),
		CollectStatus:        true,
		ClientConfig:         tls.ClientConfig{Enable: &enabled},
	}
}

func init() {
	inputs.Add("keba_datarecorder", func() telegraf.Input { return newDatarecorder() })
}
