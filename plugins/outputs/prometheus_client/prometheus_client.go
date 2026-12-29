//go:generate ../../../tools/readme_config_includer/generator
package prometheus_client

import (
	"context"
	"crypto/tls"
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

	"github.com/mdlayher/vsock"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	dto "github.com/prometheus/client_model/go"
	"google.golang.org/protobuf/proto"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
	common_tls "github.com/influxdata/telegraf/plugins/common/tls"
	"github.com/influxdata/telegraf/plugins/outputs"
	"github.com/influxdata/telegraf/plugins/outputs/prometheus_client/v1"
	"github.com/influxdata/telegraf/plugins/outputs/prometheus_client/v2"
	serializers_prometheus "github.com/influxdata/telegraf/plugins/serializers/prometheus"
)

//go:embed sample.conf
var sampleConfig string

const (
	defaultListen               = ":9273"
	defaultPath                 = "/metrics"
	defaultExpirationInterval   = config.Duration(60 * time.Second)
	defaultReadTimeout          = 10 * time.Second
	defaultWriteTimeout         = 10 * time.Second
	defaultNameSanitization     = "legacy"
	defaultGoCollectorNamespace = "telegraf_agent"
)

type Collector interface {
	Describe(ch chan<- *prometheus.Desc)
	Collect(ch chan<- prometheus.Metric)
	Add(metrics []telegraf.Metric) error
}

type staticGatherer []*dto.MetricFamily

func (g staticGatherer) Gather() ([]*dto.MetricFamily, error) {
	return g, nil
}

type collisionAwareGatherer struct {
	application prometheus.Gatherer
	goCollector prometheus.Gatherer
	namespace   string
}

// hasFamilyCollision mirrors the registry's checks for Prometheus summary and
// histogram component names, in addition to exact metric family names.
func hasFamilyCollision(family *dto.MetricFamily, applicationFamilies map[string]*dto.MetricFamily) bool {
	name := family.GetName()
	if _, found := applicationFamilies[name]; found {
		return true
	}

	switch family.GetType() {
	case dto.MetricType_SUMMARY:
		if _, found := applicationFamilies[name+"_count"]; found {
			return true
		}
		if _, found := applicationFamilies[name+"_sum"]; found {
			return true
		}
	case dto.MetricType_HISTOGRAM:
		if _, found := applicationFamilies[name+"_count"]; found {
			return true
		}
		if _, found := applicationFamilies[name+"_sum"]; found {
			return true
		}
		if _, found := applicationFamilies[name+"_bucket"]; found {
			return true
		}
	}

	nameWithoutSuffix := ""
	switch {
	case strings.HasSuffix(name, "_count"):
		nameWithoutSuffix = name[:len(name)-6]
	case strings.HasSuffix(name, "_sum"):
		nameWithoutSuffix = name[:len(name)-4]
	case strings.HasSuffix(name, "_bucket"):
		nameWithoutSuffix = name[:len(name)-7]
	}
	if nameWithoutSuffix == "" {
		return false
	}

	applicationFamily, found := applicationFamilies[nameWithoutSuffix]
	if !found {
		return false
	}
	switch applicationFamily.GetType() {
	case dto.MetricType_SUMMARY:
		return !strings.HasSuffix(name, "_bucket")
	case dto.MetricType_HISTOGRAM:
		return true
	default:
		return false
	}
}

func (g *collisionAwareGatherer) Gather() ([]*dto.MetricFamily, error) {
	applicationFamilies, applicationErr := g.application.Gather()
	goFamilies, goErr := g.goCollector.Gather()

	if g.namespace != "" && len(applicationFamilies) > 0 && len(goFamilies) > 0 {
		applicationFamiliesByName := make(map[string]*dto.MetricFamily, len(applicationFamilies))
		for _, family := range applicationFamilies {
			applicationFamiliesByName[family.GetName()] = family
		}

		// Reserved names include both application and built-in families. A
		// prefix that resolves the original collision must not introduce an
		// exact or summary/histogram-suffix collision somewhere else.
		reservedFamilies := make(map[string]*dto.MetricFamily, len(applicationFamiliesByName)+len(goFamilies))
		for name, family := range applicationFamiliesByName {
			reservedFamilies[name] = family
		}
		for _, family := range goFamilies {
			reservedFamilies[family.GetName()] = family
		}
		for i, family := range goFamilies {
			if !hasFamilyCollision(family, applicationFamiliesByName) {
				continue
			}
			prefixed := proto.Clone(family).(*dto.MetricFamily)
			prefixed.Name = proto.String(g.namespace + "_" + family.GetName())
			for hasFamilyCollision(prefixed, reservedFamilies) {
				prefixed.Name = proto.String(prefixed.GetName() + "_")
			}
			goFamilies[i] = prefixed
			reservedFamilies[prefixed.GetName()] = prefixed
		}
	}

	families, mergeErr := (prometheus.Gatherers{
		staticGatherer(applicationFamilies),
		staticGatherer(goFamilies),
	}).Gather()
	return families, errors.Join(applicationErr, goErr, mergeErr)
}

type PrometheusClient struct {
	Listen               string                             `toml:"listen"`
	ReadTimeout          config.Duration                    `toml:"read_timeout"`
	WriteTimeout         config.Duration                    `toml:"write_timeout"`
	MetricVersion        int                                `toml:"metric_version"`
	BasicUsername        string                             `toml:"basic_username"`
	BasicPassword        config.Secret                      `toml:"basic_password"`
	IPRange              []string                           `toml:"ip_range"`
	ExpirationInterval   config.Duration                    `toml:"expiration_interval"`
	Path                 string                             `toml:"path"`
	CollectorsExclude    []string                           `toml:"collectors_exclude"`
	GoCollectorNamespace string                             `toml:"gocollector_namespace"`
	StringAsLabel        bool                               `toml:"string_as_label"`
	ExportTimestamp      bool                               `toml:"export_timestamp"`
	TypeMappings         serializers_prometheus.MetricTypes `toml:"metric_types"`
	NameSanitization     string                             `toml:"name_sanitization"`
	HTTPHeaders          map[string]*config.Secret          `toml:"http_headers"`
	Log                  telegraf.Logger                    `toml:"-"`

	common_tls.ServerConfig

	server    *http.Server
	url       *url.URL
	collector Collector
	wg        sync.WaitGroup
}

func (*PrometheusClient) SampleConfig() string {
	return sampleConfig
}

func (p *PrometheusClient) Init() error {
	defaultCollectors := map[string]bool{
		"gocollector": true,
		"process":     true,
	}
	for _, collector := range p.CollectorsExclude {
		delete(defaultCollectors, collector)
	}

	registry := prometheus.NewRegistry()
	goRegistry := prometheus.NewRegistry()
	for collector := range defaultCollectors {
		switch collector {
		case "gocollector":
			err := goRegistry.Register(collectors.NewGoCollector())
			if err != nil {
				return err
			}
		case "process":
			err := registry.Register(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("unrecognized collector %s", collector)
		}
	}

	switch p.NameSanitization {
	case "":
		p.NameSanitization = defaultNameSanitization
	case "legacy", "utf8":
		// Valid sanitization modes.
	default:
		return fmt.Errorf("invalid name_sanitization %q: must be \"legacy\" or \"utf8\"", p.NameSanitization)
	}

	if err := p.TypeMappings.Init(); err != nil {
		return err
	}

	switch p.MetricVersion {
	default:
		fallthrough
	case 1:
		p.collector = v1.NewCollector(
			time.Duration(p.ExpirationInterval),
			p.StringAsLabel,
			p.ExportTimestamp,
			p.TypeMappings,
			p.Log,
			p.NameSanitization,
		)
		err := registry.Register(p.collector)
		if err != nil {
			return err
		}
	case 2:
		p.collector = v2.NewCollector(
			time.Duration(p.ExpirationInterval),
			p.StringAsLabel,
			p.ExportTimestamp,
			p.TypeMappings,
			p.NameSanitization,
		)
		err := registry.Register(p.collector)
		if err != nil {
			return err
		}
	}

	ipRange := make([]*net.IPNet, 0, len(p.IPRange))
	for _, cidr := range p.IPRange {
		_, ipNet, err := net.ParseCIDR(cidr)
		if err != nil {
			return fmt.Errorf("error parsing ip_range: %w", err)
		}

		ipRange = append(ipRange, ipNet)
	}

	psecret, err := p.BasicPassword.Get()
	if err != nil {
		return err
	}
	password := psecret.String()
	psecret.Destroy()

	authHandler := internal.BasicAuthHandler(p.BasicUsername, password, "prometheus", onAuthError)
	rangeHandler := internal.IPRangeHandler(ipRange, onError)
	var gatherer prometheus.Gatherer = registry
	if defaultCollectors["gocollector"] {
		gatherer = &collisionAwareGatherer{
			application: registry,
			goCollector: goRegistry,
			namespace:   p.GoCollectorNamespace,
		}
	}
	promHandler := promhttp.HandlerFor(gatherer, promhttp.HandlerOpts{ErrorHandling: promhttp.ContinueOnError})
	landingPageHandler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte("Telegraf Output Plugin: Prometheus Client "))
		if err != nil {
			p.Log.Errorf("Error occurred when writing HTTP reply: %v", err)
		}
	})

	mux := http.NewServeMux()
	if p.Path == "" {
		p.Path = "/metrics"
	}
	mux.Handle(p.Path, p.headerHandler(authHandler(rangeHandler(promHandler))))
	mux.Handle("/", p.headerHandler(authHandler(rangeHandler(landingPageHandler))))

	tlsConfig, err := p.TLSConfig()
	if err != nil {
		return err
	}

	if p.ReadTimeout < config.Duration(time.Second) {
		p.ReadTimeout = config.Duration(defaultReadTimeout)
	}
	if p.WriteTimeout < config.Duration(time.Second) {
		p.WriteTimeout = config.Duration(defaultWriteTimeout)
	}

	p.server = &http.Server{
		Addr:         p.Listen,
		Handler:      mux,
		TLSConfig:    tlsConfig,
		ReadTimeout:  time.Duration(p.ReadTimeout),
		WriteTimeout: time.Duration(p.WriteTimeout),
	}

	return nil
}

func (p *PrometheusClient) listenTCP(host string) (net.Listener, error) {
	if p.server.TLSConfig != nil {
		return tls.Listen("tcp", host, p.server.TLSConfig)
	}
	return net.Listen("tcp", host)
}

func listenVsock(host string) (net.Listener, error) {
	cidStr, portStr, err := net.SplitHostPort(host)
	if err != nil {
		return nil, err
	}
	port, err := strconv.ParseUint(portStr, 10, 32)
	if err != nil {
		return nil, err
	}

	// The documented address carries no CID (vsock://:9273) and binding the
	// local context ID is right for it. An address that does name one had it
	// discarded, so the listener came up on this machine's CID instead and a
	// scraper addressing the configured one never reached it.
	if cidStr == "" {
		return vsock.Listen(uint32(port), nil)
	}

	cid, err := strconv.ParseUint(cidStr, 10, 32)
	if err != nil {
		return nil, fmt.Errorf("failed to parse CID %s: %w", cidStr, err)
	}
	listener, err := vsock.ListenContextID(uint32(cid), uint32(port), nil)
	if err != nil {
		return nil, fmt.Errorf("listening on CID %d failed: %w", cid, err)
	}
	return listener, nil
}

func (p *PrometheusClient) listen() (net.Listener, error) {
	u, err := url.ParseRequestURI(p.Listen)
	// fallback to legacy way
	if err != nil {
		return p.listenTCP(p.Listen)
	}
	switch strings.ToLower(u.Scheme) {
	case "", "tcp", "http":
		return p.listenTCP(u.Host)
	case "vsock":
		return listenVsock(u.Host)
	default:
		return p.listenTCP(u.Host)
	}
}

func (p *PrometheusClient) Connect() error {
	listener, err := p.listen()
	if err != nil {
		return err
	}

	scheme := "http"
	if p.server.TLSConfig != nil {
		scheme = "https"
	}

	p.url = &url.URL{
		Scheme: scheme,
		Host:   listener.Addr().String(),
		Path:   p.Path,
	}

	p.Log.Infof("Listening on %s", p.URL())

	p.wg.Go(func() {
		err := p.server.Serve(listener)
		if err != nil && err != http.ErrServerClosed {
			p.Log.Errorf("Server error: %v", err)
		}
	})

	return nil
}

func (p *PrometheusClient) headerHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for key, secret := range p.HTTPHeaders {
			value, err := secret.Get()
			if err == nil {
				w.Header().Set(key, value.String())
				value.Destroy()
			}
		}
		next.ServeHTTP(w, r)
	})
}

func onAuthError(_ http.ResponseWriter) {
}

func onError(rw http.ResponseWriter, code int) {
	http.Error(rw, http.StatusText(code), code)
}

// URL returns the address the plugin is listening on.  If not listening
// an empty string is returned.
func (p *PrometheusClient) URL() string {
	if p.url != nil {
		return p.url.String()
	}
	return ""
}

func (p *PrometheusClient) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	err := p.server.Shutdown(ctx)
	p.wg.Wait()
	p.url = nil
	prometheus.Unregister(p.collector)
	return err
}

func (p *PrometheusClient) Write(metrics []telegraf.Metric) error {
	return p.collector.Add(metrics)
}

func init() {
	outputs.Add("prometheus_client", func() telegraf.Output {
		return &PrometheusClient{
			Listen:               defaultListen,
			Path:                 defaultPath,
			ExpirationInterval:   defaultExpirationInterval,
			StringAsLabel:        true,
			NameSanitization:     defaultNameSanitization,
			GoCollectorNamespace: defaultGoCollectorNamespace,
		}
	})
}
