package keba_datarecorder

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/gorilla/websocket"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/x/bsonx/bsoncore"
)

const maxBSONDepth = 32

type message struct {
	response *uint64
	status   *int
	topic    string
	data     any
	result   any
	errorKey string
}

type column struct {
	name string
	typ  string
}

func decodeMessage(kind int, payload []byte) (*message, error) {
	var document map[string]any
	switch kind {
	case websocket.TextMessage:
		decoder := json.NewDecoder(bytes.NewReader(payload))
		decoder.UseNumber()
		if err := decoder.Decode(&document); err != nil {
			return nil, errors.New("invalid WebSocket JSON message")
		}
		var extra any
		if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
			return nil, errors.New("websocket JSON message contains trailing data")
		}
	case websocket.BinaryMessage:
		if err := validateBSONDepth(payload); err != nil {
			return nil, err
		}
		decoded, err := decodeBSONContainer(payload, false)
		if err != nil {
			return nil, err
		}
		var ok bool
		document, ok = decoded.(map[string]any)
		if !ok {
			return nil, errors.New("bson message must be a document")
		}
	default:
		return nil, errors.New("unsupported WebSocket data message type")
	}
	result := &message{data: document["data"], result: document["result"]}
	if value, found := document["response"]; found {
		id, err := unsignedValue(value)
		if err != nil {
			return nil, errors.New("invalid command response ID")
		}
		result.response = &id
	}
	if value, found := document["status"]; found {
		status, err := unsignedValue(value)
		if err != nil || status < 100 || status > 599 {
			return nil, errors.New("invalid message status")
		}
		number := int(status)
		result.status = &number
	}
	if value, found := document["topic"]; found {
		var ok bool
		result.topic, ok = value.(string)
		if !ok || result.topic == "" {
			return nil, errors.New("invalid publication topic")
		}
	}
	if result.response != nil {
		if result.status == nil || result.topic != "" {
			return nil, errors.New("invalid command response envelope")
		}
	} else if result.topic == "" {
		return nil, errors.New("message has neither response ID nor topic")
	}
	if detail, found := document["error"]; found {
		key, err := errorKey(detail)
		if err != nil {
			return nil, err
		}
		result.errorKey = key
	}
	return result, nil
}

func validateBSONDepth(payload []byte) error {
	document, remaining, ok := bsoncore.ReadDocument(payload)
	if !ok || len(remaining) != 0 || len(document) < 5 || document[len(document)-1] != 0 {
		return errors.New("invalid WebSocket BSON message")
	}
	stack := [][]byte{document[4 : len(document)-1]}
	for len(stack) > 0 {
		index := len(stack) - 1
		if len(stack[index]) == 0 {
			stack = stack[:index]
			continue
		}
		element, remaining, ok := bsoncore.ReadElement(stack[index])
		if !ok {
			return errors.New("invalid WebSocket BSON element")
		}
		stack[index] = remaining
		value, err := element.ValueErr()
		if err != nil {
			return errors.New("invalid WebSocket BSON value")
		}
		switch value.Type {
		case bson.TypeEmbeddedDocument, bson.TypeArray:
			if len(stack) >= maxBSONDepth {
				return errors.New("bson nesting exceeds the supported depth")
			}
			child, remaining, ok := bsoncore.ReadDocument(value.Data)
			if !ok || len(remaining) != 0 || len(child) < 5 || child[len(child)-1] != 0 {
				return errors.New("invalid nested BSON document")
			}
			stack = append(stack, child[4:len(child)-1])
		case bson.TypeString:
			if !validBSONString(value.Data) {
				return errors.New("invalid WebSocket BSON scalar")
			}
		case bson.TypeBoolean:
			if len(value.Data) != 1 || value.Data[0] > 1 {
				return errors.New("invalid WebSocket BSON scalar")
			}
		case bson.TypeDouble, bson.TypeNull, bson.TypeInt32, bson.TypeInt64:
		default:
			return errors.New("unsupported BSON value type")
		}
	}
	return nil
}

// validateBSONDepth bounds recursion before containers are allocated.
func decodeBSONContainer(payload []byte, array bool) (any, error) {
	document, remaining, ok := bsoncore.ReadDocument(payload)
	if !ok || len(remaining) != 0 || len(document) < 5 || document[len(document)-1] != 0 {
		return nil, errors.New("invalid WebSocket BSON document")
	}
	var fields map[string]any
	var values []any
	if array {
		values = make([]any, 0)
	} else {
		fields = make(map[string]any)
	}
	data := document[4 : len(document)-1]
	for len(data) > 0 {
		element, rest, ok := bsoncore.ReadElement(data)
		if !ok {
			return nil, errors.New("invalid WebSocket BSON element")
		}
		data = rest
		value, err := element.ValueErr()
		if err != nil {
			return nil, errors.New("invalid WebSocket BSON value")
		}
		decoded, err := decodeBSONValue(value)
		if err != nil {
			return nil, err
		}
		if array {
			values = append(values, decoded)
		} else {
			key, err := element.KeyErr()
			if err != nil {
				return nil, errors.New("invalid WebSocket BSON key")
			}
			fields[key] = decoded
		}
	}
	if array {
		return values, nil
	}
	return fields, nil
}

func decodeBSONValue(value bsoncore.Value) (any, error) {
	switch value.Type {
	case bson.TypeEmbeddedDocument, bson.TypeArray:
		return decodeBSONContainer(value.Data, value.Type == bson.TypeArray)
	case bson.TypeDouble:
		if number, ok := value.DoubleOK(); ok {
			return number, nil
		}
	case bson.TypeString:
		if validBSONString(value.Data) {
			return string(value.Data[4 : len(value.Data)-1]), nil
		}
	case bson.TypeBoolean:
		if len(value.Data) == 1 && value.Data[0] <= 1 {
			return value.Data[0] == 1, nil
		}
	case bson.TypeNull:
		return nil, nil
	case bson.TypeInt32:
		if number, ok := value.Int32OK(); ok {
			return number, nil
		}
	case bson.TypeInt64:
		if number, ok := value.Int64OK(); ok {
			return number, nil
		}
	default:
		return nil, errors.New("unsupported BSON value type")
	}
	return nil, errors.New("invalid WebSocket BSON scalar")
}

func validBSONString(data []byte) bool {
	length, _, ok := bsoncore.ReadLength(data)
	return ok && length > 0 && int64(length) == int64(len(data)-4) && data[len(data)-1] == 0
}

func errorKey(value any) (string, error) {
	detail, ok := value.(map[string]any)
	if !ok {
		return "", errors.New("invalid error object")
	}
	key, ok := detail["key"].(string)
	if !ok {
		return "", errors.New("error object is missing its key")
	}
	return safeErrorKey(key), nil
}

func (m *message) publicationError() error {
	status := m.status
	key := m.errorKey
	if data, ok := m.data.(map[string]any); ok && status == nil {
		if value, found := data["status"]; found {
			number, err := unsignedValue(value)
			if err != nil || number < 100 || number > 599 {
				return errors.New("invalid publication status")
			}
			code := int(number)
			status = &code
			if detail, found := data["error"]; found {
				key, err = errorKey(detail)
				if err != nil {
					return err
				}
			}
		}
	}
	if status != nil && *status != 200 {
		return &remoteError{operation: m.topic, status: *status, key: key}
	}
	return nil
}

func decodeColumns(value any) ([]column, error) {
	items, ok := value.([]any)
	if !ok || len(items) > 65538 {
		return nil, errors.New("invalid column array")
	}
	columns := make([]column, 0, len(items))
	for _, item := range items {
		data, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("invalid column descriptor")
		}
		name, nameOK := data["name"].(string)
		typ, typeOK := data["type"].(string)
		if !nameOK || !typeOK || name == "" || typ == "" {
			return nil, errors.New("column descriptor requires name and type")
		}
		columns = append(columns, column{name: name, typ: typ})
	}
	return columns, nil
}

func decodeCatalog(value any) (map[string]bool, error) {
	items, ok := value.([]any)
	if !ok {
		return nil, errors.New("profile catalog must be an array")
	}
	result := make(map[string]bool, len(items))
	for _, item := range items {
		data, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("invalid profile catalog entry")
		}
		name, ok := data["name"].(string)
		if !ok || name == "" {
			return nil, errors.New("profile catalog entry requires a name")
		}
		if result[name] {
			return nil, fmt.Errorf("duplicate profile %q in catalog", name)
		}
		result[name] = true
	}
	return result, nil
}
