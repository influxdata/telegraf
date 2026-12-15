package keba_datarecorder

import (
	"math"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/x/bsonx/bsoncore"

	"github.com/influxdata/telegraf/testutil"
)

func TestFusedBSONSampleTypesAndSelection(t *testing.T) {
	tests := []struct {
		name  string
		typ   string
		value any
	}{
		{"enabled", "bool", true},
		{"s8", "sint8", int32(-128)}, {"s16", "sint16", int32(-32768)},
		{"s32", "sint32", int32(math.MinInt32)}, {"s64", "sint64", int64(math.MinInt64)},
		{"u8", "uint8", int32(math.MaxUint8)}, {"u16", "uint16", int32(math.MaxUint16)},
		{"u32", "uint32", int64(math.MaxUint32)}, {"u64", "uint64", int64(-1)},
		{"byte", "byte", int32(255)}, {"word", "word", int32(65535)},
		{"dword", "dword", int64(math.MaxUint32)}, {"lword", "lword", int64(math.MinInt64)},
		{"enum", "enum", int32(-42)}, {"enum_u64", "enum_uint64", int64(-1)},
		{"enum_s8", "enum_sint8", int32(-128)},
		{"real", "real", 1.25}, {"lreal", "lreal", float64(-3.5)},
		{"real_integer", "real", int32(2)}, {"lreal_integer", "lreal", int64(9007199254740993)},
		{"date", "date", "1758240000.000000000"}, {"duration", "time", "2.1"},
		{"tod", "tod", "43262.700000000"}, {"dt", "dt", "1704067262.700000000"},
		{"date64", "date64us", int64(1758240000000000)}, {"time64", "time64us", int64(0)},
		{"tod64", "tod64us", int64(43262700000)}, {"dt64", "dt64us", int64(math.MaxInt64)},
		{"absent", "none", nil},
	}
	columns := make([]column, 2, 2+len(tests))
	columns[0], columns[1] = column{name: "sample_rec_no", typ: "uint32"}, column{name: "timestamp_us", typ: "uint64"}
	row := make(bson.A, 2, 2+len(tests))
	row[0], row[1] = int64(42), int64(1700000000123456)
	for _, test := range tests {
		columns = append(columns, column{name: test.name, typ: test.typ})
		row = append(row, test.value)
	}
	for _, profile := range []Profile{
		{Name: "Telemetry"},
		{Name: "Telemetry", Variables: []string{"duration", "u64"}, FieldNames: map[string]string{"duration": "elapsed"}},
	} {
		layout, err := compileLayout(columns, profile)
		require.NoError(t, err)
		for _, values := range []bson.A{row, make(bson.A, len(row))} {
			values[0], values[1] = int64(42), int64(1700000000123456)
			payload, err := bson.Marshal(bson.M{"topic": "profiles/Telemetry", "data": bson.M{"samples": bson.A{values}}})
			require.NoError(t, err)
			generic, err := decodeMessage(websocket.BinaryMessage, payload)
			require.NoError(t, err)
			want, wantTime, wantErr := layout.metricFields(generic.data.(map[string]any)["samples"].([]any)[0].([]any))
			stream, err := decodeStreamingMessage(websocket.BinaryMessage, payload)
			require.NoError(t, err)
			raw, ok := stream.data.(map[string]any)["samples"].(bsonSamples)
			require.True(t, ok)
			encoded, err := raw.next()
			require.NoError(t, err)
			actual, actualTime, actualErr := layout.metricFieldsBSON(encoded, nil)
			require.Equal(t, wantErr, actualErr)
			require.Equal(t, want, actual)
			require.Equal(t, wantTime, actualTime)
			require.Empty(t, raw)
		}
	}
}

func TestFusedBSONRejectsInvalidRowsLikeGenericMapping(t *testing.T) {
	columns := []column{
		{name: "u", typ: "uint8"}, {name: "timestamp_us", typ: "uint64"}, {name: "sample_rec_no", typ: "uint32"},
		{name: "s", typ: "sint8"}, {name: "b", typ: "bool"}, {name: "f", typ: "lreal"},
		{name: "t", typ: "time"}, {name: "t64", typ: "time64us"}, {name: "none", typ: "none"},
	}
	layout, err := compileLayout(columns, Profile{Name: "Telemetry"})
	require.NoError(t, err)
	invalid := make([]bson.A, 0, 20)
	invalid = append(invalid, bson.A{int32(1)}, make(bson.A, len(columns)+1))
	for _, change := range []struct {
		index int
		value any
	}{
		{0, int32(256)}, {0, int64(-1)}, {0, 1.0}, {0, "1"},
		{1, int64(-1)}, {1, int64(math.MaxInt64/1000 + 1)}, {1, nil},
		{2, int64(math.MaxUint32 + 1)}, {2, true},
		{3, int32(128)}, {3, "1"},
		{4, int32(1)}, {5, math.Inf(1)}, {5, true},
		{6, "2.1000000000"}, {6, int64(2)}, {7, int64(-1)}, {8, int32(1)},
	} {
		row := bson.A{int32(1), int64(1700000000123456), int64(42), int32(1), true, 1.25, "2.1", int64(2), nil}
		row[change.index] = change.value
		invalid = append(invalid, row)
	}
	for _, row := range invalid {
		payload, err := bson.Marshal(bson.M{"topic": "profiles/Telemetry", "data": bson.M{"samples": bson.A{row}}})
		require.NoError(t, err)
		generic, err := decodeMessage(websocket.BinaryMessage, payload)
		require.NoError(t, err)
		_, _, want := layout.metricFields(generic.data.(map[string]any)["samples"].([]any)[0].([]any))
		require.Error(t, want)
		stream, err := decodeStreamingMessage(websocket.BinaryMessage, payload)
		require.NoError(t, err)
		raw := stream.data.(map[string]any)["samples"].(bsonSamples)
		encoded, err := raw.next()
		require.NoError(t, err)
		fields, _, actual := layout.metricFieldsBSON(encoded, nil)
		require.EqualError(t, actual, want.Error())
		require.Nil(t, fields)
	}
}

func TestStreamingBSONFallbackAndUnselectedScalarValidation(t *testing.T) {
	for _, packet := range []bson.M{
		{"response": int64(1), "status": int32(200), "result": bson.M{"version": "1"}},
		{"topic": "profiles", "data": bson.A{bson.M{"name": "Telemetry"}}},
		{"topic": "profiles/Telemetry", "status": int32(404)},
		{"topic": "profiles/Telemetry", "data": bson.M{"columns": bson.A{}, "samples": bson.A{}}},
		{"topic": "profiles/Telemetry", "data": bson.M{"profile": bson.M{}, "samples": bson.A{}}},
	} {
		payload, err := bson.Marshal(packet)
		require.NoError(t, err)
		want, err := decodeMessage(websocket.BinaryMessage, payload)
		require.NoError(t, err)
		actual, err := decodeStreamingMessage(websocket.BinaryMessage, payload)
		require.NoError(t, err)
		require.Equal(t, want, actual)
	}
	boolean := bsoncore.AppendBooleanElement(nil, "1", false)
	boolean[len(boolean)-1] = 2
	text := bsoncore.AppendStringElement(nil, "1", "invalid")
	text[len(text)-1] = 'x'
	for _, invalid := range [][]byte{boolean, text} {
		row := bsoncore.BuildDocument(nil, bsoncore.AppendInt64Element(nil, "0", 1700000000123456), invalid)
		rows := bsoncore.BuildDocument(nil, bsoncore.AppendArrayElement(nil, "0", row))
		data := bsoncore.BuildDocument(nil, bsoncore.AppendArrayElement(nil, "samples", rows))
		payload := bsoncore.BuildDocument(nil,
			bsoncore.AppendStringElement(nil, "topic", "profiles/Telemetry"),
			bsoncore.AppendDocumentElement(nil, "data", data),
		)
		_, err := decodeStreamingMessage(websocket.BinaryMessage, payload)
		require.ErrorContains(t, err, "invalid WebSocket BSON scalar")
	}
}

func TestSessionFrameDecodingKeepsBSONRowsEncoded(t *testing.T) {
	active := newSessionState(t)
	payload, err := bson.Marshal(bson.M{
		"topic": "profiles/Telemetry", "data": bson.M{"samples": bson.A{bson.A{int64(1700000000123456), int32(42)}}},
	})
	require.NoError(t, err)
	require.True(t, active.queue.offer(frame{kind: websocket.BinaryMessage, data: payload}))
	message, err := active.read(t.Context())
	require.NoError(t, err)
	_, encoded := message.data.(map[string]any)["samples"].(bsonSamples)
	require.True(t, encoded)
	count, size := active.queue.snapshot()
	require.Zero(t, count)
	require.Zero(t, size)
}

func TestFusedBSONUsesCurrentLayoutAndContinuesAfterBadRow(t *testing.T) {
	active := newSessionState(t)
	accumulator := active.run.acc.(*testutil.Accumulator)
	for _, columns := range [][]column{
		{{name: "timestamp_us", typ: "uint64"}, {name: "value", typ: "sint32"}},
		{{name: "value", typ: "sint32"}, {name: "timestamp_us", typ: "uint64"}},
	} {
		headers := make(bson.A, len(columns))
		row := make(bson.A, len(columns))
		for index, col := range columns {
			headers[index] = bson.M{"name": col.name, "type": col.typ}
			row[index] = int64(1700000000123456)
			if col.name == "value" {
				row[index] = int32(42)
			}
		}
		metadata, err := bson.Marshal(bson.M{
			"topic": "profiles/Telemetry", "data": bson.M{"columns": headers, "samples": bson.A{}},
		})
		require.NoError(t, err)
		packet, err := decodeStreamingMessage(websocket.BinaryMessage, metadata)
		require.NoError(t, err)
		require.NoError(t, active.publication(packet))
		payload, err := bson.Marshal(bson.M{
			"topic": "profiles/Telemetry", "data": bson.M{"samples": bson.A{int32(1), row}},
		})
		require.NoError(t, err)
		packet, err = decodeStreamingMessage(websocket.BinaryMessage, payload)
		require.NoError(t, err)
		require.NoError(t, active.publication(packet))
	}
	require.Len(t, accumulator.Metrics, 2)
	for _, recorded := range accumulator.Metrics {
		require.Equal(t, int64(42), recorded.Fields["value"])
	}
}

func TestFusedBSONScratchDoesNotMutateDeliveredMetrics(t *testing.T) {
	active := newSessionState(t)
	accumulator := active.run.acc.(*testutil.Accumulator)
	columns, err := compileLayout([]column{
		{name: "timestamp_us", typ: "uint64"}, {name: "value", typ: "sint32"}, {name: "optional", typ: "time"},
	}, Profile{Name: "Telemetry"})
	require.NoError(t, err)
	active.profiles["Telemetry"].layout = columns
	payload, err := bson.Marshal(bson.M{
		"topic": "profiles/Telemetry", "data": bson.M{"samples": bson.A{
			bson.A{int64(1700000000123456), int32(1), "2.1"},
			bson.A{int64(1700000000123456), "invalid", "2.1"},
			bson.A{int64(1700000000123457), int32(2), nil},
			bson.A{int64(1700000000123458), nil, nil},
			bson.A{int64(1700000000123459), int32(3), "3.2"},
		}},
	})
	require.NoError(t, err)
	message, err := decodeStreamingMessage(websocket.BinaryMessage, payload)
	require.NoError(t, err)
	require.NoError(t, active.publication(message))
	require.Len(t, accumulator.Metrics, 3)
	require.Equal(t, uint64(1), active.input.profileStats["Telemetry"].rowsRejected)
	require.Equal(t, map[string]any{"value": int64(1), "optional": "2.1"}, accumulator.Metrics[0].Fields)
	require.Equal(t, map[string]any{"value": int64(2)}, accumulator.Metrics[1].Fields)
	require.Equal(t, map[string]any{"value": int64(3), "optional": "3.2"}, accumulator.Metrics[2].Fields)
	require.Equal(t, int64(1700000000123456000), accumulator.Metrics[0].Time.UnixNano())
	require.Equal(t, int64(1700000000123459000), accumulator.Metrics[2].Time.UnixNano())
}
