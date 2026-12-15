package keba_datarecorder

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/x/bsonx/bsoncore"
)

func TestRecordedTypesJSONAndBSON(t *testing.T) {
	packet := map[string]any{
		"topic": "profiles/Telemetry",
		"data": map[string]any{
			"columns": []any{
				map[string]any{"name": "sample_rec_no", "type": "uint32"},
				map[string]any{"name": "timestamp_us", "type": "uint64"},
				map[string]any{"name": "position", "type": "lreal"},
				map[string]any{"name": "enabled", "type": "bool"},
				map[string]any{"name": "counter", "type": "sint64"},
				map[string]any{"name": "unsigned", "type": "uint32"},
				map[string]any{"name": "date64", "type": "date64us"},
				map[string]any{"name": "time64", "type": "time64us"},
				map[string]any{"name": "tod64", "type": "tod64us"},
				map[string]any{"name": "dt64", "type": "dt64us"},
			},
			"samples": []any{[]any{
				int32(42), int64(1700000000123456), 12.5, false, int64(9007199254740993), int64(4294967295),
				int64(1758240000000000), int64(63700000), int64(43262700000), int64(1704067262700000),
			}},
		},
	}
	expected := map[string]any{
		"position": 12.5, "enabled": false, "counter": int64(9007199254740993),
		"unsigned": uint64(4294967295), "sample_rec_no": int64(42),
		"date64": uint64(1758240000000000), "time64": uint64(63700000),
		"tod64": uint64(43262700000), "dt64": uint64(1704067262700000),
	}
	for _, encoding := range []string{"json", "bson"} {
		t.Run(encoding, func(t *testing.T) {
			var payload []byte
			var err error
			kind := websocket.TextMessage
			if encoding == "bson" {
				kind = websocket.BinaryMessage
				payload, err = bson.Marshal(packet)
			} else {
				payload, err = json.Marshal(packet)
			}
			require.NoError(t, err)
			message, err := decodeMessage(kind, payload)
			require.NoError(t, err)
			data := message.data.(map[string]any)
			columns, err := decodeColumns(data["columns"])
			require.NoError(t, err)
			layout, err := compileLayout(columns, Profile{Name: "Telemetry"})
			require.NoError(t, err)
			row := data["samples"].([]any)[0].([]any)
			fields, timestamp, err := layout.metricFields(row)
			require.NoError(t, err)
			require.Equal(t, expected, fields)
			require.Equal(t, int64(1700000000123456000), timestamp.UnixNano())
		})
	}
	value, err := convertValue(json.Number("18446744073709551615"), "uint64")
	require.NoError(t, err)
	require.Equal(t, uint64(math.MaxUint64), value)
}

func TestUnsigned64BitPatternsJSONAndBSON(t *testing.T) {
	for _, typ := range []string{"uint64", "lword", "enum_uint64"} {
		for _, test := range []struct {
			name  string
			value uint64
		}{
			{"high-bit", uint64(1) << 63},
			{"device-lword", uint64(11915017572901889370)},
			{"maximum", uint64(math.MaxUint64)},
		} {
			t.Run(typ+"/"+test.name, func(t *testing.T) {
				for _, binary := range []bool{false, true} {
					var value any = test.value
					kind := websocket.TextMessage
					if binary {
						kind = websocket.BinaryMessage
						value = int64(test.value)
					}
					packet := map[string]any{
						"topic": "profiles/Telemetry",
						"data": map[string]any{
							"columns": []any{
								map[string]any{"name": "timestamp_us", "type": "uint64"},
								map[string]any{"name": "value", "type": typ},
							},
							"samples": []any{[]any{int64(1700000000123456), value}},
						},
					}
					var payload []byte
					var err error
					if binary {
						payload, err = bson.Marshal(packet)
					} else {
						payload, err = json.Marshal(packet)
					}
					require.NoError(t, err)
					message, err := decodeMessage(kind, payload)
					require.NoError(t, err)
					data := message.data.(map[string]any)
					columns, err := decodeColumns(data["columns"])
					require.NoError(t, err)
					layout, err := compileLayout(columns, Profile{Name: "Telemetry"})
					require.NoError(t, err)
					fields, _, err := layout.metricFields(data["samples"].([]any)[0].([]any))
					require.NoError(t, err)
					require.Equal(t, test.value, fields["value"])
				}
				_, err := convertValue(json.Number("-1"), typ)
				require.Error(t, err)
			})
		}
	}
}

func TestTemporal64MicrosecondBoundaries(t *testing.T) {
	for _, typ := range []string{"date64us", "time64us", "tod64us", "dt64us"} {
		t.Run(typ, func(t *testing.T) {
			for _, value := range []any{json.Number("0"), int64(0)} {
				actual, err := convertValue(value, typ)
				require.NoError(t, err)
				require.Equal(t, uint64(0), actual)
			}
			actual, err := convertValue(json.Number("18446744073709551615"), typ)
			require.NoError(t, err)
			require.Equal(t, uint64(math.MaxUint64), actual)
			for _, value := range []any{
				json.Number("-1"), int64(-1), json.Number("18446744073709551616"),
				json.Number("1.5"), float64(1), "1", false,
			} {
				_, err := convertValue(value, typ)
				require.Error(t, err)
			}
		})
	}
}

func TestSelectionNullsAndColumnTransitions(t *testing.T) {
	profile := Profile{
		Name: "Telemetry", Variables: []string{"enabled", "count"},
		FieldNames: map[string]string{"count": "parts"},
	}
	old, err := compileLayout([]column{
		{name: "sample_rec_no", typ: "uint32"}, {name: "timestamp_us", typ: "uint64"},
		{name: "ignored", typ: "future_type"}, {name: "enabled", typ: "bool"},
		{name: "count", typ: "uint16"},
	}, profile)
	require.NoError(t, err)
	fields, first, err := old.metricFields([]any{int32(1), int64(1700000000123456), "not converted", false, int32(0)})
	require.NoError(t, err)
	require.Equal(t, map[string]any{"enabled": false, "parts": uint64(0), "sample_rec_no": int64(1)}, fields)
	next, err := compileLayout([]column{
		{name: "count", typ: "uint16"}, {name: "enabled", typ: "bool"},
		{name: "timestamp_us", typ: "uint64"}, {name: "sample_rec_no", typ: "uint32"},
	}, profile)
	require.NoError(t, err)
	fields, second, err := next.metricFields([]any{nil, true, int64(1700000000123457), int32(2)})
	require.NoError(t, err)
	require.Equal(t, map[string]any{"enabled": true, "sample_rec_no": int64(2)}, fields)
	require.Equal(t, int64(1000), second.Sub(first).Nanoseconds())
	fields, _, err = next.metricFields([]any{nil, nil, int64(1700000000123458), int32(3)})
	require.NoError(t, err)
	require.Empty(t, fields)
}

func TestInvalidRowsAndAliases(t *testing.T) {
	base := []column{
		{name: "sample_rec_no", typ: "uint32"}, {name: "timestamp_us", typ: "uint64"},
		{name: "count", typ: "uint8"}, {name: "enabled", typ: "bool"},
	}
	layout, err := compileLayout(base, Profile{Name: "Telemetry"})
	require.NoError(t, err)
	for _, row := range [][]any{
		{int32(1), int64(1700000000123456), int32(1)},
		{int32(1), int64(1700000000123456), int32(256), true},
		{int32(1), int64(1700000000123456), int32(1), int32(1)},
		{int32(1), uint64(math.MaxUint64), int32(1), true},
		{int64(4294967296), int64(1700000000123456), int32(1), true},
	} {
		fields, _, err := layout.metricFields(row)
		require.Error(t, err)
		require.Nil(t, fields)
	}
	_, err = compileLayout(base[2:], Profile{Name: "Telemetry"})
	require.ErrorContains(t, err, "timestamp_us")
	conflicting, err := compileLayout(base, Profile{
		Name: "Telemetry", FieldNames: map[string]string{"count": "enabled"},
	})
	require.NoError(t, err)
	require.Error(t, conflicting.invalid)
	missing, err := compileLayout(base, Profile{Name: "Telemetry", Variables: []string{"absent"}})
	require.NoError(t, err)
	require.Error(t, missing.invalid)
	for _, test := range []struct {
		value any
		typ   string
	}{
		{json.Number("-1"), "uint64"},
		{json.Number("128"), "sint8"},
		{math.Inf(1), "lreal"},
		{int32(-1), "uint64"},
		{"2.1000000000", "time"},
	} {
		_, err := convertValue(test.value, test.typ)
		require.Error(t, err)
	}
}

func TestProtocolErrors(t *testing.T) {
	for _, packet := range []string{
		`null`, `{"response":1}`, `{"response":1,"status":200} {}`,
		`{"topic":42,"data":{}}`, `{"response":1.5,"status":200}`,
	} {
		_, err := decodeMessage(websocket.TextMessage, []byte(packet))
		require.Error(t, err)
	}
	packet, err := decodeMessage(websocket.TextMessage,
		[]byte(`{"topic":"connection","status":503,"error":{"key":"future_error"}}`))
	require.NoError(t, err)
	var remote *remoteError
	require.ErrorAs(t, packet.publicationError(), &remote)
	require.Equal(t, "future_error", remote.key)
}

func TestNumericAndTemporalConversionBoundaries(t *testing.T) {
	for _, test := range []struct {
		typ   string
		value any
		want  any
	}{
		{"sint16", json.Number("-32768"), int64(-32768)},
		{"sint8", uint64(127), int64(127)},
		{"sint32", int32(-12), int64(-12)},
		{"enum", int32(42), int64(42)},
		{"enum_uint16", json.Number("65535"), uint64(65535)},
		{"lreal", int32(12), float64(12)},
		{"real", int64(12), float64(12)},
		{"dt", "2.000000001", "2.000000001"},
	} {
		t.Run(test.typ, func(t *testing.T) {
			value, err := convertValue(test.value, test.typ)
			require.NoError(t, err)
			require.Equal(t, test.want, value)
		})
	}
	for _, test := range []struct {
		typ   string
		value any
	}{
		{"sint64", json.Number("9223372036854775808")},
		{"sint64", uint64(math.MaxUint64)},
		{"sint64", false},
		{"lreal", json.Number("invalid")},
		{"real", true},
		{"time", int32(2)},
		{"tod", "2"},
		{"date", "invalid.1"},
		{"none", int32(0)},
	} {
		t.Run(test.typ+"/"+fmt.Sprint(test.value), func(t *testing.T) {
			_, err := convertValue(test.value, test.typ)
			require.Error(t, err)
		})
	}
	unsupported, err := compileLayout([]column{
		{name: "timestamp_us", typ: "uint64"}, {name: "opaque", typ: "future_type"},
	}, Profile{Name: "Telemetry"})
	require.NoError(t, err)
	require.ErrorContains(t, unsupported.invalid, "unsupported type")
	for _, headers := range [][]column{
		{{name: "timestamp_us", typ: "uint64"}, {name: "timestamp_us", typ: "uint64"}},
		{{name: "timestamp_us", typ: "string"}},
		{{name: "timestamp_us", typ: "uint64"}, {name: "sample_rec_no", typ: "uint64"}},
	} {
		_, err := compileLayout(headers, Profile{Name: "Telemetry"})
		require.Error(t, err)
	}
	_, err = selectColumns([]column{{name: "x", typ: "bool"}, {name: "x", typ: "bool"}}, Profile{})
	require.Error(t, err)
	_, err = selectColumns([]column{{name: "x", typ: "bool"}},
		Profile{FieldNames: map[string]string{"absent": "alias"}})
	require.Error(t, err)
}

func TestMalformedProtocolDocuments(t *testing.T) {
	for _, packet := range []string{
		`[`, `{"topic":"profiles","status":99}`, `{"topic":"profiles","status":600}`,
		`{"response":1,"status":200,"error":"invalid"}`,
		`{"response":1,"status":200,"error":{}}`,
	} {
		_, err := decodeMessage(websocket.TextMessage, []byte(packet))
		require.Error(t, err)
	}
	_, err := decodeMessage(websocket.BinaryMessage, []byte("not-bson"))
	require.Error(t, err)
	_, err = decodeMessage(websocket.PingMessage, nil)
	require.Error(t, err)
	for _, invalid := range []any{
		bson.M{"nested": primitive.DateTime(1)},
		bson.M{"array": bson.A{primitive.DateTime(1)}},
	} {
		payload, err := bson.Marshal(invalid)
		require.NoError(t, err)
		_, err = decodeMessage(websocket.BinaryMessage, payload)
		require.ErrorContains(t, err, "unsupported BSON")
	}
	for _, data := range []any{
		map[string]any{"status": "invalid"},
		map[string]any{"status": int32(401), "error": "invalid"},
	} {
		require.Error(t, (&message{topic: "connection", data: data}).publicationError())
	}
	nested := &message{topic: "connection", data: map[string]any{
		"status": int32(503), "error": map[string]any{"key": "command_queue_full"},
	}}
	require.ErrorContains(t, nested.publicationError(), "command_queue_full")
	require.NoError(t, (&message{topic: "profiles", data: map[string]any{"status": int32(200)}}).publicationError())
	for _, columns := range []any{
		nil, make([]any, 65539), []any{"invalid"}, []any{map[string]any{"name": "x"}},
	} {
		_, err := decodeColumns(columns)
		require.Error(t, err)
	}
	for _, catalog := range []any{
		nil, []any{"invalid"}, []any{map[string]any{}},
		[]any{map[string]any{"name": "x"}, map[string]any{"name": "x"}},
	} {
		_, err := decodeCatalog(catalog)
		require.Error(t, err)
	}
}

func TestBSONDirectDecodingValuesAndMalformedScalars(t *testing.T) {
	expected := map[string]any{
		"values": []any{"", "\u00b5s", nil, true, false, int32(-4), int64(-9223372036854775807), 1.25},
		"nested": map[string]any{"empty_array": make([]any, 0), "empty_document": map[string]any{}},
	}
	payload, err := bson.Marshal(bson.M{"topic": "profiles/Telemetry", "data": expected})
	require.NoError(t, err)
	message, err := decodeMessage(websocket.BinaryMessage, payload)
	require.NoError(t, err)
	require.Equal(t, expected, message.data)

	boolean := bsoncore.AppendBooleanElement(nil, "flag", true)
	boolean[len(boolean)-1] = 2
	text := bsoncore.AppendStringElement(nil, "text", "sample")
	text[len(text)-1] = 'x'
	negativeLength := append(bsoncore.AppendHeader(nil, bson.TypeString, "text"), 255, 255, 255, 255, 0)
	for _, invalid := range [][]byte{boolean, text, negativeLength, {byte(bson.TypeInt64), 'x', 0, 1}} {
		payload := bsoncore.BuildDocument(nil,
			bsoncore.AppendStringElement(nil, "topic", "profiles/Telemetry"),
			bsoncore.AppendDocumentElement(nil, "data", bsoncore.BuildDocument(nil, invalid)),
		)
		_, err := decodeMessage(websocket.BinaryMessage, payload)
		require.Error(t, err)
	}
}

func FuzzBSONMessageDecoding(f *testing.F) {
	payload, err := bson.Marshal(bson.M{
		"topic": "profiles/Telemetry",
		"data":  bson.M{"samples": bson.A{bson.A{int32(1), int64(1700000000123456), 1.25, true}}},
	})
	require.NoError(f, err)
	layout, err := compileLayout([]column{
		{name: "timestamp_us", typ: "uint64"}, {name: "value", typ: "lreal"},
	}, Profile{Name: "Telemetry"})
	require.NoError(f, err)
	f.Add(payload)
	f.Add(nestedBSONMessage(4, true))
	f.Fuzz(func(t *testing.T, payload []byte) {
		if len(payload) > 1024*1024 {
			t.Skip()
		}
		message, err := decodeMessage(websocket.BinaryMessage, payload)
		stream, streamErr := decodeStreamingMessage(websocket.BinaryMessage, payload)
		require.Equal(t, err == nil, streamErr == nil)
		if err == nil {
			require.NotNil(t, message)
			require.Equal(t, message.topic, stream.topic)
			if data, ok := stream.data.(map[string]any); ok {
				if rows, ok := data["samples"].(bsonSamples); ok {
					for len(rows) > 0 {
						row, err := rows.next()
						if err == nil {
							fields, _, err := layout.metricFieldsBSON(row, nil)
							if err != nil {
								require.Nil(t, fields)
							}
						}
					}
				}
			}
		}
	})
}

func nestedBSONMessage(depth int, arrays bool) []byte {
	nested := bsoncore.BuildDocument(nil)
	for range depth - 2 {
		if arrays {
			nested = bsoncore.BuildDocument(nil, bsoncore.AppendArrayElement(nil, "0", nested))
		} else {
			nested = bsoncore.BuildDocument(nil, bsoncore.AppendDocumentElement(nil, "nested", nested))
		}
	}
	return bsoncore.BuildDocument(nil,
		bsoncore.AppendStringElement(nil, "topic", "profiles/Telemetry"),
		bsoncore.AppendDocumentElement(nil, "data", nested),
	)
}

func TestBSONDepthIsCheckedBeforeDecoding(t *testing.T) {
	for _, arrays := range []bool{false, true} {
		t.Run(strconv.FormatBool(arrays), func(t *testing.T) {
			_, err := decodeMessage(websocket.BinaryMessage, nestedBSONMessage(maxBSONDepth, arrays))
			require.NoError(t, err)
			for _, depth := range []int{maxBSONDepth + 1, 1000} {
				payload := nestedBSONMessage(depth, arrays)
				require.Less(t, len(payload), 16*1024*1024)
				_, err := decodeMessage(websocket.BinaryMessage, payload)
				require.ErrorContains(t, err, "nesting exceeds")
			}
		})
	}
	_, err := decodeMessage(websocket.BinaryMessage, append(nestedBSONMessage(2, false), 0))
	require.ErrorContains(t, err, "invalid WebSocket BSON")
	require.Error(t, validateBSONDepth([]byte{4, 0, 0, 0}))
}
