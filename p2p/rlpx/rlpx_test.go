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

package rlpx

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	crand "crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/stretchr/testify/assert"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/pipes"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/rlp"
	"github.com/theQRL/go-qrllib/crypto/mlkem1024"
)

var (
	keyA = testKey(0x0a) // the initiator in most tests
	keyB = testKey(0x0b) // the recipient in most tests
	keyC = testKey(0x0c) // a third party
)

func testKey(b byte) *nodekey.PrivateKey {
	key, err := nodekey.FromSeed(bytes.Repeat([]byte{b}, nodekey.SeedSize))
	if err != nil {
		panic("couldn't create key: " + err.Error())
	}
	return key
}

func idOf(key *nodekey.PrivateKey) *qnode.ID {
	id := qnode.PubkeyToID(key.Public())
	return &id
}

type message struct {
	code uint64
	data []byte
	err  error
}

func TestHandshake(t *testing.T) {
	p1, p2 := createPeers(t)
	p1.Close()
	p2.Close()
}

// This test checks that messages can be sent and received through WriteMsg/ReadMsg.
func TestReadWriteMsg(t *testing.T) {
	peer1, peer2 := createPeers(t)
	defer peer1.Close()
	defer peer2.Close()

	testCode := uint64(23)
	testData := []byte("test")
	checkMsgReadWrite(t, peer1, peer2, testCode, testData)
	checkMsgReadWrite(t, peer2, peer1, testCode, testData)

	t.Log("enabling snappy")
	peer1.SetSnappy(true)
	peer2.SetSnappy(true)
	checkMsgReadWrite(t, peer1, peer2, testCode, testData)
	checkMsgReadWrite(t, peer2, peer1, testCode, testData)

	// A message that spans many AES blocks, and an empty one.
	big := make([]byte, 100000)
	rand.New(rand.NewSource(1)).Read(big)
	checkMsgReadWrite(t, peer1, peer2, 1<<40, big)
	checkMsgReadWrite(t, peer1, peer2, 0, []byte{})
}

func checkMsgReadWrite(t *testing.T, p1, p2 *Conn, msgCode uint64, msgData []byte) {
	t.Helper()

	// Set up the reader.
	ch := make(chan message, 1)
	go func() {
		var msg message
		msg.code, msg.data, _, msg.err = p1.Read()
		ch <- msg
	}()

	// Write the message.
	_, err := p2.Write(msgCode, msgData)
	if err != nil {
		t.Fatal(err)
	}

	// Check it was received correctly.
	msg := <-ch
	assert.NoError(t, msg.err)
	assert.Equal(t, msgCode, msg.code, "wrong message code returned from ReadMsg")
	assert.True(t, bytes.Equal(msgData, msg.data), "wrong message data returned from ReadMsg")
}

func createPeers(t *testing.T) (peer1, peer2 *Conn) {
	conn1, conn2 := net.Pipe()
	peer1 = NewConn(conn1, idOf(keyB)) // dialer
	peer2 = NewConn(conn2, nil)        // listener
	doHandshake(t, peer1, peer2, keyA, keyB)
	return peer1, peer2
}

func doHandshake(t *testing.T, peer1, peer2 *Conn, key1, key2 *nodekey.PrivateKey) {
	keyChan := make(chan *nodekey.PublicKey, 1)
	go func() {
		pubKey, err := peer2.Handshake(key2)
		if err != nil {
			t.Errorf("peer2 could not do handshake: %v", err)
		}
		keyChan <- pubKey
	}()

	pubKey2, err := peer1.Handshake(key1)
	if err != nil {
		t.Errorf("peer1 could not do handshake: %v", err)
	}
	pubKey1 := <-keyChan

	// Confirm the handshake was successful.
	if !pubKey1.Equal(key1.Public()) || !pubKey2.Equal(key2.Public()) {
		t.Fatal("unsuccessful handshake")
	}
}

// runHandshake runs the two sides of a handshake over a pipe and returns what each side
// negotiated.
func runHandshake(t *testing.T, initiatorKey, recipientKey *nodekey.PrivateKey) (initiator, recipient Secrets) {
	t.Helper()
	conn1, conn2 := net.Pipe()
	defer conn1.Close()
	defer conn2.Close()

	done := make(chan error, 1)
	go func() {
		var (
			h   handshakeState
			err error
		)
		recipient, err = h.runRecipient(conn2, recipientKey)
		done <- err
	}()
	var (
		h   handshakeState
		err error
	)
	initiator, err = h.runInitiator(conn1, initiatorKey, *idOf(recipientKey))
	if err != nil {
		t.Fatalf("initiator: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("recipient: %v", err)
	}
	return initiator, recipient
}

// TestHandshakeKeys checks that the two sides derive the same pair of keys, that the
// two directions have different keys, and that a second handshake between the same
// nodes gives new keys.
func TestHandshakeKeys(t *testing.T) {
	i1, r1 := runHandshake(t, keyA, keyB)
	if len(i1.EgressKey) != 32 || len(i1.IngressKey) != 32 {
		t.Fatalf("keys have %d and %d bytes, want 32", len(i1.EgressKey), len(i1.IngressKey))
	}
	if !bytes.Equal(i1.EgressKey, r1.IngressKey) || !bytes.Equal(i1.IngressKey, r1.EgressKey) {
		t.Fatal("the two sides derived different keys")
	}
	if bytes.Equal(i1.EgressKey, i1.IngressKey) {
		t.Fatal("both directions use the same key")
	}
	if !i1.remote.Equal(keyB.Public()) || !r1.remote.Equal(keyA.Public()) {
		t.Fatal("wrong remote identity")
	}

	i2, _ := runHandshake(t, keyA, keyB)
	if bytes.Equal(i1.EgressKey, i2.EgressKey) || bytes.Equal(i1.IngressKey, i2.IngressKey) {
		t.Fatal("two handshakes gave the same keys")
	}
}

// frameConns returns two connections with fixed session keys, as left behind by a
// handshake, that are not attached to a network connection.
func frameConns(t *testing.T) (a, b *Conn) {
	t.Helper()
	keyAB := bytes.Repeat([]byte{0x01}, keyLen)
	keyBA := bytes.Repeat([]byte{0x02}, keyLen)
	a, b = NewConn(nil, nil), NewConn(nil, nil)
	if err := a.InitWithSecrets(Secrets{EgressKey: keyAB, IngressKey: keyBA}); err != nil {
		t.Fatal(err)
	}
	if err := b.InitWithSecrets(Secrets{EgressKey: keyBA, IngressKey: keyAB}); err != nil {
		t.Fatal(err)
	}
	return a, b
}

// This test checks the frame data of written messages.
func TestFrameReadWrite(t *testing.T) {
	a, b := frameConns(t)

	msgCode := uint64(8)
	msg := []uint{1, 2, 3, 4}
	msgEnc, _ := rlp.EncodeToBytes(msg)
	wantContent := unhex("08C401020304")

	// The expected frame, built without the code under test: the header is the
	// three-byte size sealed under nonce 0, the data is sealed under nonce 1.
	block, err := aes.NewCipher(bytes.Repeat([]byte{0x01}, 32))
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := func(n uint64) []byte {
		b := make([]byte, 12)
		binary.BigEndian.PutUint64(b[4:], n)
		return b
	}
	want := gcm.Seal(nil, nonce(0), []byte{0, 0, byte(len(wantContent))}, nil)
	want = gcm.Seal(want, nonce(1), wantContent, nil)

	// The same frame as fixed bytes, so that a change of the format is noticed.
	golden := unhex(`
		bf359e 79201ff900e153108986b7bd140f2683
		b31e9185df3a 93b3483b02f87b4457843a75cb72e112
	`)

	// Check writeFrame. The frame that's written should be equal to the test vector.
	buf := new(bytes.Buffer)
	if err := a.session.writeFrame(buf, msgCode, msgEnc); err != nil {
		t.Fatalf("WriteMsg error: %v", err)
	}
	if !bytes.Equal(buf.Bytes(), want) {
		t.Fatalf("output mismatch:\n  got:  %x\n  want: %x", buf.Bytes(), want)
	}
	if !bytes.Equal(buf.Bytes(), golden) {
		t.Fatalf("output differs from the fixed test vector:\n  got:  %x\n  want: %x", buf.Bytes(), golden)
	}
	if len(want) != 3+16+len(wantContent)+16 {
		t.Fatalf("frame has %d bytes, want %d", len(want), 3+16+len(wantContent)+16)
	}

	// Check readFrame on the test vector.
	content, err := b.session.readFrame(bytes.NewReader(golden))
	if err != nil {
		t.Fatalf("ReadMsg error: %v", err)
	}
	if !bytes.Equal(content, wantContent) {
		t.Errorf("frame content mismatch:\ngot  %x\nwant %x", content, wantContent)
	}
}

// TestFrameTampering checks that the receiving side rejects every stream of frames
// that is not exactly what the sending side wrote.
func TestFrameTampering(t *testing.T) {
	// writeFrames returns three frames written by one side.
	writeFrames := func(c *Conn) [][]byte {
		var frames [][]byte
		for i := 0; i < 3; i++ {
			buf := new(bytes.Buffer)
			if err := c.session.writeFrame(buf, uint64(i), []byte{byte(i), 0xaa, 0xbb, 0xcc}); err != nil {
				t.Fatal(err)
			}
			frames = append(frames, buf.Bytes())
		}
		return frames
	}
	// readAll reads frames until an error occurs and returns the number of frames
	// read and the error.
	readAll := func(c *Conn, stream []byte) (int, error) {
		r := bytes.NewReader(stream)
		for n := 0; ; n++ {
			if _, err := c.session.readFrame(r); err != nil {
				return n, err
			}
		}
	}
	join := func(frames ...[]byte) []byte { return bytes.Join(frames, nil) }
	flip := func(frame []byte, pos int) []byte {
		cpy := append([]byte(nil), frame...)
		cpy[pos] ^= 0x01
		return cpy
	}

	// The unmodified stream is read to its end.
	a, b := frameConns(t)
	f := writeFrames(a)
	if n, err := readAll(b, join(f...)); n != 3 || err != io.EOF {
		t.Fatalf("unmodified stream: read %d frames, error %v; want 3 frames and EOF", n, err)
	}

	const headerSize = 3 + 16
	tests := []struct {
		name       string
		stream     func(f [][]byte) []byte
		wantFrames int
		wantErr    error
	}{
		{"size byte changed", func(f [][]byte) []byte { return join(flip(f[0], 2), f[1]) }, 0, errBadHeader},
		{"header tag changed", func(f [][]byte) []byte { return join(flip(f[0], headerSize-1), f[1]) }, 0, errBadHeader},
		{"data changed", func(f [][]byte) []byte { return join(flip(f[0], headerSize), f[1]) }, 0, errBadFrame},
		{"data tag changed", func(f [][]byte) []byte { return join(flip(f[0], len(f[0])-1), f[1]) }, 0, errBadFrame},
		{"second frame changed", func(f [][]byte) []byte { return join(f[0], flip(f[1], headerSize+1), f[2]) }, 1, errBadFrame},
		{"frame repeated", func(f [][]byte) []byte { return join(f[0], f[0]) }, 1, errBadHeader},
		{"frames swapped", func(f [][]byte) []byte { return join(f[1], f[0]) }, 0, errBadHeader},
		{"frame dropped", func(f [][]byte) []byte { return join(f[0], f[2]) }, 1, errBadHeader},
		{"data of another frame", func(f [][]byte) []byte { return join(f[0][:headerSize], f[1][headerSize:]) }, 0, errBadFrame},
		{"stream cut inside a frame", func(f [][]byte) []byte { return join(f[0], f[1][:len(f[1])-1]) }, 1, io.ErrUnexpectedEOF},
		{"stream cut inside a header", func(f [][]byte) []byte { return join(f[0], f[1][:headerSize-1]) }, 1, io.ErrUnexpectedEOF},
	}
	for _, test := range tests {
		a, b := frameConns(t)
		n, err := readAll(b, test.stream(writeFrames(a)))
		// A cut stream ends in EOF or in an unexpected EOF, depending on how
		// much of it the read buffer had already taken in.
		cut := test.wantErr == io.ErrUnexpectedEOF && err == io.EOF
		if n != test.wantFrames || !(errors.Is(err, test.wantErr) || cut) {
			t.Errorf("%s: read %d frames, error %v; want %d frames and error %v", test.name, n, err, test.wantFrames, test.wantErr)
		}
	}

	// A frame can't be sent back to the side that wrote it: each direction has
	// its own key.
	a, _ = frameConns(t)
	if n, err := readAll(a, writeFrames(a)[0]); n != 0 || err != errBadHeader {
		t.Errorf("reflected frame: read %d frames, error %v; want 0 frames and %v", n, err, errBadHeader)
	}
}

func TestInitWithSecrets(t *testing.T) {
	for _, n := range []int{0, 16, 31, 33} {
		c := NewConn(nil, nil)
		if err := c.InitWithSecrets(Secrets{EgressKey: make([]byte, n), IngressKey: make([]byte, 32)}); err == nil {
			t.Errorf("egress key of %d bytes accepted", n)
		}
		c = NewConn(nil, nil)
		if err := c.InitWithSecrets(Secrets{EgressKey: make([]byte, 32), IngressKey: make([]byte, n)}); err == nil {
			t.Errorf("ingress key of %d bytes accepted", n)
		}
	}
}

func TestTranscriptHash(t *testing.T) {
	base := transcriptHash("label", []byte("ab"), []byte("cd"))
	if len(base) != 64 {
		t.Fatalf("transcript hash has %d bytes, want 64", len(base))
	}
	others := map[string][]byte{
		"byte moved between parts":     transcriptHash("label", []byte("a"), []byte("bcd")),
		"parts joined":                 transcriptHash("label", []byte("abcd")),
		"byte moved out of the label":  transcriptHash("labe", []byte("lab"), []byte("cd")),
		"other label":                  transcriptHash("labeL", []byte("ab"), []byte("cd")),
		"empty part added":             transcriptHash("label", []byte("ab"), []byte("cd"), nil),
		"empty part in front":          transcriptHash("label", nil, []byte("ab"), []byte("cd")),
		"parts in the opposite order":  transcriptHash("label", []byte("cd"), []byte("ab")),
		"label and no parts":           transcriptHash("label"),
		"label taken from first part":  transcriptHash("", []byte("label"), []byte("ab"), []byte("cd")),
		"length bytes spelled as data": transcriptHash("label", []byte("ab\x00\x00\x00\x02cd")),
	}
	for name, h := range others {
		if bytes.Equal(h, base) {
			t.Errorf("%s: same hash", name)
		}
	}
	if !bytes.Equal(base, transcriptHash("label", []byte("ab"), []byte("cd"))) {
		t.Error("the same input gave two hashes")
	}
}

// countingConn counts the writes made to a connection.
type countingConn struct {
	net.Conn
	mu     sync.Mutex
	writes int
}

func (c *countingConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	c.writes++
	c.mu.Unlock()
	return c.Conn.Write(b)
}

// TestHandshakeWrongIdentity checks that the initiator refuses a node other than the
// one it dialed, and that it does so before revealing its own identity.
func TestHandshakeWrongIdentity(t *testing.T) {
	conn1, conn2 := net.Pipe()
	counter := &countingConn{Conn: conn1}
	initiator := NewConn(counter, idOf(keyC)) // dials C
	recipient := NewConn(conn2, nil)          // but B answers

	done := make(chan error, 1)
	go func() {
		_, err := recipient.Handshake(keyB)
		done <- err
	}()
	if _, err := initiator.Handshake(keyA); err != ErrUnexpectedIdentity {
		t.Fatalf("initiator: error %v, want %v", err, ErrUnexpectedIdentity)
	}
	initiator.Close()
	if err := <-done; err == nil {
		t.Fatal("recipient completed the handshake")
	}
	// The hello message is all the initiator sent.
	if counter.writes != 1 {
		t.Fatalf("initiator wrote %d messages, want 1", counter.writes)
	}
}

// TestHandshakeManInTheMiddle plays a party between initiator and recipient that makes
// a key agreement of its own with each of them and passes on the recipient's identity.
// The recipient signed the handshake it took part in, not the one the initiator sees,
// so the initiator must refuse.
func TestHandshakeManInTheMiddle(t *testing.T) {
	iConn, miConn := net.Pipe() // initiator <-> middle
	mrConn, rConn := net.Pipe() // middle <-> recipient
	defer iConn.Close()
	defer miConn.Close()
	defer mrConn.Close()
	defer rConn.Close()

	go NewConn(rConn, nil).Handshake(keyB)

	middleErr := make(chan error, 1)
	go func() {
		middleErr <- func() error {
			// Towards the initiator, act as the recipient: answer its key agreement.
			var hi handshakeState
			hello := new(helloMsg)
			helloPacketI, err := hi.readMsg(hello, miConn)
			if err != nil {
				return err
			}
			ek, err := mlkem1024.NewEncapsulationKey(hello.KEMKey)
			if err != nil {
				return err
			}
			secretI, ciphertext, err := ek.Encapsulate()
			if err != nil {
				return err
			}

			// Towards the recipient, act as the initiator with a key of its own.
			var hr handshakeState
			kemKey, err := mlkem1024.GenerateKey()
			if err != nil {
				return err
			}
			helloM := &helloMsg{Version: handshakeVersion, Nonce: hello.Nonce, KEMKey: kemKey.EncapsulationKey().Bytes()}
			helloPacketM, err := hr.appendMsg(helloM)
			if err != nil {
				return err
			}
			if _, err := mrConn.Write(hr.wbuf.data); err != nil {
				return err
			}
			ackR := new(ackMsg)
			ackPacketR, err := hr.readMsg(ackR, mrConn)
			if err != nil {
				return err
			}
			secretR, err := kemKey.Decapsulate(ackR.Ciphertext)
			if err != nil {
				return err
			}
			recipientKeyR, _, err := handshakeKeys(secretR, helloPacketM, ackPacketR)
			if err != nil {
				return err
			}
			// The middle shares a secret with the recipient, so it can open the
			// recipient's identity message.
			_, remote, remoteSig, err := hr.readSealed(recipientKeyR, mrConn)
			if err != nil {
				return err
			}

			// Pass the recipient's key and signature on to the initiator, sealed
			// under the secret the middle shares with the initiator.
			ackM := &ackMsg{Version: handshakeVersion, Nonce: ackR.Nonce, Ciphertext: ciphertext}
			ackPacketM, err := hi.appendMsg(ackM)
			if err != nil {
				return err
			}
			recipientKeyI, _, err := handshakeKeys(secretI, helloPacketI, ackPacketM)
			if err != nil {
				return err
			}
			if _, err := hi.appendSealed(recipientKeyI, &identityMsg{PublicKey: remote.Bytes(), Signature: remoteSig}); err != nil {
				return err
			}
			_, err = miConn.Write(hi.wbuf.data)
			return err
		}()
	}()

	_, err := NewConn(iConn, idOf(keyB)).Handshake(keyA)
	if err != errBadSignature {
		t.Fatalf("initiator: error %v, want %v", err, errBadSignature)
	}
	if err := <-middleErr; err != nil {
		t.Fatalf("the party in the middle failed before the initiator could refuse: %v", err)
	}
}

// TestHandshakeModifiedInTransit checks that changing any handshake message on the way
// makes the handshake fail on both sides.
func TestHandshakeModifiedInTransit(t *testing.T) {
	tests := []struct {
		name string
		// The index of the packet to modify, counted over both directions in
		// the order they are sent: 0 hello, 1 ack, 2 recipient identity,
		// 3 initiator identity.
		packet int
		offset int // offset of the byte to change, negative: from the end
	}{
		{"nonce in hello", 0, 10},
		{"ML-KEM key in hello", 0, 100},
		{"nonce in ack", 1, 10},
		{"ciphertext in ack", 1, 100},
		{"recipient identity", 2, 100},
		{"tag of recipient identity", 2, -1},
		{"initiator identity", 3, 100},
		{"tag of initiator identity", 3, -1},
	}
	for _, test := range tests {
		iConn, miConn := net.Pipe()
		mrConn, rConn := net.Pipe()

		// relay copies whole handshake packets and modifies the chosen one.
		var mu sync.Mutex
		relay := func(dst, src net.Conn, indexes ...int) {
			defer dst.Close()
			for _, index := range indexes {
				var prefix [2]byte
				if _, err := io.ReadFull(src, prefix[:]); err != nil {
					return
				}
				packet := make([]byte, 2+int(binary.BigEndian.Uint16(prefix[:])))
				copy(packet, prefix[:])
				if _, err := io.ReadFull(src, packet[2:]); err != nil {
					return
				}
				mu.Lock()
				if index == test.packet {
					pos := test.offset
					if pos < 0 {
						pos += len(packet)
					}
					packet[pos] ^= 0x01
				}
				mu.Unlock()
				if _, err := dst.Write(packet); err != nil {
					return
				}
			}
			io.Copy(dst, src)
		}
		go relay(mrConn, miConn, 0, 3) // initiator -> recipient: hello, identity
		go relay(miConn, mrConn, 1, 2) // recipient -> initiator: ack, identity

		recipientErr := make(chan error, 1)
		go func() {
			_, err := NewConn(rConn, nil).Handshake(keyB)
			rConn.Close()
			recipientErr <- err
		}()
		// The initiator's handshake ends when it has sent its identity, so a
		// change to that last message is only seen by the recipient.
		_, err := NewConn(iConn, idOf(keyB)).Handshake(keyA)
		if test.packet < 3 && err == nil {
			t.Errorf("%s: initiator completed the handshake", test.name)
		}
		iConn.Close()
		if err := <-recipientErr; err == nil {
			t.Errorf("%s: recipient completed the handshake", test.name)
		}
	}
}

// initiatorOpts changes what manualInitiator does, for tests of what a recipient
// accepts.
type initiatorOpts struct {
	version   uint
	extra     []rlp.RawValue      // additional fields in each message
	kemKey    []byte              // sent in place of a real ML-KEM key
	claimKey  *nodekey.PublicKey  // public key sent in place of the signer's
	signKey   *nodekey.PrivateKey // signs in place of the initiator's key
	label     string              // transcript label in place of the initiator's
	domain    string              // signature domain in place of the initiator's
	omitPeer  bool                // leave the recipient's key out of the signed transcript
	sealOther bool                // seal the identity with the recipient's key
}

// manualInitiator is the initiator side of the handshake, written out so that single
// steps can be done wrongly.
func manualInitiator(conn io.ReadWriter, prv *nodekey.PrivateKey, o initiatorOpts) (Secrets, error) {
	var h handshakeState
	kemKey, err := mlkem1024.GenerateKey()
	if err != nil {
		return Secrets{}, err
	}
	hello := &helloMsg{Version: o.version, KEMKey: kemKey.EncapsulationKey().Bytes(), Rest: o.extra}
	if o.kemKey != nil {
		hello.KEMKey = o.kemKey
	}
	crand.Read(hello.Nonce[:])
	helloPacket, err := h.appendMsg(hello)
	if err != nil {
		return Secrets{}, err
	}
	if _, err := conn.Write(h.wbuf.data); err != nil {
		return Secrets{}, err
	}

	ack := new(ackMsg)
	ackPacket, err := h.readMsg(ack, conn)
	if err != nil {
		return Secrets{}, err
	}
	secret, err := kemKey.Decapsulate(ack.Ciphertext)
	if err != nil {
		return Secrets{}, err
	}
	recipientKey, initiatorKey, err := handshakeKeys(secret, helloPacket, ackPacket)
	if err != nil {
		return Secrets{}, err
	}
	identityPacket, remote, _, err := h.readSealed(recipientKey, conn)
	if err != nil {
		return Secrets{}, err
	}

	signer, label, domain := prv, labelInitiator, sigDomainInitiator
	if o.signKey != nil {
		signer = o.signKey
	}
	if o.label != "" {
		label = o.label
	}
	if o.domain != "" {
		domain = o.domain
	}
	pubkey := prv.Public().Bytes()
	if o.claimKey != nil {
		pubkey = o.claimKey.Bytes()
	}
	parts := [][]byte{helloPacket, ackPacket, identityPacket, remote.Bytes(), pubkey}
	if o.omitPeer {
		parts = [][]byte{helloPacket, ackPacket, identityPacket, pubkey}
	}
	sig, err := signer.Sign(domain, transcriptHash(label, parts...))
	if err != nil {
		return Secrets{}, err
	}
	sealKey := initiatorKey
	if o.sealOther {
		sealKey = recipientKey
	}
	h.wbuf.reset()
	confirmPacket, err := h.appendSealed(sealKey, &identityMsg{PublicKey: pubkey, Signature: sig, Rest: o.extra})
	if err != nil {
		return Secrets{}, err
	}
	if _, err := conn.Write(h.wbuf.data); err != nil {
		return Secrets{}, err
	}
	recipientKey, initiatorKey, err = sessionKeys(secret, helloPacket, ackPacket, identityPacket, confirmPacket)
	if err != nil {
		return Secrets{}, err
	}
	return Secrets{EgressKey: initiatorKey, IngressKey: recipientKey, remote: remote}, nil
}

// TestRecipientChecks runs a recipient against initiators that do one step of the
// handshake wrongly.
func TestRecipientChecks(t *testing.T) {
	weakKey := make([]byte, nodekey.KEMPublicKeySize)
	for i := range weakKey {
		weakKey[i] = 0xff // coefficients above the modulus
	}
	tests := []struct {
		name    string
		opts    initiatorOpts
		wantErr string // empty: the handshake must succeed
	}{
		{name: "correct handshake", opts: initiatorOpts{version: handshakeVersion}},
		{
			name: "later version with additional fields",
			opts: initiatorOpts{version: handshakeVersion + 1, extra: []rlp.RawValue{{0x01}, {0xc2, 0x04, 0x05}}},
		},
		{name: "version 4", opts: initiatorOpts{version: 4}, wantErr: errVersion.Error()},
		{name: "version 0", opts: initiatorOpts{version: 0}, wantErr: errVersion.Error()},
		{
			name:    "short ML-KEM key",
			opts:    initiatorOpts{version: handshakeVersion, kemKey: make([]byte, nodekey.KEMPublicKeySize-1)},
			wantErr: "invalid ML-KEM key",
		},
		{
			name:    "ML-KEM key with coefficients out of range",
			opts:    initiatorOpts{version: handshakeVersion, kemKey: weakKey},
			wantErr: "invalid ML-KEM key",
		},
		{
			name:    "signature by another key than the one presented",
			opts:    initiatorOpts{version: handshakeVersion, signKey: keyC},
			wantErr: errBadSignature.Error(),
		},
		{
			name:    "public key of another node presented",
			opts:    initiatorOpts{version: handshakeVersion, claimKey: keyC.Public()},
			wantErr: errBadSignature.Error(),
		},
		{
			name:    "signature under the recipient's domain",
			opts:    initiatorOpts{version: handshakeVersion, domain: sigDomainRecipient},
			wantErr: errBadSignature.Error(),
		},
		{
			name:    "transcript under the recipient's label",
			opts:    initiatorOpts{version: handshakeVersion, label: labelRecipient},
			wantErr: errBadSignature.Error(),
		},
		{
			name:    "transcript without the recipient's key",
			opts:    initiatorOpts{version: handshakeVersion, omitPeer: true},
			wantErr: errBadSignature.Error(),
		},
		{
			name:    "identity sealed with the recipient's key",
			opts:    initiatorOpts{version: handshakeVersion, sealOther: true},
			wantErr: errBadIdentity.Error(),
		},
	}
	for _, test := range tests {
		conn1, conn2 := net.Pipe()
		recipient := NewConn(conn2, nil)
		type result struct {
			pub *nodekey.PublicKey
			err error
		}
		done := make(chan result, 1)
		go func() {
			pub, err := recipient.Handshake(keyB)
			if err != nil {
				conn2.Close()
			}
			done <- result{pub, err}
		}()
		sec, err := manualInitiator(conn1, keyA, test.opts)
		if err != nil {
			conn1.Close()
		}
		res := <-done

		switch {
		case test.wantErr == "":
			if err != nil || res.err != nil {
				t.Errorf("%s: handshake failed: initiator %v, recipient %v", test.name, err, res.err)
				break
			}
			if !res.pub.Equal(keyA.Public()) {
				t.Errorf("%s: recipient sees the wrong identity", test.name)
			}
			// Both sides must have arrived at the same keys.
			initiator := NewConn(conn1, nil)
			if err := initiator.InitWithSecrets(sec); err != nil {
				t.Fatal(err)
			}
			checkMsgReadWrite(t, recipient, initiator, 7, []byte("to recipient"))
			checkMsgReadWrite(t, initiator, recipient, 7, []byte("to initiator"))
		case res.err == nil:
			t.Errorf("%s: recipient completed the handshake", test.name)
		case !strings.Contains(res.err.Error(), test.wantErr):
			t.Errorf("%s: recipient error %q, want %q", test.name, res.err, test.wantErr)
		}
		conn1.Close()
		conn2.Close()
	}
}

// recipientOpts changes what manualRecipient does, for tests of what an initiator
// accepts.
type recipientOpts struct {
	version    uint
	ciphertext []byte              // sent in place of the real ciphertext
	claimKey   *nodekey.PublicKey  // public key sent in place of the signer's
	signKey    *nodekey.PrivateKey // signs in place of the recipient's key
	label      string              // transcript label in place of the recipient's
	domain     string              // signature domain in place of the recipient's
	sealOther  bool                // seal the identity with the initiator's key
}

// manualRecipient is the recipient side of the handshake up to its identity message,
// written out so that single steps can be done wrongly.
func manualRecipient(conn io.ReadWriter, prv *nodekey.PrivateKey, o recipientOpts) error {
	var h handshakeState
	hello := new(helloMsg)
	helloPacket, err := h.readMsg(hello, conn)
	if err != nil {
		return err
	}
	ek, err := mlkem1024.NewEncapsulationKey(hello.KEMKey)
	if err != nil {
		return err
	}
	secret, ciphertext, err := ek.Encapsulate()
	if err != nil {
		return err
	}
	ack := &ackMsg{Version: o.version, Ciphertext: ciphertext}
	if o.ciphertext != nil {
		ack.Ciphertext = o.ciphertext
	}
	crand.Read(ack.Nonce[:])
	ackPacket, err := h.appendMsg(ack)
	if err != nil {
		return err
	}
	recipientKey, initiatorKey, err := handshakeKeys(secret, helloPacket, ackPacket)
	if err != nil {
		return err
	}

	signer, label, domain := prv, labelRecipient, sigDomainRecipient
	if o.signKey != nil {
		signer = o.signKey
	}
	if o.label != "" {
		label = o.label
	}
	if o.domain != "" {
		domain = o.domain
	}
	pubkey := prv.Public().Bytes()
	if o.claimKey != nil {
		pubkey = o.claimKey.Bytes()
	}
	sig, err := signer.Sign(domain, transcriptHash(label, helloPacket, ackPacket, pubkey))
	if err != nil {
		return err
	}
	sealKey := recipientKey
	if o.sealOther {
		sealKey = initiatorKey
	}
	if _, err := h.appendSealed(sealKey, &identityMsg{PublicKey: pubkey, Signature: sig}); err != nil {
		return err
	}
	_, err = conn.Write(h.wbuf.data)
	return err
}

// TestInitiatorChecks runs an initiator that dials node B against recipients that do
// one step of the handshake wrongly. In each case the initiator must stop before it
// sends its own identity.
func TestInitiatorChecks(t *testing.T) {
	tests := []struct {
		name    string
		key     *nodekey.PrivateKey // the key the recipient holds
		opts    recipientOpts
		wantErr error
	}{
		{"version 4", keyB, recipientOpts{version: 4}, errVersion},
		{
			"short ciphertext", keyB,
			recipientOpts{version: handshakeVersion, ciphertext: make([]byte, nodekey.KEMCiphertextSize-1)},
			errNoDecapsulation,
		},
		{
			// ML-KEM answers a wrong ciphertext with a secret nobody else has.
			"ciphertext of another exchange", keyB,
			recipientOpts{version: handshakeVersion, ciphertext: make([]byte, nodekey.KEMCiphertextSize)},
			errBadIdentity,
		},
		{"another node answers", keyC, recipientOpts{version: handshakeVersion}, ErrUnexpectedIdentity},
		{
			// Somebody who knows the public key of the dialed node, which is
			// no secret, but not its private key.
			"public key of the dialed node presented by another node", keyC,
			recipientOpts{version: handshakeVersion, claimKey: keyB.Public()},
			errBadSignature,
		},
		{
			"signature under the initiator's domain", keyB,
			recipientOpts{version: handshakeVersion, domain: sigDomainInitiator},
			errBadSignature,
		},
		{
			"transcript under the initiator's label", keyB,
			recipientOpts{version: handshakeVersion, label: labelInitiator},
			errBadSignature,
		},
		{
			"identity sealed with the initiator's key", keyB,
			recipientOpts{version: handshakeVersion, sealOther: true},
			errBadIdentity,
		},
	}
	for _, test := range tests {
		conn1, conn2 := net.Pipe()
		counter := &countingConn{Conn: conn1}
		go func() {
			// The initiator may stop reading after the ack, which fails the
			// recipient's write of ack and identity.
			if err := manualRecipient(conn2, test.key, test.opts); err != nil && err != io.ErrClosedPipe {
				t.Errorf("%s: recipient: %v", test.name, err)
				conn2.Close()
				return
			}
			io.Copy(io.Discard, conn2)
		}()
		_, err := NewConn(counter, idOf(keyB)).Handshake(keyA)
		if err != test.wantErr {
			t.Errorf("%s: initiator error %v, want %v", test.name, err, test.wantErr)
		}
		if counter.writes != 1 {
			t.Errorf("%s: initiator wrote %d messages, want only the hello message", test.name, counter.writes)
		}
		conn1.Close()
		conn2.Close()
	}
}

// TestHandshakeMessageSizeLimit tests that a handshake message which is larger
// than the size limit is rejected based on its size prefix alone, without
// reading the message itself.
func TestHandshakeMessageSizeLimit(t *testing.T) {
	const maxSize = maxHandshakeMsgSize

	tests := []struct {
		size   uint16 // size announced by the prefix
		unread int    // number of bytes expected to be left unread
	}{
		{maxSize, 0},
		{maxSize + 1, maxSize + 1},
		{0xffff, 0xffff},
	}
	for _, tt := range tests {
		packet := make([]byte, 2+int(tt.size))
		binary.BigEndian.PutUint16(packet, tt.size)
		r := bytes.NewReader(packet)

		// The message is not valid, so reading it fails either way. Hand out a
		// single byte per read to keep the read buffer from taking more than
		// what was asked for.
		var h handshakeState
		if _, err := h.readMsg(new(helloMsg), iotest.OneByteReader(r)); err == nil {
			t.Errorf("size %d: expected error, got nil", tt.size)
		}
		if have := r.Len(); have != tt.unread {
			t.Errorf("size %d: unread bytes mismatch: have %d, want %d", tt.size, have, tt.unread)
		}
	}

	// The messages of this version fit the limit, also with a signature of the
	// maximum length.
	var h handshakeState
	identity := &identityMsg{PublicKey: make([]byte, nodekey.PublicKeySize), Signature: make([]byte, nodekey.MaxSignatureSize)}
	if _, err := h.appendSealed(make([]byte, keyLen), identity); err != nil {
		t.Errorf("identity message with a maximum-length signature: %v", err)
	}
	h.wbuf.reset()
	hello := &helloMsg{Version: handshakeVersion, KEMKey: make([]byte, nodekey.KEMPublicKeySize)}
	if _, err := h.appendMsg(hello); err != nil {
		t.Errorf("hello message: %v", err)
	}
}

func BenchmarkHandshake(b *testing.B) {
	for b.Loop() {
		conn1, conn2 := net.Pipe()
		done := make(chan error, 1)
		go func() {
			_, err := NewConn(conn2, nil).Handshake(keyB)
			done <- err
		}()
		if _, err := NewConn(conn1, idOf(keyB)).Handshake(keyA); err != nil {
			b.Fatal(err)
		}
		if err := <-done; err != nil {
			b.Fatal(err)
		}
		conn1.Close()
		conn2.Close()
	}
}

func BenchmarkThroughput(b *testing.B) {
	pipe1, pipe2, err := pipes.TCPPipe()
	if err != nil {
		b.Fatal(err)
	}

	var (
		conn1, conn2  = NewConn(pipe1, nil), NewConn(pipe2, idOf(keyA))
		handshakeDone = make(chan error, 1)
		msgdata       = make([]byte, 1024)
		rand          = rand.New(rand.NewSource(1337))
	)
	rand.Read(msgdata)

	// Server side.
	go func() {
		defer conn1.Close()
		// Perform handshake.
		_, err := conn1.Handshake(keyA)
		handshakeDone <- err
		if err != nil {
			return
		}
		conn1.SetSnappy(true)
		// Keep sending messages until connection closed.
		for {
			if _, err := conn1.Write(0, msgdata); err != nil {
				return
			}
		}
	}()

	// Set up client side.
	defer conn2.Close()
	if _, err := conn2.Handshake(keyB); err != nil {
		b.Fatal("client handshake error:", err)
	}
	conn2.SetSnappy(true)
	if err := <-handshakeDone; err != nil {
		b.Fatal("server handshake error:", err)
	}

	// Read N messages.
	b.SetBytes(int64(len(msgdata)))
	b.ReportAllocs()
	for b.Loop() {
		_, _, _, err := conn2.Read()
		if err != nil {
			b.Fatal("read error:", err)
		}
	}
}

func unhex(str string) []byte {
	r := strings.NewReplacer("\t", "", " ", "", "\n", "")
	b, err := hex.DecodeString(r.Replace(str))
	if err != nil {
		panic(fmt.Sprintf("invalid hex string: %q", str))
	}
	return b
}
