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
	"crypto/aes"
	"crypto/cipher"
	crand "crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/theQRL/go-qrl/common/mclock"
	zcipher "github.com/theQRL/go-qrl/crypto/cipher"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
	"github.com/theQRL/go-qrl/rlp"
)

// TODO concurrent WHOAREYOU tie-breaker
// TODO rehandshake after X packets

// Header represents a packet header.
type Header struct {
	IV [sizeofMaskingIV]byte
	StaticHeader
	AuthData []byte

	src qnode.ID // used by decoder
}

// StaticHeader contains the static fields of a packet header.
type StaticHeader struct {
	ProtocolID [6]byte
	Version    uint16
	Flag       byte
	Nonce      Nonce
	AuthSize   uint16
}

// Authdata layouts.
type (
	whoareyouAuthData struct {
		IDNonce   [sizeofIDNonce]byte // ID proof data
		RecordSeq uint64              // highest known QNR sequence of requester
	}

	handshakeAuthData struct {
		h struct {
			SrcID          qnode.ID
			SigSize        uint16 // size of the ID signature
			CiphertextSize uint16 // size of the key agreement ciphertext
		}
		// Trailing variable-size data.
		signature, ciphertext, record []byte
	}

	messageAuthData struct {
		SrcID qnode.ID
	}

	fragmentAuthData struct {
		SrcID qnode.ID
		ID    FragmentID
		Index uint8
		Count uint8
	}

	recordRequestAuthData struct {
		SrcID   qnode.ID
		IDNonce [sizeofIDNonce]byte
	}
)

// FragmentID identifies the packet a fragment belongs to. Fragments are only used for
// packets of a handshake, and their ID is taken from the WHOAREYOU challenge of that
// handshake, see Whoareyou.FragmentID. A node thus only has to collect fragments which
// carry the ID of a challenge it has sent or received, and somebody who has not seen the
// challenge can't make it collect any.
type FragmentID [8]byte

// FragmentID returns the ID of the fragments of packets which belong to the handshake
// started by this challenge.
func (w *Whoareyou) FragmentID() FragmentID {
	return FragmentID(w.IDNonce[:len(FragmentID{})])
}

// Packet header flag values.
const (
	flagMessage = iota
	flagWhoareyou
	flagHandshake
	flagFragment
	flagRecordRequest
	flagRecord
)

// Protocol constants.
const (
	version          = 1
	minVersion       = 1
	sizeofMaskingIV  = 16
	sizeofMaskingKey = 32 // AES-256
	sizeofIDNonce    = 32

	// The smallest packet is WHOAREYOU with 79 bytes.
	// Should reject packets smaller than minPacketSize.
	minPacketSize = 79

	// maxPacketSize is the size limit of a datagram. Packets which are larger are
	// sent as fragments.
	maxPacketSize = 1280

	// MaxFragments is the largest number of fragments a packet can be split into.
	// The largest packet is a handshake which includes the node record: a record of
	// the maximum size, signature and ciphertext take up to 8.3 kB, and the message
	// which the handshake carries up to 1.2 kB.
	MaxFragments = 9

	minMessageSize      = 80 // this refers to data after static headers
	randomPacketMsgSize = 20
)

// DefaultProtocolID is the protocol ID of the QRL discovery protocol. The protocol is
// derived from Discovery v5, and is not compatible with it.
var DefaultProtocolID = [6]byte{'p', 'q', 'd', 'i', 's', 'c'}

// Errors.
var (
	errTooShort            = errors.New("packet too short")
	errInvalidHeader       = errors.New("invalid packet header")
	errInvalidFlag         = errors.New("invalid flag value in header")
	errMinVersion          = errors.New("version of packet header below minimum")
	errMsgTooShort         = errors.New("message/handshake packet below minimum size")
	errAuthSize            = errors.New("declared auth size is beyond packet length")
	errUnexpectedHandshake = errors.New("unexpected auth response, not in handshake")
	errInvalidCiphertext   = errors.New("invalid key agreement ciphertext")
	errInvalidFragment     = errors.New("invalid fragment")
	errTooLarge            = errors.New("packet too large")
	errUnexpectedRecordReq = errors.New("unexpected record request, not in handshake")
	errRecordReqTwice      = errors.New("second record request in handshake")
	errNoRecord            = errors.New("expected QNR in handshake but none sent")
	errInvalidNonceSig     = errors.New("invalid ID nonce signature")
	errMessageTooShort     = errors.New("message contains no data")
	errMessageDecrypt      = errors.New("cannot decrypt message")
)

// Public errors.
var (
	// ErrInvalidReqID represents error when the ID is invalid.
	ErrInvalidReqID = errors.New("request ID larger than 8 bytes")
)

// IsInvalidHeader reports whether 'err' is related to an invalid packet header. When it
// returns false, it is pretty certain that the packet causing the error does not belong
// to discv5.
func IsInvalidHeader(err error) bool {
	return err == errTooShort || err == errInvalidHeader || err == errMsgTooShort
}

// Packet sizes.
var (
	sizeofStaticHeader      = binary.Size(StaticHeader{})
	sizeofWhoareyouAuthData = binary.Size(whoareyouAuthData{})
	sizeofHandshakeAuthData = binary.Size(handshakeAuthData{}.h)
	sizeofMessageAuthData   = binary.Size(messageAuthData{})
	sizeofFragmentAuthData  = binary.Size(fragmentAuthData{})
	sizeofRecordReqAuthData = binary.Size(recordRequestAuthData{})
	sizeofStaticPacketData  = sizeofMaskingIV + sizeofStaticHeader

	// maxFragmentData is the number of bytes of a packet that one fragment carries.
	maxFragmentData = maxPacketSize - sizeofStaticPacketData - sizeofFragmentAuthData
)

// Codec encodes and decodes Discovery v5 packets.
// This type is not safe for concurrent use.
type Codec struct {
	localnode  *qnode.LocalNode
	privkey    *nodekey.PrivateKey
	sc         *SessionCache
	protocolID [6]byte

	// encoder buffers
	buf      bytes.Buffer // whole packet
	headbuf  bytes.Buffer // packet header
	msgbuf   bytes.Buffer // message RLP plaintext
	msgctbuf []byte       // message data ciphertext

	// decoder buffer
	decbuf []byte
	reader bytes.Reader
}

// NewCodec creates a wire codec.
func NewCodec(ln *qnode.LocalNode, key *nodekey.PrivateKey, clock mclock.Clock, protocolID *[6]byte) *Codec {
	c := &Codec{
		localnode:  ln,
		privkey:    key,
		sc:         NewSessionCache(1024, clock),
		protocolID: DefaultProtocolID,
		decbuf:     make([]byte, maxPacketSize),
	}
	if protocolID != nil {
		c.protocolID = *protocolID
	}
	return c
}

// Encode encodes a packet to a node. 'id' and 'addr' specify the destination node. The
// 'challenge' parameter should be the most recently received WHOAREYOU packet from that
// node.
//
// The encoded packet can be larger than a datagram. EncodeFragments splits such a packet.
func (c *Codec) Encode(id qnode.ID, addr string, packet Packet, challenge *Whoareyou) ([]byte, Nonce, error) {
	// Create the packet header.
	var (
		head    Header
		session *session
		msgData []byte
		err     error
	)
	switch {
	case packet.Kind() == WhoareyouPacket:
		w := packet.(*Whoareyou)
		if len(w.ChallengeData) > 0 {
			// This WHOAREYOU packet was encoded before, so it's a resend.
			// The unmasked packet content is stored in w.ChallengeData.
			// Just apply the masking again to finish encoding.
			c.buf.Reset()
			c.buf.Write(w.ChallengeData)
			copy(head.IV[:], w.ChallengeData)
			enc := applyMasking(id, head.IV, c.buf.Bytes())
			return enc, w.Nonce, nil
		}
		head, err = c.encodeWhoareyou(id, packet.(*Whoareyou))
	case packet.Kind() == RecordPacket:
		// The record is sent as it is. It is public and carries its own signature.
		head, err = c.encodeRecord(id, packet.(*Record))
		msgData = []byte{}
	case packet.Kind() == RecordRequestPacket && challenge != nil:
		head, err = c.encodeRecordRequest(id, challenge)
		msgData = []byte{}
	case packet.Kind() == RecordRequestPacket:
		// The record can only be requested with a challenge of the remote node.
		// Send random data, which makes the node send one. This is also done when
		// there is a session, and the session stays in use.
		head, msgData, err = c.encodeRandom(id)
	case challenge != nil:
		// We have an unanswered challenge, send handshake.
		head, session, err = c.encodeHandshakeHeader(id, addr, challenge)
	default:
		session = c.sc.session(id, addr)
		if session != nil {
			// There is a session, use it.
			head, err = c.encodeMessageHeader(id, session)
		} else {
			// No keys, send random data to kick off the handshake.
			head, msgData, err = c.encodeRandom(id)
		}
	}
	if err != nil {
		return nil, Nonce{}, err
	}

	// Generate masking IV.
	if err := c.sc.maskingIVGen(head.IV[:]); err != nil {
		return nil, Nonce{}, fmt.Errorf("can't generate masking IV: %v", err)
	}

	// Encode header data.
	c.writeHeaders(&head)

	// Store sent WHOAREYOU challenges.
	if challenge, ok := packet.(*Whoareyou); ok {
		challenge.ChallengeData = slices.Clone(c.buf.Bytes())
		enc, err := c.EncodeRaw(id, head, msgData)
		if err != nil {
			return nil, Nonce{}, err
		}
		c.sc.storeSentHandshake(id, addr, challenge)
		return enc, head.Nonce, err
	}

	if msgData == nil {
		headerData := c.buf.Bytes()
		msgData, err = c.encryptMessage(session, packet, &head, headerData)
		if err != nil {
			return nil, Nonce{}, err
		}
	}
	enc, err := c.EncodeRaw(id, head, msgData)
	return enc, head.Nonce, err
}

// EncodeRaw encodes a packet with the given header.
func (c *Codec) EncodeRaw(id qnode.ID, head Header, msgdata []byte) ([]byte, error) {
	// header
	c.writeHeaders(&head)
	applyMasking(id, head.IV, c.buf.Bytes())
	// message data
	c.buf.Write(msgdata)
	return c.buf.Bytes(), nil
}

// CurrentChallenge returns the latest challenge sent to the given node.
// This will return non-nil while a handshake is in progress.
func (c *Codec) CurrentChallenge(id qnode.ID, addr string) *Whoareyou {
	return c.sc.getHandshake(id, addr)
}

// EncodeFragments splits an encoded packet which exceeds the size of a datagram into
// fragment packets. 'id' is the destination node, 'fid' is the fragment ID of the
// handshake the packet belongs to.
func (c *Codec) EncodeFragments(id qnode.ID, fid FragmentID, packet []byte) ([][]byte, error) {
	count := (len(packet) + maxFragmentData - 1) / maxFragmentData
	if count > MaxFragments {
		return nil, errTooLarge
	}
	if count < 2 {
		return nil, errors.New("packet fits a datagram, not fragmenting")
	}
	fragments := make([][]byte, count)
	for i := range fragments {
		head := Header{
			StaticHeader: StaticHeader{
				ProtocolID: c.protocolID,
				Version:    version,
				Flag:       flagFragment,
				AuthSize:   uint16(sizeofFragmentAuthData),
			},
		}
		if err := c.sc.maskingIVGen(head.IV[:]); err != nil {
			return nil, fmt.Errorf("can't generate masking IV: %v", err)
		}
		auth := fragmentAuthData{SrcID: c.localnode.ID(), ID: fid, Index: uint8(i), Count: uint8(count)}

		var buf bytes.Buffer
		buf.Grow(maxPacketSize)
		buf.Write(head.IV[:])
		binary.Write(&buf, binary.BigEndian, &head.StaticHeader)
		binary.Write(&buf, binary.BigEndian, &auth)
		applyMasking(id, head.IV, buf.Bytes())
		buf.Write(packet[i*maxFragmentData : min(len(packet), (i+1)*maxFragmentData)])
		fragments[i] = buf.Bytes()
	}
	return fragments, nil
}

func (c *Codec) writeHeaders(head *Header) {
	c.buf.Reset()
	c.buf.Write(head.IV[:])
	binary.Write(&c.buf, binary.BigEndian, &head.StaticHeader)
	c.buf.Write(head.AuthData)
}

// makeHeader creates a packet header.
func (c *Codec) makeHeader(toID qnode.ID, flag byte, authsizeExtra int) Header {
	var authsize int
	switch flag {
	case flagMessage:
		authsize = sizeofMessageAuthData
	case flagWhoareyou:
		authsize = sizeofWhoareyouAuthData
	case flagHandshake:
		authsize = sizeofHandshakeAuthData
	case flagRecordRequest:
		authsize = sizeofRecordReqAuthData
	case flagRecord:
		authsize = 0
	default:
		panic(fmt.Errorf("BUG: invalid packet header flag %x", flag))
	}
	authsize += authsizeExtra
	if authsize > int(^uint16(0)) {
		panic(fmt.Errorf("BUG: auth size %d overflows uint16", authsize))
	}
	return Header{
		StaticHeader: StaticHeader{
			ProtocolID: c.protocolID,
			Version:    version,
			Flag:       flag,
			AuthSize:   uint16(authsize),
		},
	}
}

// encodeRandom encodes a packet with random content.
func (c *Codec) encodeRandom(toID qnode.ID) (Header, []byte, error) {
	head := c.makeHeader(toID, flagMessage, 0)

	// Encode auth data.
	auth := messageAuthData{SrcID: c.localnode.ID()}
	if _, err := crand.Read(head.Nonce[:]); err != nil {
		return head, nil, fmt.Errorf("can't get random data: %v", err)
	}
	c.headbuf.Reset()
	binary.Write(&c.headbuf, binary.BigEndian, auth)
	head.AuthData = c.headbuf.Bytes()

	// Fill message ciphertext buffer with random bytes.
	c.msgctbuf = append(c.msgctbuf[:0], make([]byte, randomPacketMsgSize)...)
	crand.Read(c.msgctbuf)
	return head, c.msgctbuf, nil
}

// encodeWhoareyou encodes a WHOAREYOU packet.
func (c *Codec) encodeWhoareyou(toID qnode.ID, packet *Whoareyou) (Header, error) {
	// Sanity check node field to catch misbehaving callers.
	if packet.RecordSeq > 0 && packet.Node == nil {
		panic("BUG: missing node in whoareyou with non-zero seq")
	}

	// Create header.
	head := c.makeHeader(toID, flagWhoareyou, 0)
	head.Nonce = packet.Nonce

	// Encode auth data.
	auth := &whoareyouAuthData{
		IDNonce:   packet.IDNonce,
		RecordSeq: packet.RecordSeq,
	}
	c.headbuf.Reset()
	binary.Write(&c.headbuf, binary.BigEndian, auth)
	head.AuthData = c.headbuf.Bytes()
	return head, nil
}

// encodeRecordRequest encodes a record request, which answers the given challenge.
// The nonce of the request is new. The record packet which answers it repeats the nonce.
func (c *Codec) encodeRecordRequest(toID qnode.ID, challenge *Whoareyou) (Header, error) {
	head := c.makeHeader(toID, flagRecordRequest, 0)
	nonce, err := c.sc.nonceGen(0)
	if err != nil {
		return head, fmt.Errorf("can't generate nonce: %v", err)
	}
	head.Nonce = nonce
	auth := &recordRequestAuthData{SrcID: c.localnode.ID(), IDNonce: challenge.IDNonce}
	c.headbuf.Reset()
	binary.Write(&c.headbuf, binary.BigEndian, auth)
	head.AuthData = c.headbuf.Bytes()
	return head, nil
}

// encodeRecord encodes a packet which contains the local node record. The packet
// carries the nonce of the record request it answers.
func (c *Codec) encodeRecord(toID qnode.ID, packet *Record) (Header, error) {
	record, err := rlp.EncodeToBytes(c.localnode.Node().Record())
	if err != nil {
		return Header{}, err
	}
	head := c.makeHeader(toID, flagRecord, len(record))
	head.Nonce = packet.Nonce
	head.AuthData = record
	return head, nil
}

// encodeHandshakeHeader encodes the handshake message packet header.
func (c *Codec) encodeHandshakeHeader(toID qnode.ID, addr string, challenge *Whoareyou) (Header, *session, error) {
	// Ensure calling code sets challenge.node.
	if challenge.Node == nil {
		panic("BUG: missing challenge.Node in encode")
	}

	// Generate new secrets.
	auth, session, err := c.makeHandshakeAuth(toID, addr, challenge)
	if err != nil {
		return Header{}, nil, err
	}

	// Generate nonce for message.
	nonce, err := c.sc.nextNonce(session)
	if err != nil {
		return Header{}, nil, fmt.Errorf("can't generate nonce: %v", err)
	}

	// TODO: this should happen when the first authenticated message is received
	c.sc.storeNewSession(toID, addr, session)

	// Encode the auth header.
	var (
		authsizeExtra = len(auth.ciphertext) + len(auth.signature) + len(auth.record)
		head          = c.makeHeader(toID, flagHandshake, authsizeExtra)
	)
	c.headbuf.Reset()
	binary.Write(&c.headbuf, binary.BigEndian, &auth.h)
	c.headbuf.Write(auth.signature)
	c.headbuf.Write(auth.ciphertext)
	c.headbuf.Write(auth.record)
	head.AuthData = c.headbuf.Bytes()
	head.Nonce = nonce
	return head, session, err
}

// makeHandshakeAuth creates the auth header on a request packet following WHOAREYOU.
func (c *Codec) makeHandshakeAuth(toID qnode.ID, addr string, challenge *Whoareyou) (*handshakeAuthData, *session, error) {
	auth := new(handshakeAuthData)
	auth.h.SrcID = c.localnode.ID()

	// Agree on a secret with the recipient, using the key in its node record. This
	// needs to be first because the ciphertext is part of the ID nonce signature.
	if challenge.Node.ID() != toID {
		return nil, nil, errors.New("challenge.Node is not the recipient")
	}
	secret, ciphertext, err := encapsulate(challenge.Node)
	if err != nil {
		return nil, nil, err
	}
	defer clear(secret)
	auth.ciphertext = ciphertext
	auth.h.CiphertextSize = uint16(len(auth.ciphertext))

	// Add ID nonce signature to response.
	cdata := challenge.ChallengeData
	idsig, err := makeIDSignature(c.privkey, cdata, ciphertext, toID)
	if err != nil {
		return nil, nil, fmt.Errorf("can't sign: %v", err)
	}
	auth.signature = idsig
	auth.h.SigSize = uint16(len(auth.signature))

	// Add our record to response if it's newer than what remote side has.
	ln := c.localnode.Node()
	if challenge.RecordSeq < ln.Seq() {
		auth.record, _ = rlp.EncodeToBytes(ln.Record())
	}

	// Create session keys.
	sec := deriveKeys(secret, c.localnode.ID(), toID, cdata, ciphertext)
	if sec == nil {
		return nil, nil, errors.New("key derivation failed")
	}
	return auth, sec, err
}

// encodeMessageHeader encodes an encrypted message packet.
func (c *Codec) encodeMessageHeader(toID qnode.ID, s *session) (Header, error) {
	head := c.makeHeader(toID, flagMessage, 0)

	// Create the header.
	nonce, err := c.sc.nextNonce(s)
	if err != nil {
		return Header{}, fmt.Errorf("can't generate nonce: %v", err)
	}
	auth := messageAuthData{SrcID: c.localnode.ID()}
	c.buf.Reset()
	binary.Write(&c.buf, binary.BigEndian, &auth)
	head.AuthData = slices.Clone(c.buf.Bytes())
	head.Nonce = nonce
	return head, err
}

func (c *Codec) encryptMessage(s *session, p Packet, head *Header, headerData []byte) ([]byte, error) {
	// Encode message plaintext.
	c.msgbuf.Reset()
	c.msgbuf.WriteByte(p.Kind())
	if err := rlp.Encode(&c.msgbuf, p); err != nil {
		return nil, err
	}
	messagePT := c.msgbuf.Bytes()

	// Encrypt into message ciphertext buffer.
	messageCT, err := zcipher.EncryptGCM(c.msgctbuf[:0], s.writeKey, head.Nonce[:], messagePT, headerData)
	if err == nil {
		c.msgctbuf = messageCT
	}
	return messageCT, err
}

// Decode decodes a discovery packet.
func (c *Codec) Decode(inputData []byte, addr string) (src qnode.ID, n *qnode.Node, p Packet, err error) {
	if len(inputData) < minPacketSize {
		return qnode.ID{}, nil, nil, errTooShort
	}
	if len(inputData) > MaxFragments*maxFragmentData {
		return qnode.ID{}, nil, nil, errTooLarge
	}
	// Copy the packet to a tmp buffer to avoid modifying it.
	c.decbuf = append(c.decbuf[:0], inputData...)
	input := c.decbuf
	// Unmask the static header.
	var head Header
	copy(head.IV[:], input[:sizeofMaskingIV])
	mask := createMask(c.localnode.ID(), head.IV)
	staticHeader := input[sizeofMaskingIV:sizeofStaticPacketData]
	mask.XORKeyStream(staticHeader, staticHeader)

	// Decode and verify the static header.
	c.reader.Reset(staticHeader)
	binary.Read(&c.reader, binary.BigEndian, &head.StaticHeader)
	remainingInput := len(input) - sizeofStaticPacketData
	if err := head.checkValid(remainingInput, c.protocolID); err != nil {
		return qnode.ID{}, nil, nil, err
	}

	// Unmask auth data.
	authDataEnd := sizeofStaticPacketData + int(head.AuthSize)
	authData := input[sizeofStaticPacketData:authDataEnd]
	mask.XORKeyStream(authData, authData)
	head.AuthData = authData

	// Delete timed-out handshakes. This must happen before decoding to avoid
	// processing the same handshake twice.
	c.sc.handshakeGC()

	// Decode auth part and message.
	headerData := input[:authDataEnd]
	msgData := input[authDataEnd:]
	switch head.Flag {
	case flagWhoareyou:
		p, err = c.decodeWhoareyou(&head, headerData)
	case flagHandshake:
		n, p, err = c.decodeHandshakeMessage(addr, &head, headerData, msgData)
	case flagMessage:
		p, err = c.decodeMessage(addr, &head, headerData, msgData)
	case flagFragment:
		p, err = c.decodeFragment(&head, msgData)
	case flagRecordRequest:
		p, err = c.decodeRecordRequest(addr, &head)
	case flagRecord:
		p, err = c.decodeRecord(&head)
	default:
		err = errInvalidFlag
	}
	return head.src, n, p, err
}

// decodeWhoareyou reads packet data after the header as a WHOAREYOU packet.
func (c *Codec) decodeWhoareyou(head *Header, headerData []byte) (Packet, error) {
	if len(head.AuthData) != sizeofWhoareyouAuthData {
		return nil, fmt.Errorf("invalid auth size %d for WHOAREYOU", len(head.AuthData))
	}
	var auth whoareyouAuthData
	c.reader.Reset(head.AuthData)
	binary.Read(&c.reader, binary.BigEndian, &auth)
	p := &Whoareyou{
		Nonce:         head.Nonce,
		IDNonce:       auth.IDNonce,
		RecordSeq:     auth.RecordSeq,
		ChallengeData: make([]byte, len(headerData)),
	}
	copy(p.ChallengeData, headerData)
	return p, nil
}

// decodeFragment reads a fragment packet.
func (c *Codec) decodeFragment(head *Header, msgData []byte) (Packet, error) {
	if len(head.AuthData) != sizeofFragmentAuthData {
		return nil, fmt.Errorf("invalid auth size %d for fragment", len(head.AuthData))
	}
	var auth fragmentAuthData
	c.reader.Reset(head.AuthData)
	binary.Read(&c.reader, binary.BigEndian, &auth)
	head.src = auth.SrcID

	if auth.Count < 2 || auth.Count > MaxFragments || auth.Index >= auth.Count {
		return nil, errInvalidFragment
	}
	// All fragments but the last one are filled up, which leaves a single way of
	// putting the packet together.
	last := auth.Index == auth.Count-1
	if len(msgData) == 0 || len(msgData) > maxFragmentData || (!last && len(msgData) != maxFragmentData) {
		return nil, errInvalidFragment
	}
	return &Fragment{ID: auth.ID, Index: auth.Index, Count: auth.Count, Data: slices.Clone(msgData)}, nil
}

// decodeRecordRequest reads a record request. The request is only valid as the answer
// to a challenge that was sent to the node, and only once for each challenge.
func (c *Codec) decodeRecordRequest(fromAddr string, head *Header) (Packet, error) {
	if len(head.AuthData) != sizeofRecordReqAuthData {
		return nil, fmt.Errorf("invalid auth size %d for record request", len(head.AuthData))
	}
	var auth recordRequestAuthData
	c.reader.Reset(head.AuthData)
	binary.Read(&c.reader, binary.BigEndian, &auth)
	head.src = auth.SrcID

	challenge := c.sc.getHandshake(auth.SrcID, fromAddr)
	if challenge == nil || subtle.ConstantTimeCompare(challenge.IDNonce[:], auth.IDNonce[:]) != 1 {
		return nil, errUnexpectedRecordReq
	}
	if challenge.recordSent {
		return nil, errRecordReqTwice
	}
	challenge.recordSent = true
	// The remote node has shown that it receives packets at its address, and it
	// needs another round trip before it can answer the challenge. Start the
	// handshake timeout again.
	challenge.sent = c.sc.clock.Now()
	return &RecordRequest{Nonce: head.Nonce, IDNonce: auth.IDNonce}, nil
}

// decodeRecord reads a record packet. The record is not verified here.
func (c *Codec) decodeRecord(head *Header) (Packet, error) {
	var record qnr.Record
	if err := rlp.DecodeBytes(head.AuthData, &record); err != nil {
		return nil, fmt.Errorf("invalid record packet: %v", err)
	}
	return &Record{Nonce: head.Nonce, Record: &record}, nil
}

func (c *Codec) decodeHandshakeMessage(fromAddr string, head *Header, headerData, msgData []byte) (n *qnode.Node, p Packet, err error) {
	node, auth, session, err := c.decodeHandshake(fromAddr, head)
	if err != nil {
		c.sc.deleteHandshake(auth.h.SrcID, fromAddr)
		return nil, nil, err
	}

	// Decrypt the message using the new session keys.
	msg, err := c.decryptMessage(msgData, head.Nonce[:], headerData, session.readKey)
	if err != nil {
		c.sc.deleteHandshake(auth.h.SrcID, fromAddr)
		return node, msg, err
	}

	// Handshake OK, drop the challenge and store the new session keys.
	c.sc.storeNewSession(auth.h.SrcID, fromAddr, session)
	c.sc.deleteHandshake(auth.h.SrcID, fromAddr)
	return node, msg, nil
}

func (c *Codec) decodeHandshake(fromAddr string, head *Header) (n *qnode.Node, auth handshakeAuthData, s *session, err error) {
	if auth, err = c.decodeHandshakeAuthData(head); err != nil {
		return nil, auth, nil, err
	}

	// Verify against our last WHOAREYOU.
	challenge := c.sc.getHandshake(auth.h.SrcID, fromAddr)
	if challenge == nil {
		return nil, auth, nil, errUnexpectedHandshake
	}
	// Get node record.
	n, err = c.decodeHandshakeRecord(challenge.Node, auth.h.SrcID, auth.record)
	if err != nil {
		return nil, auth, nil, err
	}
	// Verify ID nonce signature.
	sig := auth.signature
	cdata := challenge.ChallengeData
	err = verifyIDSignature(sig, n, cdata, auth.ciphertext, c.localnode.ID())
	if err != nil {
		return nil, auth, nil, err
	}
	// Recover the shared secret.
	secret, err := c.privkey.KEM().Decapsulate(auth.ciphertext)
	if err != nil {
		return nil, auth, nil, errInvalidCiphertext
	}
	defer clear(secret)
	// Derive session keys.
	session := deriveKeys(secret, auth.h.SrcID, c.localnode.ID(), cdata, auth.ciphertext)
	if session == nil {
		return nil, auth, nil, errors.New("key derivation failed")
	}
	session = session.keysFlipped()
	return n, auth, session, nil
}

// decodeHandshakeAuthData reads the authdata section of a handshake packet.
func (c *Codec) decodeHandshakeAuthData(head *Header) (auth handshakeAuthData, err error) {
	// Decode fixed size part.
	if len(head.AuthData) < sizeofHandshakeAuthData {
		return auth, fmt.Errorf("header authsize %d too low for handshake", head.AuthSize)
	}
	c.reader.Reset(head.AuthData)
	binary.Read(&c.reader, binary.BigEndian, &auth.h)
	head.src = auth.h.SrcID

	// Decode variable-size part.
	var (
		vardata      = head.AuthData[sizeofHandshakeAuthData:]
		sigAndCTSize = int(auth.h.SigSize) + int(auth.h.CiphertextSize)
		ctOffset     = int(auth.h.SigSize)
		recOffset    = ctOffset + int(auth.h.CiphertextSize)
	)
	if len(vardata) < sigAndCTSize {
		return auth, errTooShort
	}
	auth.signature = vardata[:ctOffset]
	auth.ciphertext = vardata[ctOffset:recOffset]
	auth.record = vardata[recOffset:]
	return auth, nil
}

// decodeHandshakeRecord verifies the node record contained in a handshake packet. The
// remote node should include the record if we don't have one or if ours is older than the
// latest sequence number.
func (c *Codec) decodeHandshakeRecord(local *qnode.Node, wantID qnode.ID, remote []byte) (*qnode.Node, error) {
	node := local
	if len(remote) > 0 {
		var record qnr.Record
		if err := rlp.DecodeBytes(remote, &record); err != nil {
			return nil, err
		}
		if local == nil || local.Seq() < record.Seq() {
			n, err := qnode.New(qnode.ValidSchemes, &record)
			if err != nil {
				return nil, fmt.Errorf("invalid node record: %v", err)
			}
			if n.ID() != wantID {
				return nil, fmt.Errorf("record in handshake has wrong ID: %v", n.ID())
			}
			node = n
		}
	}
	if node == nil || !node.HasRecord() {
		return nil, errNoRecord
	}
	return node, nil
}

// decodeMessage reads packet data following the header as an ordinary message packet.
func (c *Codec) decodeMessage(fromAddr string, head *Header, headerData, msgData []byte) (Packet, error) {
	if len(head.AuthData) != sizeofMessageAuthData {
		return nil, fmt.Errorf("invalid auth size %d for message packet", len(head.AuthData))
	}
	var auth messageAuthData
	c.reader.Reset(head.AuthData)
	binary.Read(&c.reader, binary.BigEndian, &auth)
	head.src = auth.SrcID

	// Try decrypting the message.
	key := c.sc.readKey(auth.SrcID, fromAddr)
	msg, err := c.decryptMessage(msgData, head.Nonce[:], headerData, key)
	if errors.Is(err, errMessageDecrypt) {
		// The node encrypts for the session which the current one replaced if both
		// nodes started a handshake at the same time.
		if key := c.sc.prevReadKey(auth.SrcID, fromAddr); key != nil {
			msg, err = c.decryptMessage(msgData, head.Nonce[:], headerData, key)
		}
	}
	if errors.Is(err, errMessageDecrypt) {
		// It didn't work. Start the handshake since this is an ordinary message packet.
		return &Unknown{Nonce: head.Nonce}, nil
	}
	return msg, err
}

func (c *Codec) decryptMessage(input, nonce, headerData, readKey []byte) (Packet, error) {
	msgdata, err := zcipher.DecryptGCM(readKey, nonce, input, headerData)
	if err != nil {
		return nil, errMessageDecrypt
	}
	if len(msgdata) == 0 {
		return nil, errMessageTooShort
	}
	return DecodeMessage(msgdata[0], msgdata[1:])
}

// checkValid performs some basic validity checks on the header.
// The packetLen here is the length remaining after the static header.
func (h *StaticHeader) checkValid(packetLen int, protocolID [6]byte) error {
	if h.ProtocolID != protocolID {
		return errInvalidHeader
	}
	if h.Version < minVersion {
		return errMinVersion
	}
	switch h.Flag {
	case flagWhoareyou, flagRecord:
		// These have no message data and their size is checked when decoding.
	case flagFragment:
		// The last fragment of a packet can be as short as a single byte.
		if packetLen <= sizeofFragmentAuthData {
			return errMsgTooShort
		}
	default:
		if packetLen < minMessageSize {
			return errMsgTooShort
		}
	}
	if int(h.AuthSize) > packetLen {
		return errAuthSize
	}
	return nil
}

// mask returns a cipher for 'masking' / 'unmasking' packet headers. This is AES-256 in
// counter mode, keyed with the first 32 bytes of the ID of the destination node.
func createMask(destID qnode.ID, iv [16]byte) cipher.Stream {
	block, err := aes.NewCipher(destID[:sizeofMaskingKey])
	if err != nil {
		panic("can't create cipher")
	}
	return cipher.NewCTR(block, iv[:])
}

func applyMasking(destID qnode.ID, iv [16]byte, packet []byte) []byte {
	masked := packet[sizeofMaskingIV:]
	mask := createMask(destID, iv)
	mask.XORKeyStream(masked[:], masked[:])
	return packet
}
