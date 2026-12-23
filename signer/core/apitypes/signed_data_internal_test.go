// Copyright 2019 The go-ethereum Authors
// This file is part of the go-ethereum library.
//
// The go-ethereum library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-ethereum library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-ethereum library. If not, see <http://www.gnu.org/licenses/>.

package apitypes

import (
	"bytes"
	"math/big"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/common/hexutil"
	"github.com/theQRL/go-qrl/common/math"
	"github.com/theQRL/go-qrl/common/uint512"
	"github.com/theQRL/go-qrl/crypto"
)

func TestBytesPadding(t *testing.T) {
	t.Parallel()
	tests := []struct {
		Type   string
		Input  []byte
		Output []byte // nil => error
	}{
		{
			// Fail on wrong length
			Type:   "bytes20",
			Input:  []byte{},
			Output: nil,
		},
		{
			Type:   "bytes1",
			Input:  []byte{1},
			Output: common.RightPadBytes([]byte{1}, uint512.WordBytes),
		},
		{
			Type:   "bytes1",
			Input:  []byte{1, 2},
			Output: nil,
		},
		{
			Type:   "bytes7",
			Input:  []byte{1, 2, 3, 4, 5, 6, 7},
			Output: common.RightPadBytes([]byte{1, 2, 3, 4, 5, 6, 7}, uint512.WordBytes),
		},
		{
			Type:   "bytes32",
			Input:  []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32},
			Output: common.RightPadBytes([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32}, uint512.WordBytes),
		},
		{
			Type:   "bytes64",
			Input:  bytes.Repeat([]byte{1}, uint512.WordBytes),
			Output: bytes.Repeat([]byte{1}, uint512.WordBytes),
		},
		{
			Type:   "bytes32",
			Input:  []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32, 33},
			Output: nil,
		},
	}

	d := TypedData{}
	for i, test := range tests {
		val, err := d.EncodePrimitiveValue(test.Type, test.Input, 1)
		if test.Output == nil {
			if err == nil {
				t.Errorf("test %d: expected error, got no error (result %x)", i, val)
			}
		} else {
			if err != nil {
				t.Errorf("test %d: expected no error, got %v", i, err)
			}
			if len(val) != uint512.WordBytes {
				t.Errorf("test %d: expected len %d, got %d", i, uint512.WordBytes, len(val))
			}
			if !bytes.Equal(val, test.Output) {
				t.Errorf("test %d: expected %x, got %x", i, test.Output, val)
			}
		}
	}
}

func TestParseAddress(t *testing.T) {
	t.Parallel()
	// QRL typed-data primitive encoding uses one 64-byte slot for addresses.
	validAddr64 := [common.AddressLength]byte{
		0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08,
		0x09, 0x0A, 0x0B, 0x0C, 0x0D, 0x0E, 0x0F, 0x10,
		0x11, 0x12, 0x13, 0x14, 0x15, 0x16, 0x17, 0x18,
		0x19, 0x1A, 0x1B, 0x1C, 0x1D, 0x1E, 0x1F, 0x20,
		0x21, 0x22, 0x23, 0x24, 0x25, 0x26, 0x27, 0x28,
		0x29, 0x2A, 0x2B, 0x2C, 0x2D, 0x2E, 0x2F, 0x30,
		0x31, 0x32, 0x33, 0x34, 0x35, 0x36, 0x37, 0x38,
		0x39, 0x3A, 0x3B, 0x3C, 0x3D, 0x3E, 0x3F, 0x40,
	}
	okOutput := common.FromHex("0x0102030405060708090A0B0C0D0E0F10" +
		"1112131415161718191A1B1C1D1E1F20" +
		"2122232425262728292A2B2C2D2E2F30" +
		"3132333435363738393A3B3C3D3E3F40")
	tests := []struct {
		Input  any
		Output []byte // nil => error
	}{
		{
			Input:  validAddr64,
			Output: okOutput,
		},
		{
			Input:  "Q0102030405060708090A0B0C0D0E0F101112131415161718191A1B1C1D1E1F202122232425262728292A2B2C2D2E2F303132333435363738393A3B3C3D3E3F40",
			Output: okOutput,
		},
		{
			Input:  validAddr64[:],
			Output: okOutput,
		},
		// Various error-cases:
		{Input: "Q01"}, // too short string
		{Input: ""},
		{Input: [32]byte{}},       // wrong fixed-size array length
		{Input: [20]byte{}},       // old 20-byte form no longer accepted
		{Input: make([]byte, 63)}, // too short slice
		{Input: make([]byte, 65)}, // too long slice
		{Input: nil},
	}

	d := TypedData{}
	for i, test := range tests {
		val, err := d.EncodePrimitiveValue("address", test.Input, 1)
		if test.Output == nil {
			if err == nil {
				t.Errorf("test %d: expected error, got no error (result %x)", i, val)
			}
			continue
		}
		if err != nil {
			t.Errorf("test %d: expected no error, got %v", i, err)
		}
		if have, want := len(val), 64; have != want {
			t.Errorf("test %d: have len %d, want %d", i, have, want)
		}
		if !bytes.Equal(val, test.Output) {
			t.Errorf("test %d: want %x, have %x", i, test.Output, val)
		}
	}
}

func TestParseBytes(t *testing.T) {
	t.Parallel()
	for i, tt := range []struct {
		v   any
		exp []byte
	}{
		{"0x", []byte{}},
		{"0x1234", []byte{0x12, 0x34}},
		{[]byte{12, 34}, []byte{12, 34}},
		{hexutil.Bytes([]byte{12, 34}), []byte{12, 34}},
		{"1234", nil},    // not a proper hex-string
		{"0x01233", nil}, // nibbles should be rejected
		{"not a hex string", nil},
		{15, nil},
		{nil, nil},
		{[2]byte{12, 34}, []byte{12, 34}},
		{[8]byte{12, 34, 56, 78, 90, 12, 34, 56}, []byte{12, 34, 56, 78, 90, 12, 34, 56}},
		{[16]byte{12, 34, 56, 78, 90, 12, 34, 56, 12, 34, 56, 78, 90, 12, 34, 56}, []byte{12, 34, 56, 78, 90, 12, 34, 56, 12, 34, 56, 78, 90, 12, 34, 56}},
	} {
		out, ok := parseBytes(tt.v)
		if tt.exp == nil {
			if ok || out != nil {
				t.Errorf("test %d: expected !ok, got ok = %v with out = %x", i, ok, out)
			}
			continue
		}
		if !ok {
			t.Errorf("test %d: expected ok got !ok", i)
		}
		if !bytes.Equal(out, tt.exp) {
			t.Errorf("test %d: expected %x got %x", i, tt.exp, out)
		}
	}
}

func TestParseInteger(t *testing.T) {
	t.Parallel()
	wide := new(big.Int).Lsh(big.NewInt(1), 511)
	wideHex := math.HexOrDecimal512(*wide)
	for i, tt := range []struct {
		t   string
		v   any
		exp *big.Int
	}{
		{"uint32", "-123", nil},
		{"int32", "-123", big.NewInt(-123)},
		{"int32", big.NewInt(-124), big.NewInt(-124)},
		{"uint32", "0xff", big.NewInt(0xff)},
		{"uint512", wide.String(), wide},
		{"uint512", &wideHex, wide},
		{"int8", "0xffff", nil},
	} {
		res, err := parseInteger(tt.t, tt.v)
		if tt.exp == nil && res == nil {
			continue
		}
		if tt.exp == nil && res != nil {
			t.Errorf("test %d, got %v, expected nil", i, res)
			continue
		}
		if tt.exp != nil && res == nil {
			t.Errorf("test %d, got '%v', expected %v", i, err, tt.exp)
			continue
		}
		if tt.exp.Cmp(res) != 0 {
			t.Errorf("test %d, got %v expected %v", i, res, tt.exp)
		}
	}
}

func TestBareUintUses512Bits(t *testing.T) {
	t.Parallel()
	value := new(big.Int).Lsh(big.NewInt(1), 256)
	want := make([]byte, uint512.WordBytes)
	want[uint512.WordBytes/2-1] = 1

	got, err := new(TypedData).EncodePrimitiveValue("uint", value, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("unexpected bare uint encoding: got %x, want %x", got, want)
	}
}

func TestConvertStringDataToSlice(t *testing.T) {
	t.Parallel()
	slice := []string{"a", "b", "c"}
	var it any = slice
	_, err := convertDataToSlice(it)
	if err != nil {
		t.Fatal(err)
	}
}

func TestConvertUint256DataToSlice(t *testing.T) {
	t.Parallel()
	slice := []*math.HexOrDecimal256{
		math.NewHexOrDecimal256(1),
		math.NewHexOrDecimal256(2),
		math.NewHexOrDecimal256(3),
	}
	var it any = slice
	_, err := convertDataToSlice(it)
	if err != nil {
		t.Fatal(err)
	}
}

func TestConvertAddressDataToSlice(t *testing.T) {
	t.Parallel()
	addr1 := common.MustParseAddress("Q00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000001")
	addr2 := common.MustParseAddress("Q00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000002")
	addr3 := common.MustParseAddress("Q00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000003")

	slice := []common.Address{addr1, addr2, addr3}
	var it any = slice
	_, err := convertDataToSlice(it)
	if err != nil {
		t.Fatal(err)
	}
}

func TestTypedDataArrayValidate(t *testing.T) {
	t.Parallel()

	typedData := TypedData{
		Types: Types{
			"BulkOrder": []Type{
				// Should be able to accept fixed size arrays
				{Name: "tree", Type: "OrderComponents[2][2]"},
			},
			"OrderComponents": []Type{
				{Name: "offerer", Type: "address"},
				{Name: "amount", Type: "uint8"},
			},
			"QRLTypedDataDomain": []Type{
				{Name: "name", Type: "string"},
				{Name: "version", Type: "string"},
				{Name: "chainId", Type: "uint8"},
				{Name: "verifyingContract", Type: "address"},
			},
		},
		PrimaryType: "BulkOrder",
		Domain: TypedDataDomain{
			VerifyingContract: "QCCCcccccCCCCcCCCCCCcCcCccCcCCCcCcccccccCCCCcccccCCCCcCCCCCCcCcCccCcCCCcCcccccccC11223344556677aa99aabbccddeeff001122334455667788",
		},
		Message: TypedDataMessage{},
	}

	if err := typedData.validate(); err != nil {
		t.Errorf("expected typed data to pass validation, got: %v", err)
	}

	// Should be able to accept dynamic arrays
	typedData.Types["BulkOrder"][0].Type = "OrderComponents[]"

	if err := typedData.validate(); err != nil {
		t.Errorf("expected typed data to pass validation, got: %v", err)
	}

	// Should be able to accept standard types
	typedData.Types["BulkOrder"][0].Type = "OrderComponents"

	if err := typedData.validate(); err != nil {
		t.Errorf("expected typed data to pass validation, got: %v", err)
	}
}

const arrayTestAddress = "QCCCcccccCCCCcCCCCCCcCcCccCcCCCcCcccccccCCCCcccccCCCCcCCCCCCcCcCccCcCCCcCcccccccC11223344556677aa99aabbccddeeff001122334455667788"

// arrayTestTypedData returns typed data whose primary type has a single field
// of the given type, holding the given value.
func arrayTestTypedData(fieldType string, value any) TypedData {
	return TypedData{
		Types: Types{
			"BulkOrder": []Type{
				{Name: "tree", Type: fieldType},
			},
			"OrderComponents": []Type{
				{Name: "offerer", Type: "address"},
				{Name: "amount", Type: "uint8"},
			},
			"QRLTypedDataDomain": []Type{
				{Name: "name", Type: "string"},
				{Name: "version", Type: "string"},
				{Name: "chainId", Type: "uint8"},
				{Name: "verifyingContract", Type: "address"},
			},
		},
		PrimaryType: "BulkOrder",
		Domain: TypedDataDomain{
			VerifyingContract: arrayTestAddress,
		},
		Message: TypedDataMessage{"tree": value},
	}
}

// Tests that a struct type referenced through an array of any shape is part
// of the type encoding.
func TestTypedDataArrayDependencies(t *testing.T) {
	t.Parallel()

	for _, fieldType := range []string{
		"OrderComponents[]",
		"OrderComponents[2]",
		"OrderComponents[2][2]",
		"OrderComponents[][3]",
	} {
		typedData := arrayTestTypedData(fieldType, nil)
		want := "BulkOrder(" + fieldType + " tree)OrderComponents(address offerer,uint8 amount)"
		if have := string(typedData.EncodeType("BulkOrder")); have != want {
			t.Errorf("type %s: wrong type encoding\nhave %s\nwant %s", fieldType, have, want)
		}
	}
}

// Tests the encoding of fixed size and nested arrays: every array, at every
// level, is encoded as the hash of the concatenated encodings of its items.
func TestTypedDataArrayEncoding(t *testing.T) {
	t.Parallel()

	order := func(amount float64) map[string]any {
		return map[string]any{"offerer": arrayTestAddress, "amount": amount}
	}
	orderHash := func(amount float64) []byte {
		typedData := arrayTestTypedData("OrderComponents[]", nil)
		enc, err := typedData.EncodeData("OrderComponents", order(amount), 1)
		if err != nil {
			t.Fatalf("failed to encode order: %v", err)
		}
		return crypto.Keccak512(enc)
	}
	uint8Enc := func(v float64) []byte {
		typedData := arrayTestTypedData("uint8[]", nil)
		enc, err := typedData.EncodePrimitiveValue("uint8", v, 1)
		if err != nil {
			t.Fatalf("failed to encode uint8: %v", err)
		}
		return enc
	}
	hashOf := func(items ...[]byte) []byte {
		return crypto.Keccak512(bytes.Join(items, nil))
	}

	for _, tc := range []struct {
		fieldType string
		value     any
		want      []byte
	}{
		{
			fieldType: "OrderComponents[2]",
			value:     []any{order(1), order(2)},
			want:      hashOf(orderHash(1), orderHash(2)),
		},
		{
			fieldType: "OrderComponents[2][2]",
			value:     []any{[]any{order(1), order(2)}, []any{order(3), order(4)}},
			want: hashOf(
				hashOf(orderHash(1), orderHash(2)),
				hashOf(orderHash(3), orderHash(4)),
			),
		},
		{
			fieldType: "uint8[2]",
			value:     []any{float64(1), float64(2)},
			want:      hashOf(uint8Enc(1), uint8Enc(2)),
		},
		{
			fieldType: "uint8[2][2]",
			value:     []any{[]any{float64(1), float64(2)}, []any{float64(3), float64(4)}},
			want: hashOf(
				hashOf(uint8Enc(1), uint8Enc(2)),
				hashOf(uint8Enc(3), uint8Enc(4)),
			),
		},
		{
			// Byte slices are values of type bytes, not a further array level.
			fieldType: "bytes[][]",
			value:     [][][]byte{{{1}, {2}}, {{3}, {4}}},
			want: hashOf(
				hashOf(crypto.Keccak512([]byte{1}), crypto.Keccak512([]byte{2})),
				hashOf(crypto.Keccak512([]byte{3}), crypto.Keccak512([]byte{4})),
			),
		},
	} {
		typedData := arrayTestTypedData(tc.fieldType, tc.value)
		enc, err := typedData.EncodeData(typedData.PrimaryType, typedData.Message, 1)
		if err != nil {
			t.Errorf("type %s: failed to encode: %v", tc.fieldType, err)
			continue
		}
		// The encoding is the type hash followed by the single field.
		if len(enc) != 2*uint512.WordBytes {
			t.Errorf("type %s: encoding has %d bytes, want %d", tc.fieldType, len(enc), 2*uint512.WordBytes)
			continue
		}
		if have := enc[uint512.WordBytes:]; !bytes.Equal(have, tc.want) {
			t.Errorf("type %s: wrong array encoding\nhave %x\nwant %x", tc.fieldType, have, tc.want)
		}
	}
}

// Tests that a null item in an array is rejected with an error.
func TestTypedDataArrayNilItem(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fieldType string
		value     any
	}{
		{"uint8[]", []any{nil}},
		{"uint8[2][2]", []any{nil, []any{float64(1), float64(2)}}},
		{"OrderComponents[2]", []any{nil, nil}},
	} {
		typedData := arrayTestTypedData(tc.fieldType, tc.value)
		if _, err := typedData.EncodeData(typedData.PrimaryType, typedData.Message, 1); err == nil {
			t.Errorf("type %s: expected an error for a null item", tc.fieldType)
		}
	}
}
