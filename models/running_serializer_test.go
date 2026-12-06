package models_test

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/metric"
	"github.com/influxdata/telegraf/models"
)

type plainSerializer struct{}

func (*plainSerializer) Serialize(telegraf.Metric) ([]byte, error) { return []byte("value"), nil }
func (*plainSerializer) SerializeBatch([]telegraf.Metric) ([]byte, error) {
	return []byte("batch"), nil
}

type keyedSerializer struct {
	plainSerializer
	key []byte
	err error
}

func (s *keyedSerializer) SerializeKey(telegraf.Metric) ([]byte, error) { return s.key, s.err }

func TestRunningSerializerKeys(t *testing.T) {
	errKey := errors.New("key encoding failed")
	for _, tt := range []struct {
		name       string
		serializer telegraf.Serializer
		key        []byte
		err        error
	}{
		{"no key interface", &plainSerializer{}, nil, nil},
		{"encoded key", &keyedSerializer{key: []byte("key")}, []byte("key"), nil},
		{"explicit empty key", &keyedSerializer{key: make([]byte, 0)}, make([]byte, 0), nil},
		{"key error", &keyedSerializer{err: errKey}, nil, errKey},
	} {
		t.Run(tt.name, func(t *testing.T) {
			wrapped := models.NewRunningSerializer(tt.serializer, &models.SerializerConfig{DataFormat: "key-test", Parent: "test", Alias: t.Name()})
			m := metric.New("test", nil, map[string]any{"value": int64(1)}, time.Unix(1, 0))
			value, err := wrapped.Serialize(m)
			require.NoError(t, err)
			key, err := wrapped.SerializeKey(m)
			require.ErrorIs(t, err, tt.err)
			require.Equal(t, tt.key, key)
			require.Equal(t, int64(1), wrapped.MetricsSerialized.Get())
			require.Equal(t, int64(len(value)+len(key)), wrapped.BytesSerialized.Get())
		})
	}
}
