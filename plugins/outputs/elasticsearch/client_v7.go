package elasticsearch

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/elastic/go-elasticsearch/v7"
	"github.com/elastic/go-elasticsearch/v7/estransport"

	"github.com/influxdata/telegraf"
)

type clientV7 struct {
	client          *elasticsearch.Client
	log             telegraf.Logger
	cancelDiscovery context.CancelFunc
	discoveryWG     sync.WaitGroup
}

func (a *Elasticsearch) newClientV7() (client, error) {
	transport := a.newRoundTripper()
	transport.bypassProductCheck = true
	c, err := elasticsearch.NewClient(elasticsearch.Config{
		Addresses: a.URLs,
		Header:    a.clientHeaders(),
		Transport: transport,
		// Telegraf owns write retries; replaying a bulk request can duplicate documents.
		DisableRetry:        true,
		CompressRequestBody: a.EnableGzip,
		ConnectionPoolFunc:  preserveConnectionPool(estransport.NewConnectionPool),
	})
	if err != nil {
		return nil, err
	}
	client := &clientV7{client: c, log: a.Log}
	if a.EnableSniffer && a.HealthCheckInterval > 0 {
		if err := c.DiscoverNodes(); err != nil {
			return nil, fmt.Errorf("discovering Elasticsearch nodes failed: %w", err)
		}

		// The discovery API accepts no context, so in-flight calls cannot be canceled.
		ctx, cancel := context.WithCancel(context.Background())
		client.cancelDiscovery = cancel
		client.discoveryWG.Go(func() {
			startDiscovery(ctx, time.Duration(a.HealthCheckInterval), c.DiscoverNodes, a.Log)
		})
	}
	return client, nil
}

func (c *clientV7) close() {
	if c.cancelDiscovery != nil {
		c.cancelDiscovery()
		c.discoveryWG.Wait()
	}
}

func (c *clientV7) bulk(ctx context.Context, documents []document) error {
	body, err := encodeBulk(documents, "")
	if err != nil {
		return fmt.Errorf("error sending bulk request to Elasticsearch: %w", err)
	}
	res, err := c.client.Bulk(body, c.client.Bulk.WithContext(ctx))
	if err != nil {
		return fmt.Errorf("error sending bulk request to Elasticsearch: %w", err)
	}
	defer res.Body.Close()
	return checkBulkResponse(res.StatusCode, res.Body, c.log)
}

func (c *clientV7) templateExists(ctx context.Context, name string) (bool, error) {
	res, err := c.client.Indices.ExistsTemplate([]string{name}, c.client.Indices.ExistsTemplate.WithContext(ctx))
	if err != nil {
		return false, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return false, nil
	}
	if err := checkForError(res.StatusCode, res.Body); err != nil {
		return false, err
	}
	return true, nil
}

func (c *clientV7) putTemplate(ctx context.Context, name, body string) error {
	res, err := c.client.Indices.PutTemplate(name, strings.NewReader(body), c.client.Indices.PutTemplate.WithContext(ctx))
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if err := checkForError(res.StatusCode, res.Body); err != nil {
		return err
	}
	var response templateResponse
	if err := json.NewDecoder(res.Body).Decode(&response); err != nil {
		return fmt.Errorf("decoding message body failed: %w", err)
	}
	return nil
}
