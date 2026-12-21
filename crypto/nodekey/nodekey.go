// Package nodekey implements the post-quantum key of a peer-to-peer node.
//
// A node key is a Falcon-1024 signing key. It is created from a 48-byte seed,
// and the seed is what gets stored: the key file holds it as 96 hexadecimal
// characters. The same seed also yields an ML-KEM-1024 key (see
// [PrivateKey.KEM]), which lets other nodes agree on a secret with this node
// without asking it to sign anything.
//
// Both parameter sets are the NIST security level 5 ones. Falcon-1024 is the
// round-3 submission as implemented by go-qrllib, not the final FIPS 206, so
// everything that carries a signature or a public key on the wire names the
// scheme it uses.
//
// Falcon has no context string. Every signature made here is therefore taken
// over the message prefixed with a domain tag, so that a signature made for
// one purpose (a node record, a handshake, a DNS tree root) can never be
// presented for another.
package nodekey

import (
	"bufio"
	"crypto/rand"
	"crypto/sha3"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrllib/crypto/falcon1024"
	"github.com/theQRL/go-qrllib/crypto/mlkem1024"
)

const (
	// SeedSize is the size in bytes of the seed a node key is created from.
	SeedSize = falcon1024.SeedSize

	// PublicKeySize is the size in bytes of an encoded public key.
	PublicKeySize = falcon1024.PublicKeySize

	// MaxSignatureSize is the maximum size in bytes of a signature. Signatures
	// vary in length; they are about 1271 bytes on average.
	MaxSignatureSize = falcon1024.MaxSignatureSize

	// KEMPublicKeySize is the size in bytes of an encoded ML-KEM-1024
	// encapsulation key.
	KEMPublicKeySize = mlkem1024.EncapsulationKeySize

	// KEMCiphertextSize is the size in bytes of an ML-KEM-1024 ciphertext.
	KEMCiphertextSize = mlkem1024.CiphertextSize

	// SharedKeySize is the size in bytes of the secret an ML-KEM-1024
	// encapsulation yields.
	SharedKeySize = mlkem1024.SharedKeySize
)

// kemSeedDomain separates the ML-KEM seed from every other use of the node
// seed. Falcon key generation absorbs the bare seed into SHAKE256; this
// derivation absorbs the tag followed by the seed, which is a different input.
const kemSeedDomain = "QRL node key: ML-KEM-1024 seed v1"

var (
	errSeedSize      = fmt.Errorf("invalid seed length, need %d bytes", SeedSize)
	errNilPrivateKey = errors.New("nil private key")
)

// PublicKey is the public half of a node key.
type PublicKey struct {
	key *falcon1024.PublicKey
	enc []byte
}

// ParsePublicKey decodes a public key. It rejects malformed and weak keys.
func ParsePublicKey(b []byte) (*PublicKey, error) {
	if len(b) != PublicKeySize {
		return nil, fmt.Errorf("invalid public key length %d, need %d", len(b), PublicKeySize)
	}
	key, err := falcon1024.NewPublicKey(b)
	if err != nil {
		return nil, err
	}
	return &PublicKey{key: key, enc: key.Bytes()}, nil
}

// Bytes returns the encoded public key. The result must not be modified.
func (pub *PublicKey) Bytes() []byte {
	if pub == nil {
		return nil
	}
	return pub.enc
}

// Equal reports whether two public keys are the same key.
func (pub *PublicKey) Equal(other *PublicKey) bool {
	if pub == nil || other == nil {
		return false
	}
	return pub.key.Equal(other.key)
}

// Verify reports whether sig is a signature of msg under the given domain.
func (pub *PublicKey) Verify(domain string, msg, sig []byte) bool {
	if pub == nil || len(sig) > MaxSignatureSize {
		return false
	}
	return falcon1024.Verify(pub.key, signingInput(domain, msg), sig)
}

// PrivateKey is a node key.
type PrivateKey struct {
	seed [SeedSize]byte
	key  *falcon1024.PrivateKey
	pub  *PublicKey

	kemOnce sync.Once
	kem     *mlkem1024.DecapsulationKey
}

// GenerateKey creates a new node key from the system's random source.
func GenerateKey() (*PrivateKey, error) {
	var seed [SeedSize]byte
	if _, err := io.ReadFull(rand.Reader, seed[:]); err != nil {
		return nil, err
	}
	return FromSeed(seed[:])
}

// FromSeed creates the node key that belongs to the given seed.
func FromSeed(seed []byte) (*PrivateKey, error) {
	if len(seed) != SeedSize {
		return nil, errSeedSize
	}
	key, err := falcon1024.NewPrivateKeyFromSeed(seed)
	if err != nil {
		return nil, err
	}
	pub, ok := key.Public().(*falcon1024.PublicKey)
	if !ok {
		return nil, errors.New("node key has no public key")
	}
	priv := &PrivateKey{key: key, pub: &PublicKey{key: pub, enc: pub.Bytes()}}
	copy(priv.seed[:], seed)
	return priv, nil
}

// Seed returns a copy of the seed the key was created from.
func (priv *PrivateKey) Seed() []byte {
	return append([]byte(nil), priv.seed[:]...)
}

// Public returns the public half of the key.
func (priv *PrivateKey) Public() *PublicKey {
	if priv == nil {
		return nil
	}
	return priv.pub
}

// Sign signs msg under the given domain. Signatures are randomized: signing
// the same message twice gives two different signatures.
func (priv *PrivateKey) Sign(domain string, msg []byte) ([]byte, error) {
	if priv == nil {
		return nil, errNilPrivateKey
	}
	return falcon1024.SignDetached(nil, priv.key, signingInput(domain, msg))
}

// KEM returns the ML-KEM-1024 decapsulation key that belongs to the node key.
// It is derived from the seed, so it needs no storage of its own.
func (priv *PrivateKey) KEM() *mlkem1024.DecapsulationKey {
	priv.kemOnce.Do(func() {
		input := make([]byte, 0, len(kemSeedDomain)+SeedSize)
		input = append(input, kemSeedDomain...)
		input = append(input, priv.seed[:]...)
		kemSeed := sha3.SumSHAKE256(input, mlkem1024.SeedSize)
		clear(input)

		kem, err := mlkem1024.NewDecapsulationKey(kemSeed)
		clear(kemSeed)
		if err != nil {
			// The seed has the right length, which is all that is checked.
			panic("nodekey: can't derive ML-KEM key: " + err.Error())
		}
		priv.kem = kem
	})
	return priv.kem
}

// signingInput prefixes msg with the domain tag. The tag carries its length,
// so no two domains can produce the same input for different messages.
func signingInput(domain string, msg []byte) []byte {
	if len(domain) == 0 || len(domain) > 255 {
		panic("nodekey: signature domain must be between 1 and 255 bytes long")
	}
	input := make([]byte, 0, 1+len(domain)+len(msg))
	input = append(input, byte(len(domain)))
	input = append(input, domain...)
	return append(input, msg...)
}

// HexToKey creates a node key from a hex-encoded seed.
func HexToKey(hexseed string) (*PrivateKey, error) {
	seed, err := hex.DecodeString(hexseed)
	if byteErr, ok := err.(hex.InvalidByteError); ok {
		return nil, fmt.Errorf("invalid hex character %q in node key", byte(byteErr))
	} else if err != nil {
		return nil, errors.New("invalid hex data for node key")
	}
	if len(seed) != SeedSize {
		return nil, fmt.Errorf("invalid node key length, need %d hex characters", 2*SeedSize)
	}
	return FromSeed(seed)
}

// LoadKey loads a node key from the given file. The file holds the seed as
// hexadecimal characters, optionally followed by a line break.
func LoadKey(file string) (*PrivateKey, error) {
	fd, err := os.Open(file)
	if err != nil {
		return nil, err
	}
	defer fd.Close()

	r := bufio.NewReader(fd)
	buf := make([]byte, 2*SeedSize)
	n, err := common.ReadASCII(buf, r)
	if err != nil {
		return nil, err
	} else if n != len(buf) {
		return nil, fmt.Errorf("key file too short, want %d hex characters", len(buf))
	}
	if err := checkKeyFileEnd(r); err != nil {
		return nil, err
	}
	return HexToKey(string(buf))
}

// checkKeyFileEnd skips over additional newlines at the end of a key file.
func checkKeyFileEnd(r *bufio.Reader) error {
	for i := 0; ; i++ {
		b, err := r.ReadByte()
		switch {
		case err == io.EOF:
			return nil
		case err != nil:
			return err
		case b != '\n' && b != '\r':
			return fmt.Errorf("invalid character %q at end of key file", b)
		case i >= 2:
			return fmt.Errorf("key file too long, want %d hex characters", 2*SeedSize)
		}
	}
}

// SaveKey saves a node key to the given file with restrictive permissions.
// The seed is saved hex-encoded.
func SaveKey(file string, key *PrivateKey) error {
	return os.WriteFile(file, []byte(hex.EncodeToString(key.seed[:])), 0600)
}
