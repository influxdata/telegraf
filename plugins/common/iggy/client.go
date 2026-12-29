package iggy

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/apache/iggy/foreign/go/client"
	"github.com/apache/iggy/foreign/go/client/tcp"
	iggcon "github.com/apache/iggy/foreign/go/contracts"
	ierror "github.com/apache/iggy/foreign/go/errors"
)

// settleTimeout bounds finding the outcome of an operation after its own
// context ended.
const settleTimeout = 5 * time.Second

// Connect connects and signs in. The SDK reconnects a client that connected once.
func Connect(ctx context.Context, c *Config) (iggcon.Client, error) {
	options := []tcp.Option{tcp.WithServerAddress(c.Address)}
	if c.TLSEnable {
		tlsOptions := []tcp.TLSOption{tcp.WithTLSValidateCertificate(!c.InsecureSkipVerify)}
		if c.TLSCA != "" {
			tlsOptions = append(tlsOptions, tcp.WithTLSCAFile(c.TLSCA))
		}
		if c.TLSServerName != "" {
			tlsOptions = append(tlsOptions, tcp.WithTLSDomain(c.TLSServerName))
		}
		options = append(options, tcp.WithTLS(tlsOptions...))
	}
	cli, err := client.NewIggyClient(client.WithTcp(options...))
	if err != nil {
		return nil, fmt.Errorf("cannot create the Iggy client: %w", err)
	}
	if err := cli.Connect(ctx); err != nil {
		_ = cli.Close()
		return nil, fmt.Errorf("cannot connect to Iggy at %s: %w", c.Address, err)
	}
	err = signIn(ctx, cli, c)
	if err != nil {
		_ = cli.Close()
		return nil, fmt.Errorf("cannot sign in to Iggy at %s: %w", c.Address, err)
	}
	return cli, nil
}

func signIn(ctx context.Context, cli iggcon.Client, c *Config) error {
	if !c.Token.Empty() {
		token, err := c.Token.Get()
		if err != nil {
			return fmt.Errorf("cannot get the token: %w", err)
		}
		defer token.Destroy()
		_, err = cli.LoginWithPersonalAccessToken(ctx, token.String())
		return err
	}
	username, err := c.Username.Get()
	if err != nil {
		return fmt.Errorf("cannot get the username: %w", err)
	}
	defer username.Destroy()
	password, err := c.Password.Get()
	if err != nil {
		return fmt.Errorf("cannot get the password: %w", err)
	}
	defer password.Destroy()
	_, err = cli.LoginUser(ctx, username.String(), password.String())
	return err
}

// TopicIDs are the identifiers of a stream and one of its topics.
type TopicIDs struct{ Stream, Topic iggcon.Identifier }

// EnsureTopic returns the identifiers of a topic. It looks the topic up first,
// so a user who may not create topics can use one that exists.
func EnsureTopic(ctx context.Context, cli iggcon.Client, c *Config, topic string) (ids TopicIDs, err error) {
	if ids.Stream, err = iggcon.NewIdentifier(c.Stream); err != nil {
		return ids, fmt.Errorf("invalid stream name %q: %w", c.Stream, err)
	}
	if ids.Topic, err = iggcon.NewIdentifier(topic); err != nil {
		return ids, fmt.Errorf("invalid topic name %q: %w", topic, err)
	}
	_, err = cli.GetTopic(ctx, ids.Stream, ids.Topic)
	if err == nil {
		return ids, nil
	}
	if !IsNotFound(err) || !c.CreateTopics {
		return ids, fmt.Errorf("cannot read the topic %q of stream %q: %w", topic, c.Stream, err)
	}
	_, err = cli.CreateStream(ctx, c.Stream, nil)
	if err = Settle(cli, err); err != nil && !errors.Is(err, ierror.ErrStreamNameAlreadyExists) {
		return ids, fmt.Errorf("cannot create the stream %q: %w", c.Stream, err)
	}
	partitions := c.Partitions
	_, err = cli.CreateTopic(ctx, ids.Stream, topic, &iggcon.TopicOptions{PartitionsCount: &partitions})
	if err = Settle(cli, err); err != nil && !errors.Is(err, ierror.ErrTopicNameAlreadyExists) {
		return ids, fmt.Errorf("cannot create the topic %q: %w", topic, err)
	}
	return ids, nil
}

// IsNotFound reports whether a stream or topic is missing.
func IsNotFound(err error) bool {
	for _, missing := range []error{
		ierror.ErrStreamIdNotFound, ierror.ErrStreamNameNotFound,
		ierror.ErrTopicIdNotFound, ierror.ErrTopicNameNotFound,
	} {
		if errors.Is(err, missing) {
			return true
		}
	}
	return false
}

// Settle finds the outcome of an operation whose reply was lost. The SDK blocks
// later operations of the same kind until the outcome is known. When it stays
// unknown, Settle gives the operation up and returns the error, so a retry can
// write the same message twice but never loses it.
func Settle(cli iggcon.Client, err error) error {
	var uncertain ierror.OperationUncertain
	if !errors.As(err, &uncertain) {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), settleTimeout)
	defer cancel()
	resolved := cli.ResolveOperation(ctx, uncertain.OperationID)
	if resolved != nil {
		cli.AbandonOperation(context.Background(), uncertain.OperationID) //nolint:errcheck // The caller gets the outcome that matters.
	}
	return resolved
}
