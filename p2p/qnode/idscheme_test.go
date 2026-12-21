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
	"bytes"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/qnr"
	"github.com/theQRL/go-qrl/rlp"
)

var (
	privkey = mustKey("b71c71a67e1177ad4e901695e1b4b9ee17ae16c6668d313eac2f96dbcda3f291b71c71a67e1177ad4e901695e1b4b9ee")
	pubkey  = privkey.Public()
)

func mustKey(hexseed string) *nodekey.PrivateKey {
	key, err := nodekey.HexToKey(hexseed)
	if err != nil {
		panic(err)
	}
	return key
}

func TestEmptyNodeID(t *testing.T) {
	var r qnr.Record
	if addr := ValidSchemes.NodeAddr(&r); addr != nil {
		t.Errorf("wrong address on empty record: got %v, want %v", addr, nil)
	}

	require.NoError(t, Sign(&r, privkey))
	// The ID is pinned: it must not change with the Go version, the platform or a
	// later version of the Falcon library, or every node would get a new identity.
	expected := "20b329e51f78e844a206a0b5f4aa70bd6f506425ef8cd056b166b043dbf678f012c5d755fb5d4d64dba099c742293d480aef01a3627e7925afb02d015c0b50b9"
	assert.Equal(t, expected, hex.EncodeToString(ValidSchemes.NodeAddr(&r)))
	assert.Equal(t, expected, PubkeyToID(pubkey).String())
}

// Checks that failure to sign leaves the record unmodified.
func TestSignError(t *testing.T) {
	// A record that is too big once the keys and the signature are added.
	var r qnr.Record
	r.Set(qnr.WithEntry("x", strings.Repeat("x", qnr.SizeLimit-4000)))
	before := append([]any(nil), r.AppendElements(nil)...)

	if err := Sign(&r, privkey); err == nil {
		t.Fatal("expected error from Sign")
	}
	if r.Signature() != nil {
		t.Fatal("record has a signature even though signing failed")
	}
	after := r.AppendElements(nil)
	beforeEnc, _ := rlp.EncodeToBytes(before)
	afterEnc, _ := rlp.EncodeToBytes(after)
	if !bytes.Equal(beforeEnc, afterEnc) {
		t.Fatal("record modified even though signing failed")
	}
}

// TestGetSetKeys tests encoding/decoding and setting/getting of the keys the
// falcon1024 scheme puts into a record.
func TestGetSetKeys(t *testing.T) {
	var r qnr.Record
	if err := Sign(&r, privkey); err != nil {
		t.Fatal(err)
	}

	var pk Falcon1024
	require.NoError(t, r.Load(&pk))
	assert.True(t, pubkey.Equal(pk.Key))

	var kem MLKEM1024
	require.NoError(t, r.Load(&kem))
	assert.Equal(t, privkey.KEM().EncapsulationKey().Bytes(), []byte(kem))
	assert.Equal(t, "falcon1024", r.IdentityScheme())
}

// TestRecordSize checks that a signed record with the usual entries fits the size limit
// with room to spare, also when its signature has the maximum length.
func TestRecordSize(t *testing.T) {
	var r qnr.Record
	r.Set(qnr.IP{127, 0, 0, 1})
	r.Set(qnr.UDP(30303))
	r.Set(qnr.TCP(30303))
	r.SetSeq(1 << 40)
	require.NoError(t, Sign(&r, privkey))
	enc, err := rlp.EncodeToBytes(&r)
	require.NoError(t, err)

	maxSize := len(enc) - len(r.Signature()) + nodekey.MaxSignatureSize
	if spare := qnr.SizeLimit - maxSize; spare < 200 {
		t.Fatalf("only %d bytes left for further entries in a record with a maximum-length signature", spare)
	}
}

// TestVerifyRecord checks that the falcon1024 scheme rejects every record that the node
// named by its key did not sign in exactly this form.
func TestVerifyRecord(t *testing.T) {
	otherKey := mustKey(strings.Repeat("17", nodekey.SeedSize))

	// content builds the unsigned content of a record.
	content := func(modify func(r *qnr.Record)) *qnr.Record {
		var r qnr.Record
		r.Set(qnr.IDFalcon1024)
		r.Set(Falcon1024{pubkey})
		r.Set(MLKEM1024(privkey.KEM().EncapsulationKey().Bytes()))
		r.Set(qnr.UDP(30303))
		r.SetSeq(7)
		if modify != nil {
			modify(&r)
		}
		return &r
	}
	sign := func(key *nodekey.PrivateKey, domain string, r *qnr.Record) []byte {
		enc, err := rlp.EncodeToBytes(r.AppendElements(nil))
		require.NoError(t, err)
		sig, err := key.Sign(domain, enc)
		require.NoError(t, err)
		return sig
	}

	good := content(nil)
	goodSig := sign(privkey, recordSigDomain, good)
	require.NoError(t, good.SetSig(Falcon1024ID{}, goodSig))
	if _, err := New(ValidSchemes, good); err != nil {
		t.Fatalf("valid record rejected: %v", err)
	}

	flipped := append([]byte(nil), goodSig...)
	flipped[len(flipped)-1] ^= 1

	tests := []struct {
		name   string
		record *qnr.Record
		sig    []byte
	}{
		{"modified signature", content(nil), flipped},
		{"empty signature", content(nil), []byte{}},
		{"signature of another key", content(nil), sign(otherKey, recordSigDomain, content(nil))},
		{"signature under another domain", content(nil), sign(privkey, "QRL node record v2", content(nil))},
		{"content changed after signing", content(func(r *qnr.Record) { r.Set(qnr.UDP(30304)) }), goodSig},
		{"sequence number changed after signing", content(func(r *qnr.Record) { r.SetSeq(8) }), goodSig},
		{"public key replaced", content(func(r *qnr.Record) { r.Set(Falcon1024{otherKey.Public()}) }), goodSig},
	}
	// Records whose content is not acceptable even with a matching signature.
	for _, c := range []struct {
		name   string
		modify func(r *qnr.Record)
	}{
		{"no ML-KEM key", func(r *qnr.Record) { r.Set(qnr.WithEntry("mlkem1024", []byte{})) }},
		{"short ML-KEM key", func(r *qnr.Record) {
			r.Set(MLKEM1024(privkey.KEM().EncapsulationKey().Bytes()[:nodekey.KEMPublicKeySize-1]))
		}},
		{"ML-KEM key with coefficients out of range", func(r *qnr.Record) {
			r.Set(MLKEM1024(bytes.Repeat([]byte{0xff}, nodekey.KEMPublicKeySize)))
		}},
		{"short public key", func(r *qnr.Record) {
			r.Set(qnr.WithEntry("falcon1024", pubkey.Bytes()[:nodekey.PublicKeySize-1]))
		}},
		{"weak public key", func(r *qnr.Record) {
			weak := make([]byte, nodekey.PublicKeySize)
			weak[0] = pubkey.Bytes()[0]
			r.Set(qnr.WithEntry("falcon1024", weak))
		}},
	} {
		r := content(c.modify)
		tests = append(tests, struct {
			name   string
			record *qnr.Record
			sig    []byte
		}{c.name, r, sign(privkey, recordSigDomain, r)})
	}

	for _, test := range tests {
		if err := test.record.SetSig(Falcon1024ID{}, test.sig); err == nil {
			t.Errorf("%s: record accepted", test.name)
		}
	}

	// A record that names another scheme, or none, is not accepted either.
	for _, scheme := range []string{"", "v4", "null"} {
		r := content(func(r *qnr.Record) { r.Set(qnr.ID(scheme)) })
		if err := r.SetSig(Falcon1024ID{}, sign(privkey, recordSigDomain, r)); err != nil {
			t.Fatalf("scheme %q: %v", scheme, err)
		}
		if _, err := New(ValidSchemes, r); err == nil {
			t.Errorf("record with identity scheme %q accepted", scheme)
		}
	}
}

// TestUnsignedNode checks that a node known only by ID and endpoint can't be passed off
// as a node with a record.
func TestUnsignedNode(t *testing.T) {
	id := PubkeyToID(pubkey)
	n := NewUnsigned(id, []byte{127, 0, 0, 1}, 30303, 30304)
	if n.ID() != id || n.TCP() != 30303 || n.UDP() != 30304 || !n.IP().Equal([]byte{127, 0, 0, 1}) {
		t.Fatalf("wrong node: %v", n)
	}
	if n.HasRecord() {
		t.Fatal("unsigned node claims to have a record")
	}
	if n.Pubkey() != nil {
		t.Fatal("unsigned node has a public key")
	}
	if _, err := New(ValidSchemes, n.Record()); err == nil {
		t.Fatal("record of an unsigned node passed verification")
	}

	var r qnr.Record
	require.NoError(t, Sign(&r, privkey))
	signed, err := New(ValidSchemes, &r)
	require.NoError(t, err)
	if !signed.HasRecord() {
		t.Fatal("signed node claims to have no record")
	}
	if !signed.Pubkey().Equal(pubkey) {
		t.Fatal("signed node has the wrong public key")
	}
	if signed.ID() != id {
		t.Fatal("signed node has the wrong ID")
	}
}
