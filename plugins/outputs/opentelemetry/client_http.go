package opentelemetry

import (
	"bytes"
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"go.opentelemetry.io/collector/pdata/pmetric/pmetricotlp"
	"go.opentelemetry.io/collector/pdata/ptrace/ptraceotlp"

	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/internal"
)

type httpClient struct {
	httpClient   *http.Client
	url          string
	tracesURL    string
	encodingType string
	compress     string
	token        *config.Secret
	headers      map[string]string
}

func (h *httpClient) Connect(cfg *clientConfig) error {
	h.httpClient = &http.Client{}
	h.url = cfg.ServiceAddress
	tracesURL, err := traceServiceAddress(cfg.ServiceAddress)
	if err != nil {
		return err
	}
	h.tracesURL = tracesURL
	h.encodingType = cfg.Encoding
	h.compress = cfg.Compression
	h.token = cfg.Token
	h.headers = cfg.Headers

	proxyFunc, err := cfg.HTTPProxy.Proxy()
	if err != nil {
		return fmt.Errorf("creating proxy failed: %w", err)
	}

	tlsConfig, err := cfg.TLSConfig.TLSConfig()
	if err != nil {
		return err
	}

	// For coralogix, we enforce HTTP connection with TLS
	if tlsConfig == nil && cfg.CoralogixConfig != nil {
		tlsConfig = &tls.Config{}
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = tlsConfig
	transport.Proxy = proxyFunc
	h.httpClient.Transport = transport

	return nil
}

func traceServiceAddress(address string) (string, error) {
	u, err := url.Parse(address)
	if err != nil {
		return "", fmt.Errorf("parsing trace service address: %w", err)
	}
	path := strings.TrimSuffix(u.Path, "/")
	if !strings.HasSuffix(path, "/v1/metrics") {
		return address, nil
	}
	u.Path = strings.TrimSuffix(path, "/v1/metrics") + "/v1/traces"
	u.RawPath = ""
	return u.String(), nil
}

func (h *httpClient) ExportMetrics(ctx context.Context, request pmetricotlp.ExportRequest) (pmetricotlp.ExportResponse, error) {
	body, encoding, err := h.encode(request.MarshalProto, request.MarshalJSON)
	if err != nil {
		return pmetricotlp.NewExportResponse(), err
	}
	responseBytes, responseType, err := h.post(ctx, h.url, body, encoding)
	if err != nil {
		return pmetricotlp.NewExportResponse(), err
	}

	response := pmetricotlp.NewExportResponse()
	switch responseType {
	case "application/x-protobuf":
		err = response.UnmarshalProto(responseBytes)
	case "application/json":
		err = response.UnmarshalJSON(responseBytes)
	}
	if err != nil {
		return pmetricotlp.NewExportResponse(), err
	}
	return response, nil
}

func (h *httpClient) ExportTraces(ctx context.Context, request ptraceotlp.ExportRequest) (ptraceotlp.ExportResponse, error) {
	body, encoding, err := h.encode(request.MarshalProto, request.MarshalJSON)
	if err != nil {
		return ptraceotlp.NewExportResponse(), err
	}
	responseBytes, responseType, err := h.post(ctx, h.tracesURL, body, encoding)
	if err != nil {
		return ptraceotlp.NewExportResponse(), err
	}

	response := ptraceotlp.NewExportResponse()
	switch responseType {
	case "application/x-protobuf":
		err = response.UnmarshalProto(responseBytes)
	case "application/json":
		err = response.UnmarshalJSON(responseBytes)
	}
	if err != nil {
		return ptraceotlp.NewExportResponse(), err
	}
	return response, nil
}

func (h *httpClient) encode(marshalProto func() ([]byte, error), marshalJSON func() ([]byte, error)) ([]byte, string, error) {
	switch h.encodingType {
	case "protobuf":
		body, err := marshalProto()
		return body, "application/x-protobuf", err
	case "json":
		body, err := marshalJSON()
		return body, "application/json", err
	default:
		return nil, "", fmt.Errorf("unsupported content type '%s'", h.encodingType)
	}
}

func (h *httpClient) post(ctx context.Context, url string, body []byte, encoding string) ([]byte, string, error) {
	var reader io.Reader = bytes.NewReader(body)
	if h.compress != "" && h.compress != "none" {
		reader = internal.CompressWithGzip(reader)
		defer reader.(io.ReadCloser).Close()
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, reader)
	if err != nil {
		return nil, "", err
	}
	for key, value := range h.headers {
		request.Header.Set(key, value)
	}
	if h.token != nil && !h.token.Empty() {
		secret, err := h.token.Get()
		if err != nil {
			return nil, "", fmt.Errorf("getting token secret failed: %w", err)
		}
		request.Header.Set("Authorization", "Bearer "+secret.String())
		secret.Destroy()
	}

	request.Header.Set("Content-Type", encoding)
	request.Header.Set("User-Agent", userAgent)
	if h.compress != "" && h.compress != "none" {
		request.Header.Set("Content-Encoding", "gzip")
	}

	response, err := h.httpClient.Do(request)
	if err != nil {
		return nil, "", err
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, "", fmt.Errorf("received unexpected status: %s (%d)", http.StatusText(response.StatusCode), response.StatusCode)
	}
	responseBytes, err := io.ReadAll(io.LimitReader(response.Body, 64*1024))
	if err != nil {
		return nil, "", err
	}
	return responseBytes, response.Header.Get("Content-Type"), nil
}

func (h *httpClient) Close() error {
	h.httpClient.CloseIdleConnections()
	return nil
}
