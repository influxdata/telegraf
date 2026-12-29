package iggy

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf/config"
)

func TestCheck(t *testing.T) {
	secret := func(s string) config.Secret { return config.NewSecret([]byte(s)) }
	user := func(c *Config) { c.Username, c.Password = secret("iggy"), secret("iggy") }
	for _, tt := range []struct {
		name     string
		change   func(*Config)
		expected string
	}{
		{"user", user, ""},
		{"token", func(c *Config) { c.Token = secret("t") }, ""},
		{"tls", func(c *Config) { user(c); c.TLSEnable, c.InsecureSkipVerify = true, true }, ""},
		{"no port", func(c *Config) { user(c); c.Address = "iggy" }, "address must be host:port"},
		{"no auth", func(*Config) {}, "username and password or token is required"},
		{"both auth", func(c *Config) { user(c); c.Token = secret("t") }, "not both"},
		{"no password", func(c *Config) { c.Username = secret("iggy") }, "must be set together"},
		{"tls settings without tls", func(c *Config) { user(c); c.TLSCA = "ca.pem" }, "need tls_enable"},
		{"no stream", func(c *Config) { user(c); c.Stream = "" }, "stream must not be empty"},
		{"no partitions", func(c *Config) { user(c); c.Partitions = 0 }, "partitions must be at least 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := DefaultConfig()
			tt.change(&c)
			if tt.expected == "" {
				require.NoError(t, c.Check())
			} else {
				require.ErrorContains(t, c.Check(), tt.expected)
			}
		})
	}
}
