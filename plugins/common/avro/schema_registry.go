package avro

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/linkedin/goavro/v2"
)

// SchemaAndCodec keeps a schema with its binary and Avro-JSON decoder.
type SchemaAndCodec struct {
	Schema string
	Codec  *goavro.Codec
}

// SchemaRegistry resolves immutable schema IDs on demand and caches successes.
type SchemaRegistry struct {
	url    *url.URL
	client *http.Client
	cache  map[uint32]*SchemaAndCodec
	mu     sync.RWMutex
}

// NewSchemaRegistry validates connection settings without contacting the registry.
func NewSchemaRegistry(addr, caCertPath string, timeout time.Duration) (*SchemaRegistry, error) {
	u, err := url.Parse(addr)
	if err != nil {
		return nil, fmt.Errorf("parsing registry URL failed: %w", err)
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("avro_schema_registry must be an HTTP(S) URL without query or fragment")
	}
	var tlsCfg *tls.Config
	if caCertPath != "" {
		caCert, err := os.ReadFile(caCertPath)
		if err != nil {
			return nil, err
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(caCert) {
			return nil, errors.New("schema registry certificate contains no certificates")
		}
		tlsCfg = &tls.Config{RootCAs: roots}
	}
	return &SchemaRegistry{
		url: u,
		client: &http.Client{
			Transport: &http.Transport{TLSClientConfig: tlsCfg, MaxIdleConns: 10, IdleConnTimeout: 90 * time.Second},
			Timeout:   timeout,
		},
		cache: make(map[uint32]*SchemaAndCodec),
	}, nil
}

// GetSchemaAndCodec fetches a schema once; failed lookups can be retried.
func (r *SchemaRegistry) GetSchemaAndCodec(id uint32) (*SchemaAndCodec, error) {
	r.mu.RLock()
	cached := r.cache[id]
	r.mu.RUnlock()
	if cached != nil {
		return cached, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if cached := r.cache[id]; cached != nil {
		return cached, nil
	}
	u := r.url.JoinPath("schemas", "ids", strconv.FormatUint(uint64(id), 10))
	resp, err := r.client.Get(u.String())
	if err != nil {
		return nil, fmt.Errorf("fetching schema %d failed: %w", id, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetching schema %d returned HTTP %d", id, resp.StatusCode)
	}
	var response struct {
		Schema     string `json:"schema"`
		SchemaType string `json:"schemaType"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&response); err != nil {
		return nil, fmt.Errorf("decoding schema %d failed: %w", id, err)
	}
	if response.SchemaType != "" && !strings.EqualFold(response.SchemaType, "AVRO") {
		return nil, fmt.Errorf("schema %d is not Avro", id)
	}
	codec, err := goavro.NewCodec(response.Schema)
	if err != nil {
		return nil, fmt.Errorf("compiling schema %d failed: %w", id, err)
	}
	result := &SchemaAndCodec{Schema: response.Schema, Codec: codec}
	r.cache[id] = result
	return result, nil
}
