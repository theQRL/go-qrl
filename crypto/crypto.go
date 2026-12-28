// Copyright 2014 The go-ethereum Authors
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

package crypto

import (
	"hash"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/rlp"
)

// KeccakState wraps sha3.state. In addition to the usual hash methods, it also supports
// Read to get a variable amount of data from the hash state. Read is faster than Sum
// because it doesn't copy the internal state, but also modifies the internal state.
type KeccakState interface {
	hash.Hash
	Read([]byte) (int, error)
}

// HashData hashes the provided data using the KeccakState and returns a 32 byte hash
func HashData(kh KeccakState, data []byte) (h common.Hash) {
	kh.Reset()
	kh.Write(data)
	kh.Read(h[:])
	return h
}

// CreateAddress creates a qrl address given the bytes and the nonce
func CreateAddress(b common.Address, nonce uint64) common.Address {
	data, _ := rlp.EncodeToBytes([]any{b, nonce})
	return keccakToAddress(data)
}

// CreateAddress2 creates a qrl address for a CREATE2 invocation given the
// sender address, a 64-byte salt and the Keccak-512 hash of the init code.
//
// The salt is 512 bits wide to match the VM stack word. Callers that hold a
// narrower value should left-pad to 64 bytes.
func CreateAddress2(b common.Address, salt [64]byte, inithash common.Hash512) common.Address {
	return keccakToAddress([]byte{0xff}, b.Bytes(), salt[:], inithash[:])
}

// addressDomain prefixes every Keccak-512 input used to derive a QRL
// address. It isolates address hashes from any other Keccak-512 use in the
// ecosystem so collisions in one protocol can't be carried into another.
var addressDomain = []byte("QRL-ADDR-v1")

// keccakToAddress derives a 64-byte address as
//
//	address = Keccak-512(addressDomain || data...)
//
// Using the full 64-byte digest yields 2^256 collision resistance under the
// birthday bound, matching SHAKE256's maximum security strength.
func keccakToAddress(data ...[]byte) common.Address {
	parts := make([][]byte, 0, len(data)+1)
	parts = append(parts, addressDomain)
	parts = append(parts, data...)
	h := Keccak512(parts...)
	return common.BytesToAddress(h[len(h)-common.AddressLength:])
}
