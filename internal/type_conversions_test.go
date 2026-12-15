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

type integerTextCase[T comparable] struct {
	input string
	want  T
	err   error
}

func testIntegerTextConversion[T comparable](t *testing.T, convert func(any) (T, error), tests []integerTextCase[T]) {
	t.Helper()
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			for _, input := range []struct {
				name  string
				value any
			}{
				{"string", tt.input},
				{"bytes", []byte(tt.input)},
				{"stringer", integerTextStringer(tt.input)},
			} {
				t.Run(input.name, func(t *testing.T) {
					value, err := convert(input.value)
					require.ErrorIs(t, err, tt.err)
					require.Equal(t, tt.want, value)
				})
			}
		})
	}
}

func TestToUint16Text(t *testing.T) {
	testIntegerTextConversion(t, ToUint16, []integerTextCase[uint16]{
		{"0", 0, nil},
		{"65534", 65534, nil},
		{"65535", 65535, nil},
		{"65536", 65535, ErrOutOfRange},
		{"70000", 65535, ErrOutOfRange},
		{"4294967296", 65535, ErrOutOfRange},
		{"-1", 0, strconv.ErrSyntax},
		{"invalid", 0, strconv.ErrSyntax},
	})
}

func TestToUint8Text(t *testing.T) {
	testIntegerTextConversion(t, ToUint8, []integerTextCase[uint8]{
		{"0", 0, nil},
		{"254", 254, nil},
		{"255", 255, nil},
		{"256", 255, ErrOutOfRange},
		{"300", 255, ErrOutOfRange},
		{"4294967296", 255, ErrOutOfRange},
		{"-1", 0, strconv.ErrSyntax},
		{"invalid", 0, strconv.ErrSyntax},
	})
}

func TestToInt16Text(t *testing.T) {
	testIntegerTextConversion(t, ToInt16, []integerTextCase[int16]{
		{"-40000", -32768, ErrOutOfRange},
		{"-32769", -32768, ErrOutOfRange},
		{"-32768", -32768, nil},
		{"0", 0, nil},
		{"32767", 32767, nil},
		{"32768", 32767, ErrOutOfRange},
		{"40000", 32767, ErrOutOfRange},
		{"invalid", 0, strconv.ErrSyntax},
	})
}

func TestToInt8Text(t *testing.T) {
	testIntegerTextConversion(t, ToInt8, []integerTextCase[int8]{
		{"-200", -128, ErrOutOfRange},
		{"-129", -128, ErrOutOfRange},
		{"-128", -128, nil},
		{"0", 0, nil},
		{"127", 127, nil},
		{"128", 127, ErrOutOfRange},
		{"200", 127, ErrOutOfRange},
		{"invalid", 0, strconv.ErrSyntax},
	})
}
