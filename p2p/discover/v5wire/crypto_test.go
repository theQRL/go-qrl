// Copyright 2020 The go-ethereum Authors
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

package v5wire

import (
	"bytes"
	"testing"

	"github.com/theQRL/go-qrl/common/hexutil"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
)

func TestVector_KDF(t *testing.T) {
	var (
		secret     = bytes.Repeat([]byte{0x11}, nodekey.SharedKeySize)
		ciphertext = bytes.Repeat([]byte{0x22}, nodekey.KEMCiphertextSize)
		cdata      = hexutil.MustDecode("0x000000000000000000000000000000007071646973630001010102030405060708090a0b0c00280102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f200000000000000000")
		idA        = qnode.HexID("0xaaaa8419e9f49d0083561b48287df592939a8d19947d8c0ef88f2a4856a69fbbaaaa8419e9f49d0083561b48287df592939a8d19947d8c0ef88f2a4856a69fbb")
		idB        = qnode.HexID("0xbbbb9d047f0488c0b5a93c1c3f2d8bafc7c8ff337024a55434a0d0555de64db9bbbb9d047f0488c0b5a93c1c3f2d8bafc7c8ff337024a55434a0d0555de64db9")
	)
	s := deriveKeys(secret, idA, idB, cdata, ciphertext)
	t.Logf("shared-secret = %#x", secret)
	t.Logf("ciphertext = 1568 bytes of 0x22")
	t.Logf("node-id-a = %#x", idA.Bytes())
	t.Logf("node-id-b = %#x", idB.Bytes())
	t.Logf("challenge-data = %#x", cdata)
	check(t, "initiator-key", s.writeKey, hexutil.MustDecode("0x88b0b90dfe6eb9746b9857c74fd84d764df0eebc1ee452aba08c3db863c0dbf4"))
	check(t, "recipient-key", s.readKey, hexutil.MustDecode("0x300e9fe62037c665202bf040c80182ce20ee6649194ef68ea53b3a6d0bbb3804"))
}

func TestDeriveKeys(t *testing.T) {
	t.Parallel()

	var (
		secret = bytes.Repeat([]byte{1}, nodekey.SharedKeySize)
		ct     = bytes.Repeat([]byte{2}, nodekey.KEMCiphertextSize)
		n1     = qnode.ID{1}
		n2     = qnode.ID{2}
		cdata  = []byte{1, 2, 3, 4}
	)
	base := deriveKeys(secret, n1, n2, cdata, ct)
	if base == nil {
		t.Fatal("key derivation failed")
	}
	if len(base.writeKey) != 32 || len(base.readKey) != 32 {
		t.Fatalf("keys have %d and %d bytes, want 32", len(base.writeKey), len(base.readKey))
	}
	if bytes.Equal(base.writeKey, base.readKey) {
		t.Fatal("both directions have the same key")
	}
	again := deriveKeys(secret, n1, n2, cdata, ct)
	if !bytes.Equal(base.writeKey, again.writeKey) || !bytes.Equal(base.readKey, again.readKey) {
		t.Fatal("the same input gave different keys")
	}

	// Every input must go into the keys.
	otherCT := bytes.Clone(ct)
	otherCT[len(otherCT)-1] ^= 1
	others := map[string]*session{
		"other secret":         deriveKeys(bytes.Repeat([]byte{3}, nodekey.SharedKeySize), n1, n2, cdata, ct),
		"other initiator":      deriveKeys(secret, qnode.ID{9}, n2, cdata, ct),
		"other recipient":      deriveKeys(secret, n1, qnode.ID{9}, cdata, ct),
		"nodes swapped":        deriveKeys(secret, n2, n1, cdata, ct),
		"other challenge data": deriveKeys(secret, n1, n2, []byte{1, 2, 3, 5}, ct),
		"other ciphertext":     deriveKeys(secret, n1, n2, cdata, otherCT),
	}
	for name, s := range others {
		if bytes.Equal(s.writeKey, base.writeKey) || bytes.Equal(s.readKey, base.readKey) {
			t.Errorf("%s: same key", name)
		}
		if bytes.Equal(s.writeKey, base.readKey) || bytes.Equal(s.readKey, base.writeKey) {
			t.Errorf("%s: key of the opposite direction", name)
		}
	}
}

// This test checks that the secret created for a node record is the one the owner of
// the record recovers.
func TestEncapsulate(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	secret, ciphertext, err := encapsulate(net.nodeB.n())
	if err != nil {
		t.Fatal(err)
	}
	if len(ciphertext) != nodekey.KEMCiphertextSize || len(secret) != nodekey.SharedKeySize {
		t.Fatalf("ciphertext has %d bytes, secret %d", len(ciphertext), len(secret))
	}
	got, err := testKeyB.KEM().Decapsulate(ciphertext)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, secret) {
		t.Fatal("recipient recovered another secret")
	}
	// Another node does not get the secret.
	other, err := testKeyA.KEM().Decapsulate(ciphertext)
	if err == nil && bytes.Equal(other, secret) {
		t.Fatal("another node recovered the secret")
	}

	// A node without record has no key to encapsulate to.
	unsigned := qnode.NewUnsigned(net.nodeB.id(), net.nodeB.n().IP(), 30303, 30303)
	if _, _, err := encapsulate(unsigned); err == nil {
		t.Fatal("encapsulated to a node without record")
	}
}

func TestIDSignature(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	var (
		destID = net.nodeB.id()
		ct     = bytes.Repeat([]byte{7}, nodekey.KEMCiphertextSize)
		cdata  = bytes.Repeat([]byte{8}, 79)
	)
	sig, err := makeIDSignature(testKeyA, cdata, ct, destID)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyIDSignature(sig, net.nodeA.n(), cdata, ct, destID); err != nil {
		t.Fatalf("valid signature rejected: %v", err)
	}

	otherCT := bytes.Clone(ct)
	otherCT[0] ^= 1
	otherCdata := bytes.Clone(cdata)
	otherCdata[len(otherCdata)-1] ^= 1
	otherSig := bytes.Clone(sig)
	otherSig[len(otherSig)/2] ^= 1

	if err := verifyIDSignature(sig, net.nodeB.n(), cdata, ct, destID); err != errInvalidNonceSig {
		t.Errorf("signature accepted for another node: %v", err)
	}
	if err := verifyIDSignature(sig, net.nodeA.n(), otherCdata, ct, destID); err != errInvalidNonceSig {
		t.Errorf("signature accepted for another challenge: %v", err)
	}
	if err := verifyIDSignature(sig, net.nodeA.n(), cdata, otherCT, destID); err != errInvalidNonceSig {
		t.Errorf("signature accepted for another ciphertext: %v", err)
	}
	if err := verifyIDSignature(sig, net.nodeA.n(), cdata, ct, net.nodeA.id()); err != errInvalidNonceSig {
		t.Errorf("signature accepted for another recipient: %v", err)
	}
	if err := verifyIDSignature(otherSig, net.nodeA.n(), cdata, ct, destID); err != errInvalidNonceSig {
		t.Errorf("modified signature accepted: %v", err)
	}
	if err := verifyIDSignature(nil, net.nodeA.n(), cdata, ct, destID); err != errInvalidNonceSig {
		t.Errorf("empty signature accepted: %v", err)
	}

	// The signature is made under a domain of its own. A signature of the same
	// hash under the domain of node records is not an identity proof.
	recordSig, err := testKeyA.Sign("QRL node record v1", idNonceHash(cdata, ct, destID))
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyIDSignature(recordSig, net.nodeA.n(), cdata, ct, destID); err != errInvalidNonceSig {
		t.Errorf("signature of another domain accepted: %v", err)
	}

	// Nodes of other identity schemes can't be verified.
	var r qnr.Record
	null := qnode.SignNull(&r, qnode.ID{1})
	if err := verifyIDSignature(sig, null, cdata, ct, destID); err == nil || err == errInvalidNonceSig {
		t.Errorf("wrong error for node with unknown identity scheme: %v", err)
	}
}

func check(t *testing.T, what string, x, y []byte) {
	t.Helper()

	if !bytes.Equal(x, y) {
		t.Errorf("wrong %s: %#x != %#x", what, x, y)
	} else {
		t.Logf("%s = %#x", what, x)
	}
}
