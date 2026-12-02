package keba_datarecorder

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/influxdata/telegraf/config"
)

const maxLoginResponseSize = 64 * 1024

type remoteError struct {
	operation string
	status    int
	key       string
}

func (e *remoteError) Error() string {
	if e.key == "" {
		return fmt.Sprintf("%q failed with status %d", boundedRemoteName(e.operation), e.status)
	}
	return fmt.Sprintf("%q failed with status %d (%s)", boundedRemoteName(e.operation), e.status, e.key)
}

func (d *Datarecorder) login(ctx context.Context) (config.Secret, error) {
	username, err := d.Username.Get()
	if err != nil {
		return config.Secret{}, fmt.Errorf("resolving username failed: %w", err)
	}
	defer username.Destroy()
	if username.Size() == 0 {
		return config.Secret{}, errors.New("resolved username is empty")
	}
	password, err := d.Password.Get()
	if err != nil {
		return config.Secret{}, fmt.Errorf("resolving password failed: %w", err)
	}
	defer password.Destroy()
	body, err := json.Marshal(struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}{username.TemporaryString(), password.TemporaryString()})
	if err != nil {
		return config.Secret{}, fmt.Errorf("encoding login failed: %w", err)
	}
	defer clear(body)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, d.loginURL, bytes.NewReader(body))
	if err != nil {
		return config.Secret{}, fmt.Errorf("creating login request failed: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := d.http.Do(request)
	if err != nil {
		return config.Secret{}, fmt.Errorf("login request failed: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	content, err := io.ReadAll(io.LimitReader(response.Body, maxLoginResponseSize+1))
	if err != nil {
		return config.Secret{}, fmt.Errorf("reading login response failed: %w", err)
	}
	defer clear(content)
	if len(content) > maxLoginResponseSize {
		return config.Secret{}, errors.New("login response exceeds 64KiB")
	}
	if response.StatusCode != http.StatusOK {
		var detail struct {
			Error struct {
				Key string `json:"key"`
			} `json:"error"`
		}
		if err := json.Unmarshal(content, &detail); err != nil {
			return config.Secret{}, &remoteError{operation: "login", status: response.StatusCode}
		}
		return config.Secret{}, &remoteError{
			operation: "login", status: response.StatusCode, key: safeErrorKey(detail.Error.Key),
		}
	}
	var result struct {
		AccessToken     *string `json:"access_token"`
		TokenType       *string `json:"token_type"`
		PasswordExpired *bool   `json:"password_expired"`
	}
	if err := json.Unmarshal(content, &result); err != nil {
		return config.Secret{}, errors.New("invalid login JSON response")
	}
	if result.PasswordExpired != nil && *result.PasswordExpired {
		return config.Secret{}, errors.New("device password is expired; operator action is required")
	}
	if result.AccessToken == nil || *result.AccessToken == "" ||
		result.TokenType == nil || !strings.EqualFold(*result.TokenType, "bearer") {
		return config.Secret{}, errors.New("login requires an access_token and bearer token_type")
	}
	return config.NewSecret([]byte(*result.AccessToken)), nil
}

func safeErrorKey(key string) string {
	for _, character := range key {
		if (character < 'a' || character > 'z') &&
			(character < '0' || character > '9') && character != '_' {
			return ""
		}
	}
	if len(key) > 128 {
		return ""
	}
	return key
}

func boundedRemoteName(value string) string {
	if len(value) > 256 {
		return value[:256] + "..."
	}
	return value
}
