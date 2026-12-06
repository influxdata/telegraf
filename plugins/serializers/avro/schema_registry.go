package avro

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type schemaRegistry struct {
	url    *url.URL
	client *http.Client
	cache  map[uint32]*recordEncoder
}

func (s *Serializer) newRegistry() (*schemaRegistry, error) {
	u, err := url.Parse(s.SchemaRegistry)
	if err != nil {
		return nil, errors.New("invalid avro_schema_registry URL")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("avro_schema_registry must be an HTTP(S) URL without query or fragment")
	}
	tlsConfig, err := s.SchemaRegistryTLS.TLSConfig()
	if err != nil {
		return nil, fmt.Errorf("creating schema registry TLS configuration failed: %w", err)
	}
	timeout := time.Duration(s.SchemaRegistryTimeout)
	if timeout < 0 {
		return nil, errors.New("avro_schema_registry_timeout must not be negative")
	}
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	return &schemaRegistry{
		url:    u,
		client: &http.Client{Transport: transport, Timeout: timeout},
		cache:  make(map[uint32]*recordEncoder),
	}, nil
}

// Configured IDs are immutable. Resolve and cache codecs during Init, so the
// serialization path does not depend on registry availability or a mutex.
func (r *schemaRegistry) codec(id uint32, _ string) (*recordEncoder, error) {
	if codec, ok := r.cache[id]; ok {
		return codec, nil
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
	codec, err := recordCodec(response.Schema)
	if err != nil {
		return nil, fmt.Errorf("compiling schema %d failed: %w", id, err)
	}
	r.cache[id] = codec
	return codec, nil
}
