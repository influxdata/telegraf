package internal

import (
	"testing"

	"github.com/stretchr/testify/require"
)

type testStringer struct {
	s string
}

func (s testStringer) String() string {
	return s.s
}

func TestToUint32AndToInt32Unchanged(t *testing.T) {
	// The 32-bit variants already used the target width; make sure the
	// 8/16-bit fix did not change their behavior.
	v32, err := ToUint32("70000")
	require.NoError(t, err)
	require.Equal(t, uint32(70000), v32)

	v32, err = ToUint32("5000000000")
	require.ErrorIs(t, err, ErrOutOfRange)
	require.Equal(t, uint32(4294967295), v32)

	v32, err = ToUint32("4294967295")
	require.NoError(t, err)
	require.Equal(t, uint32(4294967295), v32)

	i32, err := ToInt32("40000")
	require.NoError(t, err)
	require.Equal(t, int32(40000), i32)

	i32, err = ToInt32("3000000000")
	require.ErrorIs(t, err, ErrOutOfRange)
	require.Equal(t, int32(2147483647), i32)

	i32, err = ToInt32("-2147483648")
	require.NoError(t, err)
	require.Equal(t, int32(-2147483648), i32)
}

func TestToUint16OutOfRange(t *testing.T) {
	tests := []struct {
		name     string
		input    any
		expected uint16
		overflow bool
	}{
		{name: "decimal string out of range", input: "70000", expected: 65535, overflow: true},
		{name: "decimal string just above max", input: "65536", expected: 65535, overflow: true},
		{name: "byte slice out of range", input: []byte("70000"), expected: 65535, overflow: true},
		{name: "stringer out of range", input: testStringer{"70000"}, expected: 65535, overflow: true},
		{name: "hex string out of range", input: "0x10000", expected: 65535, overflow: true},
		{name: "decimal string at max", input: "65535", expected: 65535},
		{name: "decimal string at zero", input: "0", expected: 0},
		{name: "byte slice in range", input: []byte("12345"), expected: 12345},
		{name: "stringer in range", input: testStringer{"12345"}, expected: 12345},
		{name: "hex string in range", input: "0xffff", expected: 65535},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			actual, err := ToUint16(tc.input)
			if tc.overflow {
				require.ErrorIs(t, err, ErrOutOfRange)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.expected, actual)
		})
	}
}

func TestToUint8OutOfRange(t *testing.T) {
	tests := []struct {
		name     string
		input    any
		expected uint8
		overflow bool
	}{
		{name: "decimal string out of range", input: "300", expected: 255, overflow: true},
		{name: "decimal string just above max", input: "256", expected: 255, overflow: true},
		{name: "byte slice out of range", input: []byte("300"), expected: 255, overflow: true},
		{name: "stringer out of range", input: testStringer{"300"}, expected: 255, overflow: true},
		{name: "hex string out of range", input: "0x100", expected: 255, overflow: true},
		{name: "decimal string at max", input: "255", expected: 255},
		{name: "decimal string at zero", input: "0", expected: 0},
		{name: "byte slice in range", input: []byte("42"), expected: 42},
		{name: "stringer in range", input: testStringer{"42"}, expected: 42},
		{name: "hex string in range", input: "0xff", expected: 255},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			actual, err := ToUint8(tc.input)
			if tc.overflow {
				require.ErrorIs(t, err, ErrOutOfRange)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.expected, actual)
		})
	}
}

func TestToInt16OutOfRange(t *testing.T) {
	tests := []struct {
		name     string
		input    any
		expected int16
		overflow bool
	}{
		{name: "decimal string out of range", input: "40000", expected: 32767, overflow: true},
		{name: "decimal string just above max", input: "32768", expected: 32767, overflow: true},
		{name: "decimal string just below min", input: "-32769", expected: -32768, overflow: true},
		{name: "byte slice out of range", input: []byte("40000"), expected: 32767, overflow: true},
		{name: "stringer out of range", input: testStringer{"40000"}, expected: 32767, overflow: true},
		{name: "hex string out of range", input: "0x8000", expected: 32767, overflow: true},
		{name: "decimal string at max", input: "32767", expected: 32767},
		{name: "decimal string at min", input: "-32768", expected: -32768},
		{name: "byte slice in range", input: []byte("-12345"), expected: -12345},
		{name: "stringer in range", input: testStringer{"-12345"}, expected: -12345},
		{name: "hex string in range", input: "0x7fff", expected: 32767},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			actual, err := ToInt16(tc.input)
			if tc.overflow {
				require.ErrorIs(t, err, ErrOutOfRange)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.expected, actual)
		})
	}
}

func TestToInt8OutOfRange(t *testing.T) {
	tests := []struct {
		name     string
		input    any
		expected int8
		overflow bool
	}{
		{name: "decimal string out of range", input: "200", expected: 127, overflow: true},
		{name: "decimal string just above max", input: "128", expected: 127, overflow: true},
		{name: "decimal string just below min", input: "-129", expected: -128, overflow: true},
		{name: "byte slice out of range", input: []byte("200"), expected: 127, overflow: true},
		{name: "stringer out of range", input: testStringer{"200"}, expected: 127, overflow: true},
		{name: "hex string out of range", input: "0x80", expected: 127, overflow: true},
		{name: "decimal string at max", input: "127", expected: 127},
		{name: "decimal string at min", input: "-128", expected: -128},
		{name: "byte slice in range", input: []byte("-42"), expected: -42},
		{name: "stringer in range", input: testStringer{"-42"}, expected: -42},
		{name: "hex string in range", input: "0x7f", expected: 127},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			actual, err := ToInt8(tc.input)
			if tc.overflow {
				require.ErrorIs(t, err, ErrOutOfRange)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.expected, actual)
		})
	}
}
