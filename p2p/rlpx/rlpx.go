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

// Package rlpx implements the RLPx transport protocol.
//
// This is the post-quantum form of the protocol. It is not compatible with the RLPx v4
// handshake and framing of Ethereum.
//
// # Handshake
//
// A node is identified by its Falcon-1024 public key; its node ID is a hash of that key.
// The initiator of a connection knows the ID of the node it dials. The handshake consists
// of four messages, each sent with a two-byte big-endian length in front:
//
//	initiator -> recipient   hello     version, nonce, ephemeral ML-KEM-1024 key
//	recipient -> initiator   ack       version, nonce, ML-KEM-1024 ciphertext
//	recipient -> initiator   identity  sealed: public key, signature
//	initiator -> recipient   identity  sealed: public key, signature
//
// The ML-KEM exchange gives both sides a shared secret that only they know. The key it
// is made with is used for this one connection only, so a node key that leaks later does
// not reveal the content of earlier connections.
//
// Each side then proves its identity with a signature of a SHA-512 hash of everything
// exchanged so far, together with its own public key. The initiator's signature also
// covers the recipient's public key. A signature made in one handshake is therefore of
// no use in any other, and a party in the middle that replaces the ML-KEM key or the
// ciphertext invalidates both signatures.
//
// The two identity messages are encrypted with AES-256-GCM under keys derived from the
// shared secret, one key per direction, each used for that one message. A valid identity
// message thus also shows that its sender knows the shared secret. The initiator checks
// the recipient's key against the node ID it dialed and verifies the signature before it
// sends its own identity, so the initiator's identity is only revealed to the node it
// meant to reach.
//
// All keys are derived with HKDF-SHA-512 from the shared secret, salted with a hash of
// the handshake messages. The session keys depend on all four messages.
//
// # Framing
//
// After the handshake each message is sent as one frame. A frame is two AES-256-GCM
// ciphertexts: a header holding the three-byte size of the frame data, and the frame
// data. Each direction of the connection has its own key. Nonces are a counter that
// starts at zero and is incremented for every ciphertext, so a frame that is dropped,
// repeated, reordered or modified makes authentication fail on the receiving side.
package rlpx

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha512"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"time"

	"github.com/golang/snappy"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/rlp"
	"github.com/theQRL/go-qrllib/crypto/mlkem1024"
	"golang.org/x/crypto/hkdf"
)

// Conn is an RLPx network connection. It wraps a low-level network connection. The
// underlying connection should not be used for other activity when it is wrapped by Conn.
//
// Before sending messages, a handshake must be performed by calling the Handshake method.
// This type is not generally safe for concurrent use, but reading and writing of messages
// may happen concurrently after the handshake.
type Conn struct {
	dialDest *qnode.ID
	conn     net.Conn
	session  *sessionState

	// These are the buffers for snappy compression.
	// Compression is enabled if they are non-nil.
	snappyReadBuffer  []byte
	snappyWriteBuffer []byte
}

// sessionState contains the session keys.
type sessionState struct {
	enc frameCipher
	dec frameCipher

	rbuf readBuffer
	wbuf writeBuffer
}

// frameCipher is one direction of a session: the AES-256-GCM instance for the key of
// that direction, and the counter its nonces are taken from.
type frameCipher struct {
	aead  cipher.AEAD
	count uint64
	nonce [nonceSize]byte
}

func newFrameCipher(key []byte) (frameCipher, error) {
	if len(key) != keyLen {
		return frameCipher{}, fmt.Errorf("invalid frame key length %d, need %d", len(key), keyLen)
	}
	aead, err := newAEAD(key)
	if err != nil {
		return frameCipher{}, err
	}
	return frameCipher{aead: aead}, nil
}

func newAEAD(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

// nextNonce returns the nonce for the next ciphertext. The returned slice is valid until
// the next call.
func (c *frameCipher) nextNonce() ([]byte, error) {
	if c.count == math.MaxUint64 {
		return nil, errNonceExhausted
	}
	binary.BigEndian.PutUint64(c.nonce[nonceSize-8:], c.count)
	c.count++
	return c.nonce[:], nil
}

// NewConn wraps the given network connection. If dialDest is non-nil, the connection
// behaves as the initiator during the handshake, and the handshake only succeeds if the
// remote side proves to be the node with that ID.
func NewConn(conn net.Conn, dialDest *qnode.ID) *Conn {
	return &Conn{
		dialDest: dialDest,
		conn:     conn,
	}
}

// SetSnappy enables or disables snappy compression of messages. This is usually called
// after the devp2p Hello message exchange when the negotiated version indicates that
// compression is available on both ends of the connection.
func (c *Conn) SetSnappy(snappy bool) {
	if snappy {
		c.snappyReadBuffer = []byte{}
		c.snappyWriteBuffer = []byte{}
	} else {
		c.snappyReadBuffer = nil
		c.snappyWriteBuffer = nil
	}
}

// SetReadDeadline sets the deadline for all future read operations.
func (c *Conn) SetReadDeadline(time time.Time) error {
	return c.conn.SetReadDeadline(time)
}

// SetWriteDeadline sets the deadline for all future write operations.
func (c *Conn) SetWriteDeadline(time time.Time) error {
	return c.conn.SetWriteDeadline(time)
}

// SetDeadline sets the deadline for all future read and write operations.
func (c *Conn) SetDeadline(time time.Time) error {
	return c.conn.SetDeadline(time)
}

// Read reads a message from the connection.
// The returned data buffer is valid until the next call to Read.
func (c *Conn) Read() (code uint64, data []byte, wireSize int, err error) {
	if c.session == nil {
		panic("can't ReadMsg before handshake")
	}

	frame, err := c.session.readFrame(c.conn)
	if err != nil {
		return 0, nil, 0, err
	}
	code, data, err = rlp.SplitUint64(frame)
	if err != nil {
		return 0, nil, 0, fmt.Errorf("invalid message code: %v", err)
	}
	wireSize = len(data)

	// If snappy is enabled, verify and decompress message.
	if c.snappyReadBuffer != nil {
		var actualSize int
		actualSize, err = snappy.DecodedLen(data)
		if err != nil {
			return code, nil, 0, err
		}
		if actualSize > maxUint24 {
			return code, nil, 0, errPlainMessageTooLarge
		}
		c.snappyReadBuffer = growslice(c.snappyReadBuffer, actualSize)
		data, err = snappy.Decode(c.snappyReadBuffer, data)
	}
	return code, data, wireSize, err
}

func (h *sessionState) readFrame(conn io.Reader) ([]byte, error) {
	h.rbuf.reset()

	// Read and open the frame header to get the frame size. The size is not acted
	// upon before it is authenticated.
	header, err := h.rbuf.read(conn, frameHeaderSize)
	if err != nil {
		return nil, err
	}
	nonce, err := h.dec.nextNonce()
	if err != nil {
		return nil, err
	}
	size, err := h.dec.aead.Open(header[:0], nonce, header, nil)
	if err != nil {
		return nil, errBadHeader
	}
	fsize := readUint24(size)

	// Read and open the frame content.
	frame, err := h.rbuf.read(conn, int(fsize)+tagLen)
	if err != nil {
		return nil, err
	}
	if nonce, err = h.dec.nextNonce(); err != nil {
		return nil, err
	}
	data, err := h.dec.aead.Open(frame[:0], nonce, frame, nil)
	if err != nil {
		return nil, errBadFrame
	}
	return data, nil
}

// Write writes a message to the connection.
//
// Write returns the written size of the message data. This may be less than or equal to
// len(data) depending on whether snappy compression is enabled.
func (c *Conn) Write(code uint64, data []byte) (uint32, error) {
	if c.session == nil {
		panic("can't WriteMsg before handshake")
	}
	if len(data) > maxUint24 {
		return 0, errPlainMessageTooLarge
	}
	if c.snappyWriteBuffer != nil {
		// Ensure the buffer has sufficient size.
		// Package snappy will allocate its own buffer if the provided
		// one is smaller than MaxEncodedLen.
		c.snappyWriteBuffer = growslice(c.snappyWriteBuffer, snappy.MaxEncodedLen(len(data)))
		data = snappy.Encode(c.snappyWriteBuffer, data)
	}

	wireSize := uint32(len(data))
	err := c.session.writeFrame(c.conn, code, data)
	return wireSize, err
}

func (h *sessionState) writeFrame(conn io.Writer, code uint64, data []byte) error {
	h.wbuf.reset()

	fsize := rlp.IntSize(code) + len(data)
	if fsize > maxUint24 {
		return errPlainMessageTooLarge
	}

	// Write and seal the header.
	header := h.wbuf.appendZero(frameHeaderSize)
	putUint24(uint32(fsize), header)
	nonce, err := h.enc.nextNonce()
	if err != nil {
		return err
	}
	h.enc.aead.Seal(header[:0], nonce, header[:frameHeaderSize-tagLen], nil)

	// Encode and seal the frame data. The buffer is grown by the size of the
	// authentication tag first, so that sealing happens in place.
	offset := len(h.wbuf.data)
	h.wbuf.data = rlp.AppendUint64(h.wbuf.data, code)
	h.wbuf.Write(data)
	h.wbuf.appendZero(tagLen)
	frame := h.wbuf.data[offset:]
	if nonce, err = h.enc.nextNonce(); err != nil {
		return err
	}
	h.enc.aead.Seal(frame[:0], nonce, frame[:fsize], nil)

	_, err = conn.Write(h.wbuf.data)
	return err
}

// Handshake performs the handshake. This must be called before any data is written
// or read from the connection. It returns the public key of the remote node.
func (c *Conn) Handshake(prv *nodekey.PrivateKey) (*nodekey.PublicKey, error) {
	var (
		sec Secrets
		err error
		h   handshakeState
	)
	if c.dialDest != nil {
		sec, err = h.runInitiator(c.conn, prv, *c.dialDest)
	} else {
		sec, err = h.runRecipient(c.conn, prv)
	}
	if err != nil {
		return nil, err
	}
	if err := c.InitWithSecrets(sec); err != nil {
		return nil, err
	}
	c.session.rbuf = h.rbuf
	c.session.wbuf = h.wbuf
	return sec.remote, err
}

// InitWithSecrets injects connection secrets as if a handshake had
// been performed. This cannot be called after the handshake.
func (c *Conn) InitWithSecrets(sec Secrets) error {
	if c.session != nil {
		panic("can't handshake twice")
	}
	enc, err := newFrameCipher(sec.EgressKey)
	if err != nil {
		return err
	}
	dec, err := newFrameCipher(sec.IngressKey)
	if err != nil {
		return err
	}
	c.session = &sessionState{enc: enc, dec: dec}
	return nil
}

// Close closes the underlying network connection.
func (c *Conn) Close() error {
	return c.conn.Close()
}

// Constants for the handshake and the framing.
const (
	// handshakeVersion is the version of the handshake described in the package
	// documentation. Version 4 was the secp256k1 handshake of Ethereum.
	handshakeVersion = 5

	nonceLen  = 32 // handshake nonce
	keyLen    = 32 // AES-256 key
	tagLen    = 16 // AES-GCM authentication tag
	nonceSize = 12 // AES-GCM nonce

	// frameHeaderSize is the size of a sealed frame header: the three-byte frame
	// size and its authentication tag.
	frameHeaderSize = 3 + tagLen

	// maxHandshakeMsgSize is the largest handshake message accepted. The largest
	// message of this version is the identity message, with up to 3280 bytes.
	maxHandshakeMsgSize = 4096
)

// Labels and signature domains of the handshake. Every hash and every key is derived
// under a label of its own, and the two sides sign under different domains, so that no
// value computed for one purpose can stand in for another.
const (
	labelHandshake = "QRL RLPx v5 handshake"
	labelRecipient = "QRL RLPx v5 recipient identity"
	labelInitiator = "QRL RLPx v5 initiator identity"
	labelSession   = "QRL RLPx v5 session"

	infoHandshakeKeys = "QRL RLPx v5 handshake keys"
	infoSessionKeys   = "QRL RLPx v5 session keys"

	sigDomainRecipient = "QRL RLPx v5 recipient"
	sigDomainInitiator = "QRL RLPx v5 initiator"
)

var (
	// errPlainMessageTooLarge is returned if a decompressed message length exceeds
	// the allowed 24 bits (i.e. length >= 16MB).
	errPlainMessageTooLarge = errors.New("message length >= 16MB")

	errBadHeader      = errors.New("bad frame header")
	errBadFrame       = errors.New("bad frame")
	errNonceExhausted = errors.New("frame counter exhausted")

	errMsgTooBig       = errors.New("handshake message too big")
	errVersion         = errors.New("unsupported handshake version")
	errBadIdentity     = errors.New("can't open identity message")
	errBadSignature    = errors.New("invalid handshake signature")
	errNoDecapsulation = errors.New("invalid ML-KEM ciphertext")

	// ErrUnexpectedIdentity is returned by Handshake when the remote side is not
	// the node that was dialed.
	ErrUnexpectedIdentity = errors.New("remote node has a different identity than the one dialed")
)

// Secrets represents the connection secrets which are negotiated during the handshake.
// EgressKey encrypts the frames that are sent, IngressKey the frames that are received.
// The two keys must differ.
type Secrets struct {
	EgressKey, IngressKey []byte
	remote                *nodekey.PublicKey
}

// handshakeState contains the state of the encryption handshake.
type handshakeState struct {
	rbuf readBuffer
	wbuf writeBuffer
}

// helloMsg is the first handshake message, sent by the initiator.
type helloMsg struct {
	Version uint
	Nonce   [nonceLen]byte
	KEMKey  []byte // ML-KEM-1024 encapsulation key made for this handshake

	// Ignore additional fields (forward-compatibility)
	Rest []rlp.RawValue `rlp:"tail"`
}

// ackMsg is the recipient's response to helloMsg.
type ackMsg struct {
	Version    uint
	Nonce      [nonceLen]byte
	Ciphertext []byte // ML-KEM-1024 ciphertext for the initiator's key

	// Ignore additional fields (forward-compatibility)
	Rest []rlp.RawValue `rlp:"tail"`
}

// identityMsg is the content of the two sealed identity messages.
type identityMsg struct {
	PublicKey []byte // Falcon-1024 public key of the sender
	Signature []byte // signature of the transcript hash

	// Ignore additional fields (forward-compatibility)
	Rest []rlp.RawValue `rlp:"tail"`
}

// runRecipient negotiates a session token on conn.
// it should be called on the listening side of the connection.
//
// prv is the local client's private key.
func (h *handshakeState) runRecipient(conn io.ReadWriter, prv *nodekey.PrivateKey) (s Secrets, err error) {
	// Read the hello message and answer its key agreement.
	hello := new(helloMsg)
	helloPacket, err := h.readMsg(hello, conn)
	if err != nil {
		return s, err
	}
	if hello.Version < handshakeVersion {
		return s, errVersion
	}
	kemKey, err := mlkem1024.NewEncapsulationKey(hello.KEMKey)
	if err != nil {
		return s, fmt.Errorf("invalid ML-KEM key in hello message: %v", err)
	}
	secret, ciphertext, err := kemKey.Encapsulate()
	if err != nil {
		return s, err
	}
	defer clear(secret)

	ack := &ackMsg{Version: handshakeVersion, Ciphertext: ciphertext}
	if _, err := rand.Read(ack.Nonce[:]); err != nil {
		return s, err
	}
	h.wbuf.reset()
	ackPacket, err := h.appendMsg(ack)
	if err != nil {
		return s, err
	}
	recipientKey, initiatorKey, err := handshakeKeys(secret, helloPacket, ackPacket)
	if err != nil {
		return s, err
	}

	// Prove the local identity. The ack and the identity message go out together.
	pubkey := prv.Public().Bytes()
	sig, err := prv.Sign(sigDomainRecipient, transcriptHash(labelRecipient, helloPacket, ackPacket, pubkey))
	if err != nil {
		return s, err
	}
	identityPacket, err := h.appendSealed(recipientKey, &identityMsg{PublicKey: pubkey, Signature: sig})
	if err != nil {
		return s, err
	}
	if _, err = conn.Write(h.wbuf.data); err != nil {
		return s, err
	}

	// Read and check the identity of the initiator.
	confirmPacket, remote, remoteSig, err := h.readSealed(initiatorKey, conn)
	if err != nil {
		return s, err
	}
	th := transcriptHash(labelInitiator, helloPacket, ackPacket, identityPacket, pubkey, remote.Bytes())
	if !remote.Verify(sigDomainInitiator, th, remoteSig) {
		return s, errBadSignature
	}

	recipientKey, initiatorKey, err = sessionKeys(secret, helloPacket, ackPacket, identityPacket, confirmPacket)
	if err != nil {
		return s, err
	}
	return Secrets{EgressKey: recipientKey, IngressKey: initiatorKey, remote: remote}, nil
}

// runInitiator negotiates a session token on conn.
// it should be called on the dialing side of the connection.
//
// prv is the local client's private key.
func (h *handshakeState) runInitiator(conn io.ReadWriter, prv *nodekey.PrivateKey, remoteID qnode.ID) (s Secrets, err error) {
	// Send the hello message with a key made for this handshake.
	kemKey, err := mlkem1024.GenerateKey()
	if err != nil {
		return s, err
	}
	defer kemKey.Zeroize()

	hello := &helloMsg{Version: handshakeVersion, KEMKey: kemKey.EncapsulationKey().Bytes()}
	if _, err := rand.Read(hello.Nonce[:]); err != nil {
		return s, err
	}
	h.wbuf.reset()
	helloPacket, err := h.appendMsg(hello)
	if err != nil {
		return s, err
	}
	if _, err = conn.Write(h.wbuf.data); err != nil {
		return s, err
	}

	// Read the ack and complete the key agreement.
	ack := new(ackMsg)
	ackPacket, err := h.readMsg(ack, conn)
	if err != nil {
		return s, err
	}
	if ack.Version < handshakeVersion {
		return s, errVersion
	}
	secret, err := kemKey.Decapsulate(ack.Ciphertext)
	if err != nil {
		return s, errNoDecapsulation
	}
	defer clear(secret)
	recipientKey, initiatorKey, err := handshakeKeys(secret, helloPacket, ackPacket)
	if err != nil {
		return s, err
	}

	// Read and check the identity of the recipient. It must be the node that was
	// dialed, and it must have signed this handshake. Only then is the local
	// identity sent.
	identityPacket, remote, remoteSig, err := h.readSealed(recipientKey, conn)
	if err != nil {
		return s, err
	}
	if qnode.PubkeyToID(remote) != remoteID {
		return s, ErrUnexpectedIdentity
	}
	th := transcriptHash(labelRecipient, helloPacket, ackPacket, remote.Bytes())
	if !remote.Verify(sigDomainRecipient, th, remoteSig) {
		return s, errBadSignature
	}

	pubkey := prv.Public().Bytes()
	th = transcriptHash(labelInitiator, helloPacket, ackPacket, identityPacket, remote.Bytes(), pubkey)
	sig, err := prv.Sign(sigDomainInitiator, th)
	if err != nil {
		return s, err
	}
	h.wbuf.reset()
	confirmPacket, err := h.appendSealed(initiatorKey, &identityMsg{PublicKey: pubkey, Signature: sig})
	if err != nil {
		return s, err
	}
	if _, err = conn.Write(h.wbuf.data); err != nil {
		return s, err
	}

	recipientKey, initiatorKey, err = sessionKeys(secret, helloPacket, ackPacket, identityPacket, confirmPacket)
	if err != nil {
		return s, err
	}
	return Secrets{EgressKey: initiatorKey, IngressKey: recipientKey, remote: remote}, nil
}

// handshakeKeys derives the keys that protect the two identity messages. The first
// key is the recipient's, the second the initiator's.
func handshakeKeys(secret []byte, helloPacket, ackPacket []byte) (recipient, initiator []byte, err error) {
	return deriveKeys(secret, transcriptHash(labelHandshake, helloPacket, ackPacket), infoHandshakeKeys)
}

// sessionKeys derives the keys that protect the frames. The first key encrypts what
// the recipient sends, the second what the initiator sends.
func sessionKeys(secret []byte, helloPacket, ackPacket, identityPacket, confirmPacket []byte) (recipient, initiator []byte, err error) {
	th := transcriptHash(labelSession, helloPacket, ackPacket, identityPacket, confirmPacket)
	return deriveKeys(secret, th, infoSessionKeys)
}

// deriveKeys derives two keys from the shared secret with HKDF-SHA-512.
func deriveKeys(secret, salt []byte, info string) (first, second []byte, err error) {
	kdf := hkdf.New(sha512.New, secret, salt, []byte(info))
	keys := make([]byte, 2*keyLen)
	if _, err := io.ReadFull(kdf, keys); err != nil {
		return nil, nil, err
	}
	return keys[:keyLen:keyLen], keys[keyLen:], nil
}

// transcriptHash hashes the given parts of the handshake under a label. The label and
// every part are written with their length in front, so that two different sequences
// of parts never give the same hash input.
func transcriptHash(label string, parts ...[]byte) []byte {
	h := sha512.New()
	var length [4]byte
	write := func(b []byte) {
		binary.BigEndian.PutUint32(length[:], uint32(len(b)))
		h.Write(length[:])
		h.Write(b)
	}
	write([]byte(label))
	for _, part := range parts {
		write(part)
	}
	return h.Sum(nil)
}

// readPacket reads one length-prefixed handshake packet. It returns a copy of the
// whole packet, which goes into the transcript, and the packet content.
func (h *handshakeState) readPacket(r io.Reader) (packet, content []byte, err error) {
	h.rbuf.reset()
	h.rbuf.grow(2048)

	// Read the size prefix.
	prefix, err := h.rbuf.read(r, 2)
	if err != nil {
		return nil, nil, err
	}
	size := binary.BigEndian.Uint16(prefix)
	if size > maxHandshakeMsgSize {
		return nil, nil, errMsgTooBig
	}
	// Read the handshake packet.
	if _, err := h.rbuf.read(r, int(size)); err != nil {
		return nil, nil, err
	}
	packet = append([]byte(nil), h.rbuf.data[:2+int(size)]...)
	return packet, packet[2:], nil
}

// readMsg reads a handshake message, decoding it into msg.
func (h *handshakeState) readMsg(msg any, r io.Reader) ([]byte, error) {
	packet, content, err := h.readPacket(r)
	if err != nil {
		return nil, err
	}
	return packet, rlp.DecodeBytes(content, msg)
}

// readSealed reads an identity message and opens it with the given key.
func (h *handshakeState) readSealed(key []byte, r io.Reader) (packet []byte, pubkey *nodekey.PublicKey, sig []byte, err error) {
	packet, content, err := h.readPacket(r)
	if err != nil {
		return nil, nil, nil, err
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, nil, nil, err
	}
	// The key is used for this one message, so the nonce is constant.
	plain, err := aead.Open(nil, make([]byte, nonceSize), content, nil)
	if err != nil {
		return nil, nil, nil, errBadIdentity
	}
	var msg identityMsg
	if err := rlp.DecodeBytes(plain, &msg); err != nil {
		return nil, nil, nil, err
	}
	pubkey, err = nodekey.ParsePublicKey(msg.PublicKey)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("invalid public key in identity message: %v", err)
	}
	return packet, pubkey, msg.Signature, nil
}

// appendMsg appends a handshake message to the write buffer and returns a copy of the
// packet.
func (h *handshakeState) appendMsg(msg any) ([]byte, error) {
	offset := len(h.wbuf.data)
	h.wbuf.appendZero(2)
	if err := rlp.Encode(&h.wbuf, msg); err != nil {
		return nil, err
	}
	return h.finishPacket(offset)
}

// appendSealed appends an identity message, sealed with the given key, to the write
// buffer and returns a copy of the packet.
func (h *handshakeState) appendSealed(key []byte, msg *identityMsg) ([]byte, error) {
	plain, err := rlp.EncodeToBytes(msg)
	if err != nil {
		return nil, err
	}
	aead, err := newAEAD(key)
	if err != nil {
		return nil, err
	}
	offset := len(h.wbuf.data)
	h.wbuf.appendZero(2)
	// The key is used for this one message, so the nonce is constant.
	h.wbuf.data = aead.Seal(h.wbuf.data, make([]byte, nonceSize), plain, nil)
	return h.finishPacket(offset)
}

// finishPacket fills in the size prefix of the packet that starts at offset.
func (h *handshakeState) finishPacket(offset int) ([]byte, error) {
	size := len(h.wbuf.data) - offset - 2
	if size > maxHandshakeMsgSize {
		return nil, errMsgTooBig
	}
	binary.BigEndian.PutUint16(h.wbuf.data[offset:], uint16(size))
	return append([]byte(nil), h.wbuf.data[offset:]...), nil
}
