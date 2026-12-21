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
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/davecgh/go-spew/spew"
	"github.com/theQRL/go-qrl/common/hexutil"
	"github.com/theQRL/go-qrl/common/mclock"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
	"github.com/theQRL/go-qrl/rlp"
)

// To regenerate the test vectors, run
//
//	go test -run TestTestVectors -write-test-vectors
//
// The signature and the key agreement of a handshake use random numbers, so every run
// writes other handshake packets. The test checks that the stored packets decode.
var writeTestVectorsFlag = flag.Bool("write-test-vectors", false, "Overwrite discovery test vectors in testdata/")

var (
	testKeyA, _ = nodekey.HexToKey("eef77acb6c6a6eebc5b363a475ac583ec7eccdb42b6481424c60f59aa326547feef77acb6c6a6eebc5b363a475ac583e")
	testKeyB, _ = nodekey.HexToKey("66fb62bfbd66b9177a138c1e5cddbe4f7c30c343e94e68df8769459cb1cde62866fb62bfbd66b9177a138c1e5cddbe4f")
	testIDnonce = [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24, 25, 26, 27, 28, 29, 30, 31, 32}

	testSessionA = &session{
		readKey:  []byte("BBBBBBBBBBBBBBBBBBBBBBBBBBBBBBBB"),
		writeKey: []byte("AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"),
	}
)

// This test checks that the minPacketSize and randomPacketMsgSize constants are well-defined.
func TestMinSizes(t *testing.T) {
	var (
		gcmTagSize = 16
		emptyMsg   = sizeofMessageAuthData + gcmTagSize
	)
	t.Log("static header size", sizeofStaticPacketData)
	t.Log("whoareyou size", sizeofStaticPacketData+sizeofWhoareyouAuthData)
	t.Log("empty msg size", sizeofStaticPacketData+emptyMsg)
	t.Log("record request size", sizeofStaticPacketData+sizeofRecordReqAuthData)
	t.Log("fragment data size", maxFragmentData)
	if want := emptyMsg; minMessageSize != want {
		t.Fatalf("wrong minMessageSize %d, want %d", minMessageSize, want)
	}
	if sizeofMessageAuthData+randomPacketMsgSize < minMessageSize {
		t.Fatalf("randomPacketMsgSize %d too small", randomPacketMsgSize)
	}
	// WHOAREYOU is the smallest packet.
	if want := sizeofStaticPacketData + sizeofWhoareyouAuthData; minPacketSize != want {
		t.Fatalf("wrong minPacketSize %d, want %d", minPacketSize, want)
	}
	if sizeofRecordReqAuthData < minMessageSize {
		t.Fatalf("record request auth data %d below minMessageSize", sizeofRecordReqAuthData)
	}
	// A fragment fills a datagram.
	if got := sizeofStaticPacketData + sizeofFragmentAuthData + maxFragmentData; got != maxPacketSize {
		t.Fatalf("full fragment has %d bytes, want %d", got, maxPacketSize)
	}
	// The largest handshake packet must fit into the fragments of one packet: a
	// record of the maximum size, a signature of the maximum size, the ciphertext,
	// and a message which would fill a datagram by itself.
	largest := sizeofStaticPacketData + sizeofHandshakeAuthData + nodekey.MaxSignatureSize +
		nodekey.KEMCiphertextSize + qnr.SizeLimit + (maxPacketSize - sizeofStaticPacketData - sizeofMessageAuthData)
	if limit := MaxFragments * maxFragmentData; largest > limit {
		t.Fatalf("largest handshake packet has %d bytes, fragments carry %d", largest, limit)
	}
}

// This test checks the basic handshake flow where A talks to B and A has no secrets.
func TestHandshake(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	// A -> B   RANDOM PACKET
	packet, _ := net.nodeA.encode(t, net.nodeB, &Findnode{})
	resp := net.nodeB.expectDecode(t, UnknownPacket, packet)

	// A <- B   WHOAREYOU
	challenge := &Whoareyou{
		Nonce:     resp.(*Unknown).Nonce,
		IDNonce:   testIDnonce,
		RecordSeq: 0,
	}
	whoareyou, _ := net.nodeB.encode(t, net.nodeA, challenge)
	net.nodeA.expectDecode(t, WhoareyouPacket, whoareyou)

	// A -> B   FINDNODE (handshake packet)
	findnode, _ := net.nodeA.encodeWithChallenge(t, net.nodeB, challenge, &Findnode{})
	net.nodeB.expectDecode(t, FindnodeMsg, findnode)
	if len(net.nodeB.c.sc.handshakes) > 0 {
		t.Fatalf("node B didn't remove handshake from challenge map")
	}

	// A <- B   NODES
	nodes, _ := net.nodeB.encode(t, net.nodeA, &Nodes{RespCount: 1})
	net.nodeA.expectDecode(t, NodesMsg, nodes)
}

// This test checks that handshake attempts are removed within the timeout.
func TestHandshake_timeout(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	// A -> B   RANDOM PACKET
	packet, _ := net.nodeA.encode(t, net.nodeB, &Findnode{})
	resp := net.nodeB.expectDecode(t, UnknownPacket, packet)

	// A <- B   WHOAREYOU
	challenge := &Whoareyou{
		Nonce:     resp.(*Unknown).Nonce,
		IDNonce:   testIDnonce,
		RecordSeq: 0,
	}
	whoareyou, _ := net.nodeB.encode(t, net.nodeA, challenge)
	net.nodeA.expectDecode(t, WhoareyouPacket, whoareyou)

	// A -> B   FINDNODE (handshake packet) after timeout
	net.clock.Run(handshakeTimeout + 1)
	findnode, _ := net.nodeA.encodeWithChallenge(t, net.nodeB, challenge, &Findnode{})
	net.nodeB.expectDecodeErr(t, errUnexpectedHandshake, findnode)
}

// This test checks handshake behavior when no record is sent in the auth response.
func TestHandshake_norecord(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	// A -> B   RANDOM PACKET
	packet, _ := net.nodeA.encode(t, net.nodeB, &Findnode{})
	resp := net.nodeB.expectDecode(t, UnknownPacket, packet)

	// A <- B   WHOAREYOU
	nodeA := net.nodeA.n()
	if nodeA.Seq() == 0 {
		t.Fatal("need non-zero sequence number")
	}
	challenge := &Whoareyou{
		Nonce:     resp.(*Unknown).Nonce,
		IDNonce:   testIDnonce,
		RecordSeq: nodeA.Seq(),
		Node:      nodeA,
	}
	whoareyou, _ := net.nodeB.encode(t, net.nodeA, challenge)
	net.nodeA.expectDecode(t, WhoareyouPacket, whoareyou)

	// A -> B   FINDNODE
	findnode, _ := net.nodeA.encodeWithChallenge(t, net.nodeB, challenge, &Findnode{})
	net.nodeB.expectDecode(t, FindnodeMsg, findnode)

	// A <- B   NODES
	nodes, _ := net.nodeB.encode(t, net.nodeA, &Nodes{RespCount: 1})
	net.nodeA.expectDecode(t, NodesMsg, nodes)
}

// In this test, A tries to send FINDNODE with existing secrets but B doesn't know
// anything about A.
func TestHandshake_rekey(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	session := testSessionA
	net.nodeA.c.sc.storeNewSession(net.nodeB.id(), net.nodeB.addr(), session)

	// A -> B   FINDNODE (encrypted with zero keys)
	findnode, authTag := net.nodeA.encode(t, net.nodeB, &Findnode{})
	net.nodeB.expectDecode(t, UnknownPacket, findnode)

	// A <- B   WHOAREYOU
	challenge := &Whoareyou{Nonce: authTag, IDNonce: testIDnonce}
	whoareyou, _ := net.nodeB.encode(t, net.nodeA, challenge)
	net.nodeA.expectDecode(t, WhoareyouPacket, whoareyou)

	// Check that new keys haven't been stored yet.
	sa := net.nodeA.c.sc.session(net.nodeB.id(), net.nodeB.addr())
	if !bytes.Equal(sa.writeKey, session.writeKey) || !bytes.Equal(sa.readKey, session.readKey) {
		t.Fatal("node A stored keys too early")
	}
	if s := net.nodeB.c.sc.session(net.nodeA.id(), net.nodeA.addr()); s != nil {
		t.Fatal("node B stored keys too early")
	}

	// A -> B   FINDNODE encrypted with new keys
	findnode, _ = net.nodeA.encodeWithChallenge(t, net.nodeB, challenge, &Findnode{})
	net.nodeB.expectDecode(t, FindnodeMsg, findnode)

	// A <- B   NODES
	nodes, _ := net.nodeB.encode(t, net.nodeA, &Nodes{RespCount: 1})
	net.nodeA.expectDecode(t, NodesMsg, nodes)
}

// In this test A and B start a handshake with each other at the same time. Each of them
// completes its own handshake before the handshake packet of the other arrives, so each
// ends up with the session which the other started. They must still understand each other.
func TestHandshake_crossed(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	// A -> B   RANDOM PACKET
	// B -> A   RANDOM PACKET
	packetA, _ := net.nodeA.encode(t, net.nodeB, &Findnode{})
	packetB, _ := net.nodeB.encode(t, net.nodeA, &Findnode{})
	unknownA := net.nodeB.expectDecode(t, UnknownPacket, packetA)
	unknownB := net.nodeA.expectDecode(t, UnknownPacket, packetB)

	// A <- B   WHOAREYOU
	// B <- A   WHOAREYOU
	challengeA := &Whoareyou{Nonce: unknownA.(*Unknown).Nonce, IDNonce: testIDnonce}
	challengeB := &Whoareyou{Nonce: unknownB.(*Unknown).Nonce, IDNonce: testIDnonce}
	whoareyouA, _ := net.nodeB.encode(t, net.nodeA, challengeA)
	whoareyouB, _ := net.nodeA.encode(t, net.nodeB, challengeB)
	net.nodeA.expectDecode(t, WhoareyouPacket, whoareyouA)
	net.nodeB.expectDecode(t, WhoareyouPacket, whoareyouB)

	// A -> B   PING (handshake packet)
	// B -> A   FINDNODE (handshake packet)
	ping, _ := net.nodeA.encodeWithChallenge(t, net.nodeB, challengeA, &Ping{})
	findnode, _ := net.nodeB.encodeWithChallenge(t, net.nodeA, challengeB, &Findnode{})
	net.nodeB.expectDecode(t, PingMsg, ping)
	net.nodeA.expectDecode(t, FindnodeMsg, findnode)

	// The two nodes hold different sessions now.
	sa := net.nodeA.c.sc.session(net.nodeB.id(), net.nodeB.addr())
	sb := net.nodeB.c.sc.session(net.nodeA.id(), net.nodeA.addr())
	if sa == nil || sb == nil {
		t.Fatal("no session after handshake")
	}
	if bytes.Equal(sa.writeKey, sb.readKey) || bytes.Equal(sa.readKey, sb.writeKey) {
		t.Fatal("the two nodes have the same session, the handshakes did not cross")
	}

	// A <- B   PONG
	// B <- A   NODES
	pong, _ := net.nodeB.encode(t, net.nodeA, &Pong{})
	nodes, _ := net.nodeA.encode(t, net.nodeB, &Nodes{RespCount: 1})
	net.nodeA.expectDecode(t, PongMsg, pong)
	net.nodeB.expectDecode(t, NodesMsg, nodes)

	// Later requests work in both directions, too.
	ping, _ = net.nodeA.encode(t, net.nodeB, &Ping{})
	net.nodeB.expectDecode(t, PingMsg, ping)
	ping, _ = net.nodeB.encode(t, net.nodeA, &Ping{})
	net.nodeA.expectDecode(t, PingMsg, ping)
}

// This test checks that a node keeps the read key of one replaced session only: a message
// which is encrypted for the session before that one starts a handshake.
func TestHandshake_replacedSessionKeys(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	var (
		idA, addrA = net.nodeA.id(), net.nodeA.addr()
		idB, addrB = net.nodeB.id(), net.nodeB.addr()
		sessions   = make([]*session, 3)
	)
	for i := range sessions {
		sessions[i] = &session{
			writeKey: bytes.Repeat([]byte{byte('a' + i)}, 32),
			readKey:  bytes.Repeat([]byte{byte('A' + i)}, 32),
		}
	}
	// B has the first session and uses it for all its messages.
	net.nodeB.c.sc.storeNewSession(idA, addrA, sessions[0].keysFlipped())

	net.nodeA.c.sc.storeNewSession(idB, addrB, sessions[0])
	ping, _ := net.nodeB.encode(t, net.nodeA, &Ping{})
	net.nodeA.expectDecode(t, PingMsg, ping)

	net.nodeA.c.sc.storeNewSession(idB, addrB, sessions[1])
	ping, _ = net.nodeB.encode(t, net.nodeA, &Ping{})
	net.nodeA.expectDecode(t, PingMsg, ping)

	net.nodeA.c.sc.storeNewSession(idB, addrB, sessions[2])
	ping, _ = net.nodeB.encode(t, net.nodeA, &Ping{})
	net.nodeA.expectDecode(t, UnknownPacket, ping)
}

// In this test A and B have different keys before the handshake.
func TestHandshake_rekey2(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	initKeysA := testSessionA
	initKeysB := &session{
		readKey:  []byte("CCCCCCCCCCCCCCCCCCCCCCCCCCCCCCCC"),
		writeKey: []byte("DDDDDDDDDDDDDDDDDDDDDDDDDDDDDDDD"),
	}
	net.nodeA.c.sc.storeNewSession(net.nodeB.id(), net.nodeB.addr(), initKeysA)
	net.nodeB.c.sc.storeNewSession(net.nodeA.id(), net.nodeA.addr(), initKeysB)

	// A -> B   FINDNODE encrypted with initKeysA
	findnode, authTag := net.nodeA.encode(t, net.nodeB, &Findnode{Distances: []uint{3}})
	net.nodeB.expectDecode(t, UnknownPacket, findnode)

	// A <- B   WHOAREYOU
	challenge := &Whoareyou{Nonce: authTag, IDNonce: testIDnonce}
	whoareyou, _ := net.nodeB.encode(t, net.nodeA, challenge)
	net.nodeA.expectDecode(t, WhoareyouPacket, whoareyou)

	// A -> B   FINDNODE (handshake packet)
	findnode, _ = net.nodeA.encodeWithChallenge(t, net.nodeB, challenge, &Findnode{})
	net.nodeB.expectDecode(t, FindnodeMsg, findnode)

	// A <- B   NODES
	nodes, _ := net.nodeB.encode(t, net.nodeA, &Nodes{RespCount: 1})
	net.nodeA.expectDecode(t, NodesMsg, nodes)
}

func TestHandshake_BadHandshakeAttack(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	// A -> B   RANDOM PACKET
	packet, _ := net.nodeA.encode(t, net.nodeB, &Findnode{})
	resp := net.nodeB.expectDecode(t, UnknownPacket, packet)

	// A <- B   WHOAREYOU
	challenge := &Whoareyou{
		Nonce:     resp.(*Unknown).Nonce,
		IDNonce:   testIDnonce,
		RecordSeq: 0,
	}
	whoareyou, _ := net.nodeB.encode(t, net.nodeA, challenge)
	net.nodeA.expectDecode(t, WhoareyouPacket, whoareyou)

	// A -> B   FINDNODE
	incorrectChallenge := &Whoareyou{
		IDNonce:   [32]byte{5, 6, 7, 8, 9, 6, 11, 12},
		RecordSeq: challenge.RecordSeq,
		Node:      challenge.Node,
		sent:      challenge.sent,
	}
	incorrectFindNode, _ := net.nodeA.encodeWithChallenge(t, net.nodeB, incorrectChallenge, &Findnode{})
	incorrectFindNode2 := make([]byte, len(incorrectFindNode))
	copy(incorrectFindNode2, incorrectFindNode)

	net.nodeB.expectDecodeErr(t, errInvalidNonceSig, incorrectFindNode)

	// Reject new findnode as previous handshake is now deleted.
	net.nodeB.expectDecodeErr(t, errUnexpectedHandshake, incorrectFindNode2)

	// The findnode packet is again rejected even with a valid challenge this time.
	findnode, _ := net.nodeA.encodeWithChallenge(t, net.nodeB, challenge, &Findnode{})
	net.nodeB.expectDecodeErr(t, errUnexpectedHandshake, findnode)
}

// This test checks that a handshake packet is tied to the challenge, the recipient and
// the sender it was made for.
func TestHandshake_tampering(t *testing.T) {
	t.Parallel()

	type env struct {
		net       *handshakeTest
		nodeC     handshakeTestNode
		challenge *Whoareyou
	}
	// setup runs the handshake up to the point where A has received WHOAREYOU from
	// B. A third node C has sent A a challenge with the same content.
	setup := func(t *testing.T) *env {
		e := &env{net: newHandshakeTest()}
		t.Cleanup(e.net.close)
		keyC, _ := nodekey.HexToKey(strings.Repeat("cc", nodekey.SeedSize))
		e.nodeC.init(keyC, net.IP{127, 0, 0, 1}, &e.net.clock, DefaultProtocolID)
		t.Cleanup(e.nodeC.ln.Database().Close)
		zeroIV := func(buf []byte) error { return nil }
		e.net.nodeB.c.sc.maskingIVGen = zeroIV
		e.nodeC.c.sc.maskingIVGen = zeroIV

		packet, _ := e.net.nodeA.encode(t, e.net.nodeB, &Findnode{})
		resp := e.net.nodeB.expectDecode(t, UnknownPacket, packet)
		e.challenge = &Whoareyou{Nonce: resp.(*Unknown).Nonce, IDNonce: testIDnonce}
		whoareyou, _ := e.net.nodeB.encode(t, e.net.nodeA, e.challenge)
		e.net.nodeA.expectDecode(t, WhoareyouPacket, whoareyou)

		challengeC := &Whoareyou{Nonce: e.challenge.Nonce, IDNonce: testIDnonce}
		e.nodeC.encode(t, e.net.nodeA, challengeC)
		if !bytes.Equal(challengeC.ChallengeData, e.challenge.ChallengeData) {
			t.Fatal("challenges of B and C differ")
		}
		return e
	}
	flip := func(packet []byte, offset int) []byte {
		cpy := bytes.Clone(packet)
		cpy[offset] ^= 0x01
		return cpy
	}
	// remask returns a copy of the packet, which is masked for node 'from', with its
	// header changed by fn and masked for node 'to'.
	remask := func(packet []byte, from, to qnode.ID, fn func(plain []byte)) []byte {
		var iv [sizeofMaskingIV]byte
		cpy := bytes.Clone(packet)
		copy(iv[:], cpy)
		createMask(from, iv).XORKeyStream(cpy[sizeofMaskingIV:], cpy[sizeofMaskingIV:])
		if fn != nil {
			fn(cpy)
		}
		createMask(to, iv).XORKeyStream(cpy[sizeofMaskingIV:], cpy[sizeofMaskingIV:])
		return cpy
	}
	// The signature follows the fixed part of the auth data, the ciphertext
	// follows the signature, and the record is the last part of the header.
	var (
		authOffset = sizeofStaticPacketData
		sigOffset  = authOffset + sizeofHandshakeAuthData
	)
	sigSize := func(e *env, packet []byte) (size int) {
		remask(packet, e.net.nodeB.id(), e.net.nodeB.id(), func(plain []byte) {
			sizeOffset := authOffset + len(qnode.ID{})
			size = int(plain[sizeOffset])<<8 | int(plain[sizeOffset+1])
		})
		return size
	}

	t.Run("signature", func(t *testing.T) {
		e := setup(t)
		findnode, _ := e.net.nodeA.encodeWithChallenge(t, e.net.nodeB, e.challenge, &Findnode{})
		e.net.nodeB.expectDecodeErr(t, errInvalidNonceSig, flip(findnode, sigOffset+100))
	})
	t.Run("ciphertext", func(t *testing.T) {
		e := setup(t)
		findnode, _ := e.net.nodeA.encodeWithChallenge(t, e.net.nodeB, e.challenge, &Findnode{})
		ctOffset := sigOffset + sigSize(e, findnode)
		e.net.nodeB.expectDecodeErr(t, errInvalidNonceSig, flip(findnode, ctOffset+100))
	})
	t.Run("record", func(t *testing.T) {
		e := setup(t)
		findnode, _ := e.net.nodeA.encodeWithChallenge(t, e.net.nodeB, e.challenge, &Findnode{})
		recordOffset := sigOffset + sigSize(e, findnode) + nodekey.KEMCiphertextSize
		record, _ := rlp.EncodeToBytes(e.net.nodeA.n().Record())
		// Change a byte in the last entry of the record.
		pos := recordOffset + len(record) - 1
		_, err := e.net.nodeB.decode(flip(findnode, pos))
		if err == nil || !strings.HasPrefix(err.Error(), "invalid node record") {
			t.Fatalf("got err %v for modified record, want invalid node record", err)
		}
	})
	t.Run("message", func(t *testing.T) {
		e := setup(t)
		findnode, _ := e.net.nodeA.encodeWithChallenge(t, e.net.nodeB, e.challenge, &Findnode{})
		findnode = bytes.Clone(findnode)
		e.net.nodeB.expectDecodeErr(t, errMessageDecrypt, flip(findnode, len(findnode)-1))
		// The failed attempt has used up the challenge.
		e.net.nodeB.expectDecodeErr(t, errUnexpectedHandshake, findnode)
	})
	t.Run("other-sender", func(t *testing.T) {
		// C answers the challenge that B has sent to A, from A's address. It has
		// no signature of A.
		e := setup(t)
		findnode, _ := e.nodeC.encodeWithChallenge(t, e.net.nodeB, e.challenge, &Findnode{})
		findnode = bytes.Clone(findnode)
		// Under its own ID there is no challenge.
		e.net.nodeB.expectDecodeErr(t, errUnexpectedHandshake, findnode)
		// With A's ID in the header, the record in the packet is not A's.
		idA := e.net.nodeA.id()
		asA := remask(findnode, e.net.nodeB.id(), e.net.nodeB.id(), func(plain []byte) {
			copy(plain[authOffset:], idA[:])
		})
		if _, err := e.net.nodeB.decode(asA); err == nil || !strings.Contains(err.Error(), "wrong ID") {
			t.Fatalf("got err %v for handshake with the record of another node, want wrong ID", err)
		}
	})
	t.Run("other-recipient", func(t *testing.T) {
		// The handshake packet which A made for B is passed on to C, which has
		// sent A a challenge with the same content. The signature in the packet
		// names B as the recipient.
		e := setup(t)
		findnode, _ := e.net.nodeA.encodeWithChallenge(t, e.net.nodeB, e.challenge, &Findnode{})
		forC := remask(findnode, e.net.nodeB.id(), e.nodeC.id(), nil)
		e.nodeC.expectDecodeErr(t, errInvalidNonceSig, forC)
	})
	t.Run("unmodified", func(t *testing.T) {
		e := setup(t)
		findnode, _ := e.net.nodeA.encodeWithChallenge(t, e.net.nodeB, e.challenge, &Findnode{})
		e.net.nodeB.expectDecode(t, FindnodeMsg, findnode)
	})
}

// This test checks the exchange in which a node requests the record of the node that
// challenged it, and then completes the handshake.
func TestRecordRequest(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	// A -> B   RANDOM PACKET
	// A record request without challenge is encoded as a random packet, also when
	// there is a session.
	net.nodeA.c.sc.storeNewSession(net.nodeB.id(), net.nodeB.addr(), testSessionA)
	packet, nonce := net.nodeA.encode(t, net.nodeB, &RecordRequest{})
	resp := net.nodeB.expectDecode(t, UnknownPacket, packet)
	if resp.(*Unknown).Nonce != nonce {
		t.Fatal("wrong nonce in unknown packet")
	}

	// A <- B   WHOAREYOU
	challenge := &Whoareyou{Nonce: nonce, IDNonce: testIDnonce}
	whoareyou, _ := net.nodeB.encode(t, net.nodeA, challenge)
	received := net.nodeA.expectDecode(t, WhoareyouPacket, whoareyou).(*Whoareyou)

	// A request with another nonce is not answered, and neither is a request from
	// another address.
	wrong := *received
	wrong.IDNonce[31] ^= 1
	request, _ := net.nodeA.encodeWithChallenge(t, net.nodeB, &wrong, &RecordRequest{})
	net.nodeB.expectDecodeErr(t, errUnexpectedRecordReq, request)
	request, _ = net.nodeA.encodeWithChallenge(t, net.nodeB, received, &RecordRequest{})
	if _, _, _, err := net.nodeB.c.Decode(request, "127.0.0.2"); err != errUnexpectedRecordReq {
		t.Fatalf("got err %v for record request from another address", err)
	}

	// A -> B   RECORD REQUEST
	// It arrives just before the challenge times out.
	net.clock.Run(handshakeTimeout - 1)
	request, reqNonce := net.nodeA.encodeWithChallenge(t, net.nodeB, received, &RecordRequest{})
	if len(request) != sizeofStaticPacketData+sizeofRecordReqAuthData {
		t.Fatalf("record request has %d bytes", len(request))
	}
	if reqNonce == (Nonce{}) || reqNonce == nonce {
		t.Fatalf("record request has no nonce of its own: %x", reqNonce)
	}
	dec := net.nodeB.expectDecode(t, RecordRequestPacket, request).(*RecordRequest)
	if dec.IDNonce != testIDnonce {
		t.Fatal("wrong ID nonce in decoded record request")
	}
	if dec.Nonce != reqNonce {
		t.Fatalf("wrong nonce in decoded record request: %x, want %x", dec.Nonce, reqNonce)
	}
	// The record is sent once for each challenge.
	net.nodeB.expectDecodeErr(t, errRecordReqTwice, request)

	// A <- B   RECORD
	// The record packet repeats the nonce of the request.
	record, recNonce := net.nodeB.encode(t, net.nodeA, &Record{Nonce: dec.Nonce})
	if recNonce != reqNonce {
		t.Fatalf("record packet encoded with nonce %x, want %x", recNonce, reqNonce)
	}
	got := net.nodeA.expectDecode(t, RecordPacket, record).(*Record)
	if got.Nonce != reqNonce {
		t.Fatalf("wrong nonce in decoded record packet: %x, want %x", got.Nonce, reqNonce)
	}
	nodeB, err := qnode.New(qnode.ValidSchemes, got.Record)
	if err != nil {
		t.Fatalf("invalid record received: %v", err)
	}
	if nodeB.ID() != net.nodeB.id() || nodeB.Seq() != net.nodeB.n().Seq() {
		t.Fatal("received the record of another node")
	}

	// A -> B   FINDNODE (handshake packet)
	// The request has given A the time of another handshake timeout.
	net.clock.Run(handshakeTimeout - 1)
	received.Node = nodeB
	findnode, _, err := net.nodeA.c.Encode(net.nodeB.id(), net.nodeB.addr(), &Findnode{}, received)
	if err != nil {
		t.Fatal(err)
	}
	net.nodeB.expectDecode(t, FindnodeMsg, findnode)

	// A <- B   NODES
	nodes, _ := net.nodeB.encode(t, net.nodeA, &Nodes{RespCount: 1})
	net.nodeA.expectDecode(t, NodesMsg, nodes)

	// Without challenge there is nothing to request the record with.
	request, _ = net.nodeA.encodeWithChallenge(t, net.nodeB, received, &RecordRequest{})
	net.nodeB.expectDecodeErr(t, errUnexpectedRecordReq, request)
}

// This test checks that a challenge which was not answered within the timeout can't be
// used to request the record.
func TestRecordRequest_timeout(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	packet, nonce := net.nodeA.encode(t, net.nodeB, &RecordRequest{})
	net.nodeB.expectDecode(t, UnknownPacket, packet)
	challenge := &Whoareyou{Nonce: nonce, IDNonce: testIDnonce}
	whoareyou, _ := net.nodeB.encode(t, net.nodeA, challenge)
	net.nodeA.expectDecode(t, WhoareyouPacket, whoareyou)

	net.clock.Run(handshakeTimeout + 1)
	request, _ := net.nodeA.encodeWithChallenge(t, net.nodeB, challenge, &RecordRequest{})
	net.nodeB.expectDecodeErr(t, errUnexpectedRecordReq, request)
}

// This test checks that a packet which is split into fragments and put together again
// decodes like the packet itself.
func TestFragments(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	// A -> B   RANDOM PACKET
	packet, _ := net.nodeA.encode(t, net.nodeB, &Findnode{})
	resp := net.nodeB.expectDecode(t, UnknownPacket, packet)

	// A <- B   WHOAREYOU
	challenge := &Whoareyou{Nonce: resp.(*Unknown).Nonce, IDNonce: testIDnonce}
	whoareyou, _ := net.nodeB.encode(t, net.nodeA, challenge)
	net.nodeA.expectDecode(t, WhoareyouPacket, whoareyou)
	if want := (FragmentID{1, 2, 3, 4, 5, 6, 7, 8}); challenge.FragmentID() != want {
		t.Fatalf("wrong fragment ID %x", challenge.FragmentID())
	}

	// A -> B   FINDNODE (handshake packet), in fragments
	findnode, _ := net.nodeA.encodeWithChallenge(t, net.nodeB, challenge, &Findnode{Distances: []uint{255, 254}})
	findnode = bytes.Clone(findnode)
	if len(findnode) <= maxPacketSize {
		t.Fatalf("handshake packet has %d bytes, expected more than a datagram", len(findnode))
	}
	fragments, err := net.nodeA.c.EncodeFragments(net.nodeB.id(), challenge.FragmentID(), findnode)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("handshake packet of %d bytes in %d fragments", len(findnode), len(fragments))
	if want := (len(findnode) + maxFragmentData - 1) / maxFragmentData; len(fragments) != want {
		t.Fatalf("got %d fragments, want %d", len(fragments), want)
	}
	var assembled []byte
	for i, enc := range fragments {
		if len(enc) > maxPacketSize {
			t.Fatalf("fragment %d has %d bytes", i, len(enc))
		}
		if i < len(fragments)-1 && len(enc) != maxPacketSize {
			t.Fatalf("fragment %d has %d bytes, want a full datagram", i, len(enc))
		}
		src, _, p, err := net.nodeB.c.Decode(enc, "127.0.0.1")
		if err != nil {
			t.Fatalf("fragment %d: %v", i, err)
		}
		f, ok := p.(*Fragment)
		if !ok {
			t.Fatalf("fragment %d decoded as %T", i, p)
		}
		if src != net.nodeA.id() {
			t.Fatalf("fragment %d has source %v", i, src)
		}
		if f.ID != challenge.FragmentID() || int(f.Index) != i || int(f.Count) != len(fragments) {
			t.Fatalf("fragment %d: wrong header %x %d/%d", i, f.ID, f.Index, f.Count)
		}
		assembled = append(assembled, f.Data...)
	}
	if !bytes.Equal(assembled, findnode) {
		t.Fatal("fragments don't add up to the packet")
	}
	dec := net.nodeB.expectDecode(t, FindnodeMsg, assembled).(*Findnode)
	if len(dec.Distances) != 2 || dec.Distances[0] != 255 {
		t.Fatalf("wrong message content after reassembly: %+v", dec)
	}

	// A packet that is one byte longer than a fragment gives a last fragment with
	// a single byte.
	fragments, err = net.nodeA.c.EncodeFragments(net.nodeB.id(), FragmentID{}, make([]byte, maxFragmentData+1))
	if err != nil {
		t.Fatal(err)
	}
	if len(fragments) != 2 {
		t.Fatalf("got %d fragments, want 2", len(fragments))
	}
	last := net.nodeB.expectDecode(t, FragmentPacket, fragments[1]).(*Fragment)
	if len(last.Data) != 1 || last.Index != 1 || last.Count != 2 {
		t.Fatalf("wrong last fragment: %d bytes, %d/%d", len(last.Data), last.Index, last.Count)
	}

	// Size limits.
	if _, err := net.nodeA.c.EncodeFragments(net.nodeB.id(), FragmentID{}, make([]byte, MaxFragments*maxFragmentData)); err != nil {
		t.Fatalf("packet of the maximum size: %v", err)
	}
	if _, err := net.nodeA.c.EncodeFragments(net.nodeB.id(), FragmentID{}, make([]byte, MaxFragments*maxFragmentData+1)); err != errTooLarge {
		t.Fatalf("got err %v for packet above the maximum size", err)
	}
	if _, err := net.nodeA.c.EncodeFragments(net.nodeB.id(), FragmentID{}, make([]byte, maxFragmentData)); err == nil {
		t.Fatal("packet that fits a datagram was split")
	}
}

// This test checks the fields of fragment packets.
func TestFragments_invalid(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	encode := func(index, count uint8, datasize int) []byte {
		auth := make([]byte, sizeofFragmentAuthData)
		srcID := net.nodeA.id()
		copy(auth, srcID[:])
		auth[len(srcID)+8], auth[len(srcID)+9] = index, count
		head := Header{
			StaticHeader: StaticHeader{ProtocolID: DefaultProtocolID, Version: version, Flag: flagFragment, AuthSize: uint16(len(auth))},
			AuthData:     auth,
		}
		enc, _ := net.nodeA.c.EncodeRaw(net.nodeB.id(), head, make([]byte, datasize))
		return bytes.Clone(enc)
	}
	tests := []struct {
		name         string
		index, count uint8
		datasize     int
		wantErr      error
	}{
		{"first of two", 0, 2, maxFragmentData, nil},
		{"last of two", 1, 2, 1, nil},
		{"last of two, full", 1, 2, maxFragmentData, nil},
		{"last of the maximum", MaxFragments - 1, MaxFragments, 100, nil},
		{"single fragment", 0, 1, 100, errInvalidFragment},
		{"count zero", 0, 0, 100, errInvalidFragment},
		{"count above the maximum", 0, MaxFragments + 1, maxFragmentData, errInvalidFragment},
		{"index equal to count", 2, 2, 100, errInvalidFragment},
		{"index above count", 200, 2, 100, errInvalidFragment},
		{"first fragment not full", 0, 2, maxFragmentData - 1, errInvalidFragment},
		{"middle fragment not full", 1, 3, 100, errInvalidFragment},
		{"no data", 1, 2, 0, errMsgTooShort},
	}
	for _, test := range tests {
		_, err := net.nodeB.decode(encode(test.index, test.count, test.datasize))
		if err != test.wantErr {
			t.Errorf("%s: got err %v, want %v", test.name, err, test.wantErr)
		}
	}
}

// This test checks that the session keys are AES-256 keys, one for each direction.
func TestHandshake_sessionKeys(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	packet, _ := net.nodeA.encode(t, net.nodeB, &Findnode{})
	resp := net.nodeB.expectDecode(t, UnknownPacket, packet)
	challenge := &Whoareyou{Nonce: resp.(*Unknown).Nonce, IDNonce: testIDnonce}
	whoareyou, _ := net.nodeB.encode(t, net.nodeA, challenge)
	net.nodeA.expectDecode(t, WhoareyouPacket, whoareyou)
	findnode, _ := net.nodeA.encodeWithChallenge(t, net.nodeB, challenge, &Findnode{})
	net.nodeB.expectDecode(t, FindnodeMsg, findnode)

	sa := net.nodeA.c.sc.session(net.nodeB.id(), net.nodeB.addr())
	sb := net.nodeB.c.sc.session(net.nodeA.id(), net.nodeA.addr())
	if sa == nil || sb == nil {
		t.Fatal("no session after handshake")
	}
	if len(sa.writeKey) != 32 || len(sa.readKey) != 32 {
		t.Fatalf("keys have %d and %d bytes, want 32", len(sa.writeKey), len(sa.readKey))
	}
	if !bytes.Equal(sa.writeKey, sb.readKey) || !bytes.Equal(sa.readKey, sb.writeKey) {
		t.Fatal("the two nodes have different keys")
	}
	if bytes.Equal(sa.writeKey, sa.readKey) {
		t.Fatal("both directions use the same key")
	}
}

func TestEncodeWhoareyouResend(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	// A -> B   WHOAREYOU
	challenge := &Whoareyou{
		Nonce:     Nonce{1, 2, 3, 4},
		IDNonce:   testIDnonce,
		RecordSeq: 0,
	}
	enc, _ := net.nodeA.encode(t, net.nodeB, challenge)
	net.nodeB.expectDecode(t, WhoareyouPacket, enc)
	whoareyou1 := bytes.Clone(enc)

	if len(challenge.ChallengeData) == 0 {
		t.Fatal("ChallengeData not assigned by encode")
	}

	// A -> B   WHOAREYOU
	// Send the same challenge again. This should produce exactly
	// the same bytes as the first send.
	enc, _ = net.nodeA.encode(t, net.nodeB, challenge)
	whoareyou2 := bytes.Clone(enc)
	if !bytes.Equal(whoareyou2, whoareyou1) {
		t.Fatal("re-encoded challenge not equal to first")
	}
}

// This test checks some malformed packets.
func TestDecodeErrorsV5(t *testing.T) {
	t.Parallel()
	net := newHandshakeTest()
	defer net.close()

	b := make([]byte, 0)
	net.nodeA.expectDecodeErr(t, errTooShort, b)

	b = make([]byte, minPacketSize-1)
	net.nodeA.expectDecodeErr(t, errTooShort, b)

	b = make([]byte, minPacketSize)
	net.nodeA.expectDecodeErr(t, errInvalidHeader, b)

	b = make([]byte, MaxFragments*maxFragmentData+1)
	net.nodeA.expectDecodeErr(t, errTooLarge, b)

	// encodeRaw encodes a packet to node B with the given flag and content.
	encodeRaw := func(flag byte, authdata, msgdata []byte, mod func(*Header)) []byte {
		head := Header{
			StaticHeader: StaticHeader{
				ProtocolID: DefaultProtocolID,
				Version:    version,
				Flag:       flag,
				AuthSize:   uint16(len(authdata)),
			},
			AuthData: authdata,
		}
		if mod != nil {
			mod(&head)
		}
		enc, err := net.nodeA.c.EncodeRaw(net.nodeB.id(), head, msgdata)
		if err != nil {
			t.Fatal(err)
		}
		return bytes.Clone(enc)
	}
	srcID := net.nodeA.id()
	expectErrPrefix := func(name, prefix string, packet []byte) {
		t.Helper()
		if _, err := net.nodeB.decode(packet); err == nil || !strings.HasPrefix(err.Error(), prefix) {
			t.Errorf("%s: got err %v, want %q", name, err, prefix)
		}
	}

	t.Run("header", func(t *testing.T) {
		p := encodeRaw(flagMessage, srcID[:], make([]byte, 20), func(h *Header) { h.ProtocolID = [6]byte{'d', 'i', 's', 'c', 'v', '5'} })
		net.nodeB.expectDecodeErr(t, errInvalidHeader, p)
		p = encodeRaw(flagMessage, srcID[:], make([]byte, 20), func(h *Header) { h.Version = 0 })
		net.nodeB.expectDecodeErr(t, errMinVersion, p)
		p = encodeRaw(9, make([]byte, 100), nil, nil)
		net.nodeB.expectDecodeErr(t, errInvalidFlag, p)
		p = encodeRaw(flagMessage, make([]byte, 100), nil, func(h *Header) { h.AuthSize = 101 })
		net.nodeB.expectDecodeErr(t, errAuthSize, p)
		// A packet for another node does not unmask to a valid header.
		net.nodeA.expectDecodeErr(t, errInvalidHeader, encodeRaw(flagMessage, srcID[:], make([]byte, 20), nil))
	})

	t.Run("message-size", func(t *testing.T) {
		net.nodeB.expectDecodeErr(t, errMsgTooShort, encodeRaw(flagMessage, srcID[:], make([]byte, 15), nil))
		net.nodeB.expectDecodeErr(t, errMsgTooShort, encodeRaw(flagHandshake, srcID[:], make([]byte, 15), nil))
		net.nodeB.expectDecodeErr(t, errMsgTooShort, encodeRaw(flagRecordRequest, srcID[:], make([]byte, 15), nil))
	})

	t.Run("auth-size", func(t *testing.T) {
		expectErrPrefix("whoareyou", "invalid auth size", encodeRaw(flagWhoareyou, make([]byte, sizeofWhoareyouAuthData+1), nil, nil))
		expectErrPrefix("whoareyou", "invalid auth size", encodeRaw(flagWhoareyou, make([]byte, sizeofWhoareyouAuthData-1), make([]byte, 10), nil))
		expectErrPrefix("message", "invalid auth size", encodeRaw(flagMessage, make([]byte, sizeofMessageAuthData+1), make([]byte, 20), nil))
		expectErrPrefix("record request", "invalid auth size", encodeRaw(flagRecordRequest, make([]byte, sizeofRecordReqAuthData+1), nil, nil))
		expectErrPrefix("fragment", "invalid auth size", encodeRaw(flagFragment, make([]byte, sizeofFragmentAuthData+1), make([]byte, 20), nil))
		expectErrPrefix("handshake", "header authsize", encodeRaw(flagHandshake, make([]byte, sizeofHandshakeAuthData-1), make([]byte, 20), nil))
	})

	t.Run("handshake-sizes", func(t *testing.T) {
		// The sizes of signature and ciphertext point beyond the auth data.
		auth := make([]byte, sizeofHandshakeAuthData+10)
		copy(auth, srcID[:])
		sizes := auth[len(srcID):]
		sizes[0], sizes[1] = 0, 6 // signature size
		sizes[2], sizes[3] = 0, 5 // ciphertext size
		net.nodeB.expectDecodeErr(t, errTooShort, encodeRaw(flagHandshake, auth, make([]byte, 20), nil))
		// With sizes that fit, the packet is a handshake nobody asked for.
		sizes[1] = 5
		net.nodeB.expectDecodeErr(t, errUnexpectedHandshake, encodeRaw(flagHandshake, auth, make([]byte, 20), nil))
	})

	t.Run("record", func(t *testing.T) {
		expectErrPrefix("empty record", "invalid record packet", encodeRaw(flagRecord, nil, make([]byte, 60), nil))
		expectErrPrefix("garbage record", "invalid record packet", encodeRaw(flagRecord, make([]byte, 100), nil, nil))
		// A record with data behind it.
		record, _ := rlp.EncodeToBytes(net.nodeA.n().Record())
		expectErrPrefix("record with trailing byte", "invalid record packet", encodeRaw(flagRecord, append(record, 0), nil, nil))
		// The record is too large for the size limit of records.
		big := net.nodeA.n().Record()
		big.Set(qnr.WithEntry("x", make([]byte, 600)))
		expectErrPrefix("oversized record", "invalid record packet", encodeRaw(flagRecord, mustEncodeUnsigned(t, big), nil, nil))
	})
}

// mustEncodeUnsigned encodes the content of a record with an arbitrary signature.
func mustEncodeUnsigned(t *testing.T, r *qnr.Record) []byte {
	t.Helper()
	list := []any{make([]byte, 1200)}
	list = r.AppendElements(list)
	enc, err := rlp.EncodeToBytes(list)
	if err != nil {
		t.Fatal(err)
	}
	return enc
}

// This test checks that all test vectors can be decoded.
func TestTestVectorsV5(t *testing.T) {
	var (
		idA     = qnode.PubkeyToID(testKeyA.Public())
		idB     = qnode.PubkeyToID(testKeyB.Public())
		addr    = "127.0.0.1"
		session = &session{
			writeKey: hexutil.MustDecode("0x0000000000000000000000000000000000000000000000000000000000000000"),
			readKey:  hexutil.MustDecode("0x0101010101010101010101010101010101010101010101010101010101010101"),
		}
		challenge0A, challenge1A, challenge0B Whoareyou
	)

	// Create challenge packets.
	c := Whoareyou{
		Nonce:   Nonce{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12},
		IDNonce: testIDnonce,
	}
	challenge0A, challenge1A, challenge0B = c, c, c
	// The sequence number of a local node record starts at the current time in
	// milliseconds. This is above it, so the handshake carries no record.
	challenge1A.RecordSeq = 1 << 62
	net := newHandshakeTest()
	challenge0A.Node = net.nodeA.n()
	challenge0B.Node = net.nodeB.n()
	challenge1A.Node = net.nodeA.n()
	net.close()

	type testVectorTest struct {
		name      string               // test vector name
		packet    Packet               // the packet to be encoded
		challenge *Whoareyou           // handshake challenge passed to encoder
		prep      func(*handshakeTest) // called before encode/decode
		check     func(*testing.T, *handshakeTest, Packet)
	}
	tests := []testVectorTest{
		{
			name:   "pqdisc-whoareyou",
			packet: &challenge0B,
			check: func(t *testing.T, net *handshakeTest, p Packet) {
				w := p.(*Whoareyou)
				if w.IDNonce != testIDnonce || w.Nonce != c.Nonce || w.RecordSeq != 0 {
					t.Errorf("wrong challenge content: %+v", w)
				}
			},
		},
		{
			name: "pqdisc-ping-message",
			packet: &Ping{
				ReqID:  []byte{0, 0, 0, 1},
				QNRSeq: 2,
			},
			prep: func(net *handshakeTest) {
				net.nodeA.c.sc.storeNewSession(idB, addr, session)
				net.nodeB.c.sc.storeNewSession(idA, addr, session.keysFlipped())
			},
		},
		{
			name: "pqdisc-ping-handshake-qnr",
			packet: &Ping{
				ReqID:  []byte{0, 0, 0, 1},
				QNRSeq: 1,
			},
			challenge: &challenge0A,
			prep: func(net *handshakeTest) {
				// Update challenge.Header.AuthData.
				net.nodeA.c.Encode(idB, "", &challenge0A, nil)
				net.nodeB.c.sc.storeSentHandshake(idA, addr, &challenge0A)
			},
		},
		{
			name: "pqdisc-ping-handshake",
			packet: &Ping{
				ReqID:  []byte{0, 0, 0, 1},
				QNRSeq: 1,
			},
			challenge: &challenge1A,
			prep: func(net *handshakeTest) {
				// Update challenge data.
				net.nodeA.c.Encode(idB, "", &challenge1A, nil)
				net.nodeB.c.sc.storeSentHandshake(idA, addr, &challenge1A)
			},
		},
		{
			name:      "pqdisc-record-request",
			packet:    &RecordRequest{},
			challenge: &challenge0A,
			prep: func(net *handshakeTest) {
				net.nodeB.c.sc.storeSentHandshake(idA, addr, &challenge0A)
			},
			check: func(t *testing.T, net *handshakeTest, p Packet) {
				if p.(*RecordRequest).IDNonce != testIDnonce {
					t.Errorf("wrong ID nonce in record request: %x", p.(*RecordRequest).IDNonce)
				}
				if p.(*RecordRequest).Nonce == (Nonce{}) {
					t.Errorf("no nonce in record request")
				}
			},
		},
		{
			name:   "pqdisc-record",
			packet: &Record{Nonce: Nonce{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}},
			check: func(t *testing.T, net *handshakeTest, p Packet) {
				if p.(*Record).Nonce != (Nonce{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}) {
					t.Errorf("wrong nonce in record packet: %x", p.(*Record).Nonce)
				}
				n, err := qnode.New(qnode.ValidSchemes, p.(*Record).Record)
				if err != nil {
					t.Fatalf("invalid record in packet: %v", err)
				}
				if n.ID() != idA || !n.Pubkey().Equal(testKeyA.Public()) {
					t.Errorf("record of the wrong node: %v", n.ID())
				}
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			net := newHandshakeTest()
			defer net.close()

			// Override all random inputs.
			net.nodeA.c.sc.nonceGen = func(counter uint32) (Nonce, error) {
				return Nonce{0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF}, nil
			}
			net.nodeA.c.sc.maskingIVGen = func(buf []byte) error {
				return nil // all zero
			}

			// Prime the codec for encoding/decoding.
			if test.prep != nil {
				test.prep(net)
			}

			file := filepath.Join("testdata", test.name+".txt")
			if *writeTestVectorsFlag {
				// Encode the packet.
				d, nonce := net.nodeA.encodeWithChallenge(t, net.nodeB, test.challenge, test.packet)
				comment := testVectorComment(net, test.packet, test.challenge, nonce)
				writeTestVector(file, comment, d)
			}
			enc := hexFile(file)
			dec := net.nodeB.expectDecode(t, test.packet.Kind(), enc)
			if ping, ok := test.packet.(*Ping); ok {
				got := dec.(*Ping)
				if !bytes.Equal(got.ReqID, ping.ReqID) || got.QNRSeq != ping.QNRSeq {
					t.Errorf("wrong ping content: %+v", got)
				}
			}
			if test.check != nil {
				test.check(t, net, dec)
			}
		})
	}
}

// testVectorComment creates the commentary for discv5 test vector files.
func testVectorComment(net *handshakeTest, p Packet, challenge *Whoareyou, nonce Nonce) string {
	o := new(strings.Builder)
	printWhoareyou := func(p *Whoareyou) {
		fmt.Fprintf(o, "whoareyou.challenge-data = %#x\n", p.ChallengeData)
		fmt.Fprintf(o, "whoareyou.request-nonce = %#x\n", p.Nonce[:])
		fmt.Fprintf(o, "whoareyou.id-nonce = %#x\n", p.IDNonce[:])
		fmt.Fprintf(o, "whoareyou.qnr-seq = %d\n", p.RecordSeq)
	}

	fmt.Fprintf(o, "src-node-key-seed = %#x\n", testKeyA.Seed())
	fmt.Fprintf(o, "dest-node-key-seed = %#x\n", testKeyB.Seed())
	fmt.Fprintf(o, "src-node-id = %#x\n", net.nodeA.id().Bytes())
	fmt.Fprintf(o, "dest-node-id = %#x\n", net.nodeB.id().Bytes())
	switch p := p.(type) {
	case *Whoareyou:
		// WHOAREYOU packet.
		printWhoareyou(p)
	case *RecordRequest:
		fmt.Fprint(o, "\nrequest answers the challenge:\n\n")
		printWhoareyou(challenge)
	case *Record:
		fmt.Fprintf(o, "record.seq = %d\n", net.nodeA.n().Seq())
	case *Ping:
		fmt.Fprintf(o, "nonce = %#x\n", nonce[:])
		fmt.Fprintf(o, "read-key = %#x\n", net.nodeA.c.sc.session(net.nodeB.id(), net.nodeB.addr()).writeKey)
		fmt.Fprintf(o, "ping.req-id = %#x\n", p.ReqID)
		fmt.Fprintf(o, "ping.qnr-seq = %d\n", p.QNRSeq)
		if challenge != nil {
			// Handshake message packet.
			fmt.Fprint(o, "\nhandshake inputs:\n\n")
			printWhoareyou(challenge)
		}
	default:
		panic(fmt.Errorf("unhandled packet type %T", p))
	}
	return o.String()
}

// This benchmark checks performance of handshake packet decoding.
func BenchmarkV5_DecodeHandshakePing(b *testing.B) {
	net := newHandshakeTest()
	defer net.close()

	var (
		idA       = net.nodeA.id()
		challenge = &Whoareyou{Node: net.nodeB.n()}
		message   = &Ping{ReqID: []byte("reqid")}
	)
	enc, _, err := net.nodeA.c.Encode(net.nodeB.id(), "", message, challenge)
	if err != nil {
		b.Fatal("can't encode handshake packet")
	}
	challenge.Node = nil // force QNR signature verification in decoder

	input := make([]byte, len(enc))
	for b.Loop() {
		copy(input, enc)
		net.nodeB.c.sc.storeSentHandshake(idA, "", challenge)
		_, _, _, err := net.nodeB.c.Decode(input, "")
		if err != nil {
			b.Fatal(err)
		}
	}
}

// This benchmark checks how long it takes to decode an encrypted ping packet.
func BenchmarkV5_DecodePing(b *testing.B) {
	net := newHandshakeTest()
	defer net.close()

	session := testSessionA
	net.nodeA.c.sc.storeNewSession(net.nodeB.id(), net.nodeB.addr(), session)
	net.nodeB.c.sc.storeNewSession(net.nodeA.id(), net.nodeA.addr(), session.keysFlipped())
	addrB := net.nodeA.addr()
	ping := &Ping{ReqID: []byte("reqid"), QNRSeq: 5}
	enc, _, err := net.nodeA.c.Encode(net.nodeB.id(), addrB, ping, nil)
	if err != nil {
		b.Fatalf("can't encode: %v", err)
	}

	input := make([]byte, len(enc))
	for b.Loop() {
		copy(input, enc)
		_, _, packet, _ := net.nodeB.c.Decode(input, addrB)
		if _, ok := packet.(*Ping); !ok {
			b.Fatalf("wrong packet type %T", packet)
		}
	}
}

var pp = spew.NewDefaultConfig()

type handshakeTest struct {
	nodeA, nodeB handshakeTestNode
	clock        mclock.Simulated
}

type handshakeTestNode struct {
	ln *qnode.LocalNode
	c  *Codec
}

func newHandshakeTest() *handshakeTest {
	t := new(handshakeTest)
	t.nodeA.init(testKeyA, net.IP{127, 0, 0, 1}, &t.clock, DefaultProtocolID)
	t.nodeB.init(testKeyB, net.IP{127, 0, 0, 1}, &t.clock, DefaultProtocolID)
	return t
}

func (t *handshakeTest) close() {
	t.nodeA.ln.Database().Close()
	t.nodeB.ln.Database().Close()
}

func (n *handshakeTestNode) init(key *nodekey.PrivateKey, ip net.IP, clock mclock.Clock, protocolID [6]byte) {
	db, _ := qnode.OpenDB("")
	n.ln = qnode.NewLocalNode(db, key)
	n.ln.SetStaticIP(ip)
	n.c = NewCodec(n.ln, key, clock, nil)
}

func (n *handshakeTestNode) encode(t testing.TB, to handshakeTestNode, p Packet) ([]byte, Nonce) {
	t.Helper()
	return n.encodeWithChallenge(t, to, nil, p)
}

func (n *handshakeTestNode) encodeWithChallenge(t testing.TB, to handshakeTestNode, c *Whoareyou, p Packet) ([]byte, Nonce) {
	t.Helper()

	// Copy challenge and add destination node. This avoids sharing 'c' among the two codecs.
	var challenge *Whoareyou
	if c != nil {
		challengeCopy := *c
		challenge = &challengeCopy
		challenge.Node = to.n()
	}
	// Encode to destination.
	enc, nonce, err := n.c.Encode(to.id(), to.addr(), p, challenge)
	if err != nil {
		t.Fatal(fmt.Errorf("(%s) %v", n.ln.ID().TerminalString(), err))
	}
	t.Logf("(%s) -> (%s)   %s\n%s", n.ln.ID().TerminalString(), to.id().TerminalString(), p.Name(), hex.Dump(enc))
	return enc, nonce
}

func (n *handshakeTestNode) expectDecode(t *testing.T, ptype byte, p []byte) Packet {
	t.Helper()

	dec, err := n.decode(p)
	if err != nil {
		t.Fatal(fmt.Errorf("(%s) %v", n.ln.ID().TerminalString(), err))
	}
	t.Logf("(%s) %#v", n.ln.ID().TerminalString(), pp.NewFormatter(dec))
	if dec.Kind() != ptype {
		t.Fatalf("expected packet type %d, got %d", ptype, dec.Kind())
	}
	return dec
}

func (n *handshakeTestNode) expectDecodeErr(t *testing.T, wantErr error, p []byte) {
	t.Helper()
	if _, err := n.decode(p); !errors.Is(err, wantErr) {
		t.Fatal(fmt.Errorf("(%s) got err %q, want %q", n.ln.ID().TerminalString(), err, wantErr))
	}
}

func (n *handshakeTestNode) decode(input []byte) (Packet, error) {
	_, _, p, err := n.c.Decode(input, "127.0.0.1")
	return p, err
}

func (n *handshakeTestNode) n() *qnode.Node {
	return n.ln.Node()
}

func (n *handshakeTestNode) addr() string {
	return n.ln.Node().IP().String()
}

func (n *handshakeTestNode) id() qnode.ID {
	return n.ln.ID()
}

// hexFile reads the given file and decodes the hex data contained in it.
// Whitespace and any lines beginning with the # character are ignored.
func hexFile(file string) []byte {
	fileContent, err := os.ReadFile(file)
	if err != nil {
		panic(err)
	}

	// Gather hex data, ignore comments.
	var text []byte
	for line := range bytes.SplitSeq(fileContent, []byte("\n")) {
		line = bytes.TrimSpace(line)
		if len(line) > 0 && line[0] == '#' {
			continue
		}
		text = append(text, line...)
	}

	// Parse the hex.
	if bytes.HasPrefix(text, []byte("0x")) {
		text = text[2:]
	}
	data := make([]byte, hex.DecodedLen(len(text)))
	if _, err := hex.Decode(data, text); err != nil {
		panic("invalid hex in " + file)
	}
	return data
}

// writeTestVector writes a test vector file with the given commentary and binary data.
func writeTestVector(file, comment string, data []byte) {
	fd, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0644)
	if err != nil {
		panic(err)
	}
	defer fd.Close()

	if len(comment) > 0 {
		for line := range strings.SplitSeq(strings.TrimSpace(comment), "\n") {
			fmt.Fprintf(fd, "# %s\n", line)
		}
		fmt.Fprintln(fd)
	}
	for len(data) > 0 {
		var chunk []byte
		if len(data) < 32 {
			chunk = data
		} else {
			chunk = data[:32]
		}
		data = data[len(chunk):]
		fmt.Fprintf(fd, "%x\n", chunk)
	}
}
