package avro

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/linkedin/goavro/v2"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	"github.com/influxdata/telegraf/plugins/common/tls"
	"github.com/influxdata/telegraf/plugins/serializers"
)

type Serializer struct {
	Schema                string           `toml:"avro_schema"`
	SchemaID              uint32           `toml:"avro_schema_id"`
	KeySchema             string           `toml:"avro_key_schema"`
	KeySchemaID           uint32           `toml:"avro_key_schema_id"`
	SchemaRegistry        string           `toml:"avro_schema_registry"`
	SchemaRegistryTimeout config.Duration  `toml:"avro_schema_registry_timeout"`
	SchemaRegistryTLS     tls.ClientConfig `toml:"avro_schema_registry_tls"`
	MeasurementField      string           `toml:"avro_measurement_field"`
	Timestamp             string           `toml:"avro_timestamp"`
	TimestampFormat       string           `toml:"avro_timestamp_format"`

	valueCodec *recordEncoder
	keyCodec   *recordEncoder
	timeUnit   time.Duration
}

func (s *Serializer) Init() error {
	switch s.TimestampFormat {
	case "", "unix":
		s.timeUnit = time.Second
	case "unix_ms":
		s.timeUnit = time.Millisecond
	case "unix_us":
		s.timeUnit = time.Microsecond
	case "unix_ns":
		s.timeUnit = time.Nanosecond
	default:
		return fmt.Errorf("invalid avro_timestamp_format %q", s.TimestampFormat)
	}
	if s.MeasurementField != "" && s.MeasurementField == s.Timestamp {
		return errors.New("avro_measurement_field and avro_timestamp must differ")
	}
	if s.SchemaRegistry != "" {
		if s.Schema != "" || s.KeySchema != "" {
			return errors.New("avro_schema_registry cannot be combined with inline schemas")
		}
		if s.SchemaID == 0 {
			return errors.New("avro_schema_id is required with avro_schema_registry")
		}
	} else {
		if s.Schema == "" {
			return errors.New("avro_schema or avro_schema_registry is required")
		}
		if s.KeySchemaID != 0 && s.KeySchema == "" {
			return errors.New("avro_key_schema_id requires avro_key_schema")
		}
	}

	load := func(_ uint32, schema string) (*recordEncoder, error) {
		return recordCodec(schema)
	}
	if s.SchemaRegistry != "" {
		registry, err := s.newRegistry()
		if err != nil {
			return err
		}
		defer registry.client.CloseIdleConnections()
		load = registry.codec
	}
	codec, err := load(s.SchemaID, s.Schema)
	if err != nil {
		return fmt.Errorf("loading Avro value schema failed: %w", err)
	}
	s.valueCodec = codec
	s.keyCodec = nil
	if s.KeySchema != "" || s.KeySchemaID != 0 {
		s.keyCodec, err = load(s.KeySchemaID, s.KeySchema)
		if err != nil {
			return fmt.Errorf("loading Avro key schema failed: %w", err)
		}
	}
	return nil
}

func (s *Serializer) Serialize(m telegraf.Metric) ([]byte, error) {
	return s.encode(s.valueCodec, s.SchemaID, m)
}

// SerializeKey encodes the independently configured key, or returns nil to keep
// the output plugin's existing key selection.
func (s *Serializer) SerializeKey(m telegraf.Metric) ([]byte, error) {
	if s.keyCodec == nil {
		return nil, nil
	}
	return s.encode(s.keyCodec, s.KeySchemaID, m)
}

func (s *Serializer) SerializeBatch(metrics []telegraf.Metric) ([]byte, error) {
	if s.SchemaID != 0 && len(metrics) > 1 {
		return nil, errors.New("confluent wire format requires one metric per message; disable batch format")
	}
	buf := make([]byte, 0)
	for _, m := range metrics {
		encoded, err := s.Serialize(m)
		if err != nil {
			return nil, err
		}
		buf = append(buf, encoded...)
	}
	return buf, nil
}

func (s *Serializer) encode(encoder *recordEncoder, id uint32, m telegraf.Metric) ([]byte, error) {
	data := make(map[string]any, len(encoder.fields))
	for _, name := range encoder.fields {
		switch name {
		case s.MeasurementField:
			data[name] = m.Name()
		case s.Timestamp:
			switch s.timeUnit {
			case time.Second:
				data[name] = m.Time().Unix()
			case time.Millisecond:
				data[name] = m.Time().UnixMilli()
			case time.Microsecond:
				data[name] = m.Time().UnixMicro()
			case time.Nanosecond:
				data[name] = m.Time().UnixNano()
			}
		default:
			if value, ok := m.GetField(name); ok {
				data[name] = value
			} else if value, ok := m.GetTag(name); ok {
				data[name] = value
			}
		}
	}
	// Let goavro interpret schema types, defaults and unions instead of
	// maintaining a separate Avro type-conversion implementation here.
	text, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("encoding metric as JSON failed: %w", err)
	}
	native, _, err := encoder.codec.NativeFromTextual(text)
	if err != nil {
		return nil, fmt.Errorf("mapping metric to Avro schema failed: %w", err)
	}
	buf := make([]byte, 0)
	if id != 0 {
		buf = binary.BigEndian.AppendUint32(append(buf, 0), id)
	}
	buf, err = encoder.codec.BinaryFromNative(buf, native)
	if err != nil {
		return nil, fmt.Errorf("encoding Avro record failed: %w", err)
	}
	return buf, nil
}

type recordEncoder struct {
	codec  *goavro.Codec
	fields []string
}

func recordCodec(schema string) (*recordEncoder, error) {
	codec, err := goavro.NewCodecForStandardJSON(schema)
	if err != nil {
		return nil, err
	}
	var root struct {
		Type   string `json:"type"`
		Fields []struct {
			Name string `json:"name"`
		} `json:"fields"`
	}
	if err := json.Unmarshal([]byte(schema), &root); err != nil || root.Type != "record" {
		return nil, errors.New("avro schema must describe a record")
	}
	encoder := &recordEncoder{codec: codec, fields: make([]string, 0, len(root.Fields))}
	for _, field := range root.Fields {
		encoder.fields = append(encoder.fields, field.Name)
	}
	return encoder, nil
}

func init() {
	serializers.Add("avro", func() telegraf.Serializer { return &Serializer{} })
}
