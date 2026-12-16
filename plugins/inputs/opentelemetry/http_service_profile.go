package opentelemetry

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	pprofileotlp "go.opentelemetry.io/proto/otlp/collector/profiles/v1development"
	"google.golang.org/protobuf/encoding/protojson"
)

// unmarshalProfilesJSON decodes an OTLP/JSON encoded profile export request.
// In contrast to the standard protobuf JSON mapping, OTLP/JSON encodes IDs as
// hex strings instead of base64, so convert those before decoding the message.
func unmarshalProfilesJSON(data []byte, req *pprofileotlp.ExportProfilesServiceRequest) error {
	converted, err := convertProfileIDs(data, hexToBase64)
	if err != nil {
		return err
	}

	// Unknown fields must be ignored according to the specification
	return protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(converted, req)
}

// convertProfileIDs applies the given conversion function to all ID fields of
// a JSON encoded profile export request. The ID fields are
//   - dictionary.linkTable[].traceId
//   - dictionary.linkTable[].spanId
//   - resourceProfiles[].scopeProfiles[].profiles[].profileId
//
// Fields with unexpected types are left untouched for the protobuf decoder to
// report. Besides the lowerCamelCase keys mandated by the specification, the
// original field names are accepted as well, as the protobuf decoder does.
func convertProfileIDs(data []byte, convert func(string) (string, error)) ([]byte, error) {
	// Preserve the representation of numbers to not lose precision of 64-bit
	// integer values
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()

	var root map[string]any
	if err := decoder.Decode(&root); err != nil {
		return nil, fmt.Errorf("decoding JSON failed: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("decoding JSON failed: unexpected data after top-level object")
	}

	if dictionary, ok := field(root, "dictionary").(map[string]any); ok {
		for _, link := range objects(dictionary, "linkTable", "link_table") {
			if err := convertField(link, convert, "traceId", "trace_id"); err != nil {
				return nil, err
			}
			if err := convertField(link, convert, "spanId", "span_id"); err != nil {
				return nil, err
			}
		}
	}

	for _, rp := range objects(root, "resourceProfiles", "resource_profiles") {
		for _, sp := range objects(rp, "scopeProfiles", "scope_profiles") {
			for _, p := range objects(sp, "profiles") {
				if err := convertField(p, convert, "profileId", "profile_id"); err != nil {
					return nil, err
				}
			}
		}
	}

	return json.Marshal(root)
}

// field returns the value of the first of the given keys present in the object
func field(obj map[string]any, keys ...string) any {
	for _, k := range keys {
		if v, found := obj[k]; found {
			return v
		}
	}
	return nil
}

// objects returns all object elements of the array found under the first of
// the given keys present in the object
func objects(obj map[string]any, keys ...string) []map[string]any {
	array, ok := field(obj, keys...).([]any)
	if !ok {
		return nil
	}

	result := make([]map[string]any, 0, len(array))
	for _, element := range array {
		if o, ok := element.(map[string]any); ok {
			result = append(result, o)
		}
	}
	return result
}

// convertField applies the conversion to all string values under the given keys
func convertField(obj map[string]any, convert func(string) (string, error), keys ...string) error {
	for _, k := range keys {
		v, ok := obj[k].(string)
		if !ok {
			continue
		}
		converted, err := convert(v)
		if err != nil {
			return fmt.Errorf("invalid %s %q: %w", k, v, err)
		}
		obj[k] = converted
	}
	return nil
}

// hexToBase64 converts a hex encoded value, as used for IDs in OTLP/JSON, to
// the base64 encoding expected by the standard protobuf JSON mapping
func hexToBase64(s string) (string, error) {
	buf, err := hex.DecodeString(s)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf), nil
}
