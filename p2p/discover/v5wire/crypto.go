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
	"crypto/sha512"
	"errors"
	"fmt"
	"io"

	"github.com/theQRL/go-qrl/crypto/cipher"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrllib/crypto/mlkem1024"
	"golang.org/x/crypto/hkdf"
)

const (
	// Encryption/authentication parameters.
	aesKeySize = 32

	// idSigDomain is the domain tag of the identity proof signature.
	idSigDomain = "QRL discovery identity proof v1"

	idSigText = "QRL discovery identity proof"
	kdfText   = "QRL discovery key agreement"
)

// Nonce represents a nonce used for AES/GCM.
type Nonce [cipher.GCMNonceSize]byte

// idNonceHash computes the ID signature hash used in the handshake. All three inputs
// have a fixed length, so they are hashed one after the other.
func idNonceHash(challenge, ciphertext []byte, destID qnode.ID) []byte {
	h := sha512.New()
	h.Write([]byte(idSigText))
	h.Write(challenge)
	h.Write(ciphertext)
	h.Write(destID[:])
	return h.Sum(nil)
}

// makeIDSignature creates the ID nonce signature. The signature covers the challenge
// of the recipient, the ciphertext of the key agreement and the ID of the recipient.
func makeIDSignature(key *nodekey.PrivateKey, challenge, ciphertext []byte, destID qnode.ID) ([]byte, error) {
	return key.Sign(idSigDomain, idNonceHash(challenge, ciphertext, destID))
}

// verifyIDSignature checks that signature over idnonce was made by the given node.
func verifyIDSignature(sig []byte, n *qnode.Node, challenge, ciphertext []byte, destID qnode.ID) error {
	switch idscheme := n.Record().IdentityScheme(); idscheme {
	case "falcon1024":
		pubkey := n.Pubkey()
		if pubkey == nil {
			return errors.New("no falcon1024 public key in record")
		}
		if !pubkey.Verify(idSigDomain, idNonceHash(challenge, ciphertext, destID), sig) {
			return errInvalidNonceSig
		}
		return nil
	default:
		return fmt.Errorf("can't verify ID nonce signature against scheme %q", idscheme)
	}
}

// encapsulate creates a shared secret for the given node, and the ciphertext from
// which the node recovers the secret. It uses the ML-KEM-1024 key in the node record.
func encapsulate(n *qnode.Node) (secret, ciphertext []byte, err error) {
	var key qnode.MLKEM1024
	if err := n.Load(&key); err != nil {
		return nil, nil, errors.New("can't find ML-KEM-1024 key for recipient")
	}
	ek, err := mlkem1024.NewEncapsulationKey(key)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid ML-KEM-1024 key for recipient: %v", err)
	}
	return ek.Encapsulate()
}

// deriveKeys creates the session keys. n1 is the ID of the node that initiated the
// handshake, n2 the ID of the recipient. The returned session has the keys of n1: its
// write key encrypts what n1 sends.
func deriveKeys(secret []byte, n1, n2 qnode.ID, challenge, ciphertext []byte) *session {
	cthash := sha512.Sum512(ciphertext)
	var info = make([]byte, 0, len(kdfText)+len(n1)+len(n2)+len(cthash))
	info = append(info, kdfText...)
	info = append(info, n1[:]...)
	info = append(info, n2[:]...)
	info = append(info, cthash[:]...)

	kdf := hkdf.New(sha512.New, secret, challenge, info)
	sec := session{writeKey: make([]byte, aesKeySize), readKey: make([]byte, aesKeySize)}
	if _, err := io.ReadFull(kdf, sec.writeKey); err != nil {
		return nil
	}
	if _, err := io.ReadFull(kdf, sec.readKey); err != nil {
		return nil
	}
	return &sec
}
