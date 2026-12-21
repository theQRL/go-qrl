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
	"errors"
	"fmt"
	"io"

	"github.com/theQRL/go-qrl/crypto"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/qnr"
	"github.com/theQRL/go-qrl/rlp"
	"github.com/theQRL/go-qrllib/crypto/mlkem1024"
)

// ValidSchemes is a List of known secure identity schemes.
var ValidSchemes = qnr.SchemeMap{
	"falcon1024": Falcon1024ID{},
}

// ValidSchemesForTesting is a List of identity schemes for testing.
var ValidSchemesForTesting = qnr.SchemeMap{
	"falcon1024": Falcon1024ID{},
	"null":       NullID{},
}

const (
	// recordSigDomain is the domain tag of the signature on a node record.
	recordSigDomain = "QRL node record v1"

	// nodeIDDomain prefixes the public key when the node ID is derived from it,
	// so that the ID is not the hash any other protocol takes of the same key.
	nodeIDDomain = "QRL node ID v1"
)

var (
	errNoKEMKey      = errors.New("record has no ML-KEM-1024 key")
	errInvalidKEMKey = errors.New("invalid ML-KEM-1024 key in record")
)

// Falcon1024ID is the "falcon1024" identity scheme.
//
// A record of this scheme carries the node's Falcon-1024 public key in the "falcon1024"
// entry and its ML-KEM-1024 key in the "mlkem1024" entry. The signature is a Falcon-1024
// signature of the record content. The node ID is the Keccak-256 hash of the public key,
// taken under a domain prefix.
type Falcon1024ID struct{}

// Sign signs a record using the falcon1024 scheme.
func Sign(r *qnr.Record, privkey *nodekey.PrivateKey) error {
	// Copy r to avoid modifying it if signing fails.
	cpy := *r
	cpy.Set(qnr.IDFalcon1024)
	cpy.Set(Falcon1024{privkey.Public()})
	cpy.Set(MLKEM1024(privkey.KEM().EncapsulationKey().Bytes()))

	content, err := rlp.EncodeToBytes(cpy.AppendElements(nil))
	if err != nil {
		return err
	}
	sig, err := privkey.Sign(recordSigDomain, content)
	if err != nil {
		return err
	}
	if err = cpy.SetSig(Falcon1024ID{}, sig); err == nil {
		*r = cpy
	}
	return err
}

func (Falcon1024ID) Verify(r *qnr.Record, sig []byte) error {
	var entry falcon1024raw
	if err := r.Load(&entry); err != nil {
		return err
	}
	pubkey, err := nodekey.ParsePublicKey(entry)
	if err != nil {
		return fmt.Errorf("invalid public key: %w", err)
	}
	// The key agreement key is part of the identity: a record without a usable
	// one is not a valid record of this scheme.
	var kem MLKEM1024
	if err := r.Load(&kem); err != nil {
		return errNoKEMKey
	}
	if _, err := mlkem1024.NewEncapsulationKey(kem); err != nil {
		return errInvalidKEMKey
	}

	content, err := rlp.EncodeToBytes(r.AppendElements(nil))
	if err != nil {
		return err
	}
	if !pubkey.Verify(recordSigDomain, content, sig) {
		return qnr.ErrInvalidSig
	}
	return nil
}

func (Falcon1024ID) NodeAddr(r *qnr.Record) []byte {
	var entry falcon1024raw
	if err := r.Load(&entry); err != nil || len(entry) != nodekey.PublicKeySize {
		return nil
	}
	return crypto.Keccak256([]byte(nodeIDDomain), entry)
}

// PubkeyToID derives the node ID that belongs to the given public key.
func PubkeyToID(key *nodekey.PublicKey) ID {
	return ID(crypto.Keccak256Hash([]byte(nodeIDDomain), key.Bytes()))
}

// Falcon1024 is the "falcon1024" key, which holds the public key of the node.
type Falcon1024 struct {
	Key *nodekey.PublicKey
}

func (v Falcon1024) QNRKey() string { return "falcon1024" }

// EncodeRLP implements rlp.Encoder.
func (v Falcon1024) EncodeRLP(w io.Writer) error {
	return rlp.Encode(w, v.Key.Bytes())
}

// DecodeRLP implements rlp.Decoder.
func (v *Falcon1024) DecodeRLP(s *rlp.Stream) error {
	buf, err := s.Bytes()
	if err != nil {
		return err
	}
	pk, err := nodekey.ParsePublicKey(buf)
	if err != nil {
		return err
	}
	v.Key = pk
	return nil
}

// falcon1024raw is an unparsed Falcon-1024 public key entry.
type falcon1024raw []byte

func (falcon1024raw) QNRKey() string { return "falcon1024" }

// MLKEM1024 is the "mlkem1024" key, which holds the ML-KEM-1024 encapsulation key of the
// node. Other nodes use it to agree on a secret with the node.
type MLKEM1024 []byte

func (MLKEM1024) QNRKey() string { return "mlkem1024" }

// unsignedID is the identity scheme of nodes that are known by their ID and endpoint
// only, see NewUnsigned. Their record carries no key and an empty signature.
type unsignedID struct{}

func (unsignedID) Verify(r *qnr.Record, sig []byte) error {
	if len(sig) != 0 {
		return qnr.ErrInvalidSig
	}
	return nil
}

func (unsignedID) NodeAddr(r *qnr.Record) []byte {
	return nil
}

// NullID is the "null" QNR identity scheme. This scheme stores the node
// ID in the record without any signature.
type NullID struct{}

func (NullID) Verify(r *qnr.Record, sig []byte) error {
	return nil
}

func (NullID) NodeAddr(r *qnr.Record) []byte {
	var id ID
	r.Load(qnr.WithEntry("nulladdr", &id))
	return id[:]
}

func SignNull(r *qnr.Record, id ID) *Node {
	r.Set(qnr.ID("null"))
	r.Set(qnr.WithEntry("nulladdr", id))
	if err := r.SetSig(NullID{}, []byte{}); err != nil {
		panic(err)
	}
	return &Node{r: *r, id: id}
}
