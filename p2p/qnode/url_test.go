// Copyright 2018 The go-ethereum Authors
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

package qnode

import (
	"encoding/base64"
	"errors"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/theQRL/go-qrl/p2p/qnr"
	"github.com/theQRL/go-qrl/rlp"
)

func init() {
	lookupIPFunc = func(name string) ([]net.IP, error) {
		if name == "node.example.org" {
			return []net.IP{{33, 44, 55, 66}}, nil
		}
		return nil, errors.New("no such host")
	}
}

// testID is the node ID used in the URL tests.
const testIDHex = "1dd9d65c4552b5eb43d5ad55a2ee3f56c6cbc1c64a5c8d659f51fcd51bace2431dd9d65c4552b5eb43d5ad55a2ee3f56c6cbc1c64a5c8d659f51fcd51bace243"

var testID = HexID(testIDHex)

// signedTestNode is a node with a signed record, and corruptSigRecord is the text form
// of the same record after one bit of its signature was changed.
var signedTestNode, corruptSigRecord = func() (*Node, string) {
	var r qnr.Record
	r.Set(qnr.IP{127, 0, 0, 1})
	r.Set(qnr.UDP(30303))
	r.SetSeq(99)
	if err := Sign(&r, privkey); err != nil {
		panic(err)
	}
	n, err := New(ValidSchemes, &r)
	if err != nil {
		panic(err)
	}

	sig := append([]byte(nil), r.Signature()...)
	sig[len(sig)-1] ^= 1
	bad := r
	if err := bad.SetSig(NullID{}, sig); err != nil { // NullID accepts any signature
		panic(err)
	}
	enc, err := rlp.EncodeToBytes(&bad)
	if err != nil {
		panic(err)
	}
	return n, "qnr:" + base64.RawURLEncoding.EncodeToString(enc)
}()

var parseNodeTests = []struct {
	input      string
	wantError  string
	wantResult *Node
}{
	// Records
	{
		input:      signedTestNode.String(),
		wantResult: signedTestNode,
	},
	// Invalid Records
	{
		input:     "qnr:",
		wantError: "EOF", // could be nicer
	},
	{
		input:     "qnr:x",
		wantError: "illegal base64 data at input byte 0",
	},
	{
		input:     corruptSigRecord,
		wantError: qnr.ErrInvalidSig.Error(),
	},
	// Complete node URLs with IP address and ports
	{
		input:     "qnode://" + testIDHex + "@invalid.:3",
		wantError: `no such host`,
	},
	{
		input:     "qnode://" + testIDHex + "@127.0.0.1:foo",
		wantError: `invalid port`,
	},
	{
		input:     "qnode://" + testIDHex + "@127.0.0.1:3?discport=foo",
		wantError: `invalid discport in query`,
	},
	{
		input:      "qnode://" + testIDHex + "@127.0.0.1:52150",
		wantResult: NewUnsigned(testID, net.IP{127, 0, 0, 1}, 52150, 52150),
	},
	{
		input:      "qnode://" + testIDHex + "@[::]:52150",
		wantResult: NewUnsigned(testID, net.ParseIP("::"), 52150, 52150),
	},
	{
		input:      "qnode://" + testIDHex + "@[2001:db8:3c4d:15::abcd:ef12]:52150",
		wantResult: NewUnsigned(testID, net.ParseIP("2001:db8:3c4d:15::abcd:ef12"), 52150, 52150),
	},
	{
		input:      "qnode://" + testIDHex + "@127.0.0.1:52150?discport=22334",
		wantResult: NewUnsigned(testID, net.IP{0x7f, 0x0, 0x0, 0x1}, 52150, 22334),
	},
	// Incomplete node URLs with no address
	{
		input:      "qnode://" + testIDHex,
		wantResult: NewUnsigned(testID, nil, 0, 0),
	},
	// Invalid URLs
	{
		input:     "",
		wantError: errMissingPrefix.Error(),
	},
	{
		input:     testIDHex,
		wantError: errMissingPrefix.Error(),
	},
	{
		input:     "01010101",
		wantError: errMissingPrefix.Error(),
	},
	{
		input:     "qnode://01010101@123.124.125.126:3",
		wantError: `invalid node ID (wrong length, want 128 hex chars)`,
	},
	{
		input:     "qnode://01010101",
		wantError: `invalid node ID (wrong length, want 128 hex chars)`,
	},
	{
		// A secp256k1 public key, as node URLs carried before.
		input:     "qnode://" + testIDHex + testIDHex + "@127.0.0.1:52150",
		wantError: `invalid node ID (wrong length, want 128 hex chars)`,
	},
	{
		input:     "http://foobar",
		wantError: errMissingPrefix.Error(),
	},
	{
		input:     "://foo",
		wantError: errMissingPrefix.Error(),
	},
}

func TestParseNode(t *testing.T) {
	for _, test := range parseNodeTests {
		n, err := Parse(ValidSchemes, test.input)
		if test.wantError != "" {
			if err == nil {
				t.Errorf("test %q:\n  got nil error, expected %#q", test.input, test.wantError)
				continue
			} else if !strings.Contains(err.Error(), test.wantError) {
				t.Errorf("test %q:\n  got error %#q, expected %#q", test.input, err.Error(), test.wantError)
				continue
			}
		} else {
			if err != nil {
				t.Errorf("test %q:\n  unexpected error: %v", test.input, err)
				continue
			}
			if !reflect.DeepEqual(n, test.wantResult) {
				t.Errorf("test %q:\n  result mismatch:\ngot:  %#v\nwant: %#v", test.input, n, test.wantResult)
			}
		}
	}
}

func TestNodeString(t *testing.T) {
	for i, test := range parseNodeTests {
		if test.wantError == "" && strings.HasPrefix(test.input, "qnode://") {
			str := test.wantResult.String()
			if str != test.input {
				t.Errorf("test %d: Node.String() mismatch:\ngot:  %s\nwant: %s", i, str, test.input)
			}
		}
	}
}
