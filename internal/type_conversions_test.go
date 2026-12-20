package internal

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

type integerTextStringer string

func (s integerTextStringer) String() string {
	return string(s)
}

func TestToUint16Text(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  uint16
		err   error
	}{
		{"0", 0, nil},
		{"65534", 65534, nil},
		{"65535", 65535, nil},
		{"65536", 65535, ErrOutOfRange},
		{"70000", 65535, ErrOutOfRange},
		{"4294967296", 65535, ErrOutOfRange},
		{"-1", 0, strconv.ErrSyntax},
		{"invalid", 0, strconv.ErrSyntax},
	} {
		t.Run(tt.input, func(t *testing.T) {
			t.Run("string", func(t *testing.T) {
				value, err := ToUint16(tt.input)
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
			t.Run("bytes", func(t *testing.T) {
				value, err := ToUint16([]byte(tt.input))
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
			t.Run("stringer", func(t *testing.T) {
				value, err := ToUint16(integerTextStringer(tt.input))
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
		})
	}
}

func TestToUint8Text(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  uint8
		err   error
	}{
		{"0", 0, nil},
		{"254", 254, nil},
		{"255", 255, nil},
		{"256", 255, ErrOutOfRange},
		{"300", 255, ErrOutOfRange},
		{"4294967296", 255, ErrOutOfRange},
		{"-1", 0, strconv.ErrSyntax},
		{"invalid", 0, strconv.ErrSyntax},
	} {
		t.Run(tt.input, func(t *testing.T) {
			t.Run("string", func(t *testing.T) {
				value, err := ToUint8(tt.input)
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
			t.Run("bytes", func(t *testing.T) {
				value, err := ToUint8([]byte(tt.input))
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
			t.Run("stringer", func(t *testing.T) {
				value, err := ToUint8(integerTextStringer(tt.input))
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
		})
	}
}

func TestToInt16Text(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  int16
		err   error
	}{
		{"-40000", -32768, ErrOutOfRange},
		{"-32769", -32768, ErrOutOfRange},
		{"-32768", -32768, nil},
		{"0", 0, nil},
		{"32767", 32767, nil},
		{"32768", 32767, ErrOutOfRange},
		{"40000", 32767, ErrOutOfRange},
		{"invalid", 0, strconv.ErrSyntax},
	} {
		t.Run(tt.input, func(t *testing.T) {
			t.Run("string", func(t *testing.T) {
				value, err := ToInt16(tt.input)
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
			t.Run("bytes", func(t *testing.T) {
				value, err := ToInt16([]byte(tt.input))
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
			t.Run("stringer", func(t *testing.T) {
				value, err := ToInt16(integerTextStringer(tt.input))
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
		})
	}
}

func TestToInt8Text(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  int8
		err   error
	}{
		{"-200", -128, ErrOutOfRange},
		{"-129", -128, ErrOutOfRange},
		{"-128", -128, nil},
		{"0", 0, nil},
		{"127", 127, nil},
		{"128", 127, ErrOutOfRange},
		{"200", 127, ErrOutOfRange},
		{"invalid", 0, strconv.ErrSyntax},
	} {
		t.Run(tt.input, func(t *testing.T) {
			t.Run("string", func(t *testing.T) {
				value, err := ToInt8(tt.input)
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
			t.Run("bytes", func(t *testing.T) {
				value, err := ToInt8([]byte(tt.input))
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
			t.Run("stringer", func(t *testing.T) {
				value, err := ToInt8(integerTextStringer(tt.input))
				require.ErrorIs(t, err, tt.err)
				require.Equal(t, tt.want, value)
			})
		})
	}
}
