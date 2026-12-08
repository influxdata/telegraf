package avro

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/linkedin/goavro/v2"

	"github.com/influxdata/telegraf"
	"github.com/influxdata/telegraf/config"
	commonavro "github.com/influxdata/telegraf/plugins/common/avro"
	"github.com/influxdata/telegraf/plugins/serializers"
)

type Serializer struct {
	Schema                string          `toml:"avro_schema"`
	SchemaID              uint32          `toml:"avro_schema_id"`
	SchemaRegistry        string          `toml:"avro_schema_registry"`
	CaCertPath            string          `toml:"avro_schema_registry_cert"`
	SchemaRegistryTimeout config.Duration `toml:"avro_schema_registry_timeout"`
	MeasurementField      string          `toml:"avro_measurement_field"`
	Timestamp             string          `toml:"avro_timestamp"`
	TimestampFormat       string          `toml:"avro_timestamp_format"`

	valueCodec *recordEncoder
	registry   *commonavro.SchemaRegistry
	mu         sync.Mutex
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
		if s.Schema != "" {
			return errors.New("avro_schema_registry cannot be combined with inline schemas")
		}
		if s.SchemaID == 0 {
			return errors.New("avro_schema_id is required with avro_schema_registry")
		}
		timeout := time.Duration(s.SchemaRegistryTimeout)
		if timeout < 0 {
			return errors.New("avro_schema_registry_timeout must not be negative")
		}
		if timeout == 0 {
			timeout = 5 * time.Second
		}
		registry, err := commonavro.NewSchemaRegistry(s.SchemaRegistry, s.CaCertPath, timeout)
		if err != nil {
			return err
		}
		s.registry = registry
		s.valueCodec = nil
		return nil
	}
	if s.Schema == "" {
		return errors.New("avro_schema or avro_schema_registry is required")
	}
	codec, err := recordCodec(s.Schema)
	if err != nil {
		return fmt.Errorf("loading Avro schema failed: %w", err)
	}
	s.valueCodec = codec
	s.registry = nil
	return nil
}

func (s *Serializer) encoder() (*recordEncoder, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.valueCodec != nil {
		return s.valueCodec, nil
	}
	schema, err := s.registry.GetSchemaAndCodec(s.SchemaID)
	if err != nil {
		return nil, fmt.Errorf("loading Avro schema failed: %w", err)
	}
	codec, err := recordCodec(schema.Schema)
	if err != nil {
		return nil, fmt.Errorf("loading Avro schema failed: %w", err)
	}
	s.valueCodec = codec
	return codec, nil
}

func (s *Serializer) Serialize(m telegraf.Metric) ([]byte, error) {
	codec, err := s.encoder()
	if err != nil {
		return nil, err
	}
	return s.encode(codec, s.SchemaID, m)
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
