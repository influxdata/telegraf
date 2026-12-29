// Package iggy holds what the Iggy plugins share.
package iggy

import (
	"errors"
	"fmt"
	"net"

	"github.com/influxdata/telegraf/config"
)

// Config is the part of the settings that every Iggy plugin has.
type Config struct {
	Address            string        `toml:"address"`
	Username           config.Secret `toml:"username"`
	Password           config.Secret `toml:"password"`
	Token              config.Secret `toml:"token"`
	TLSEnable          bool          `toml:"tls_enable"`
	TLSCA              string        `toml:"tls_ca"`
	TLSServerName      string        `toml:"tls_server_name"`
	InsecureSkipVerify bool          `toml:"insecure_skip_verify"`
	Stream             string        `toml:"stream"`
	CreateTopics       bool          `toml:"create_topics"`
	Partitions         uint32        `toml:"partitions"`
}

// DefaultConfig returns the settings of a plugin that sets none.
func DefaultConfig() Config {
	return Config{Address: "localhost:8090", Stream: "telegraf", CreateTopics: true, Partitions: 1}
}

// Check reports settings that cannot work.
func (c *Config) Check() error {
	if _, _, err := net.SplitHostPort(c.Address); err != nil {
		return fmt.Errorf("address must be host:port: %w", err)
	}
	user := !c.Username.Empty() || !c.Password.Empty()
	switch {
	case user && !c.Token.Empty():
		return errors.New("set either username and password or token, not both")
	case !user && c.Token.Empty():
		return errors.New("username and password or token is required")
	case user && (c.Username.Empty() || c.Password.Empty()):
		return errors.New("username and password must be set together")
	}
	if !c.TLSEnable && (c.TLSCA != "" || c.TLSServerName != "" || c.InsecureSkipVerify) {
		// Without this check the password would go out in the clear unnoticed.
		return errors.New("the TLS settings need tls_enable")
	}
	if c.Stream == "" {
		return errors.New("stream must not be empty")
	}
	if c.CreateTopics && c.Partitions == 0 {
		return errors.New("partitions must be at least 1")
	}
	return nil
}
