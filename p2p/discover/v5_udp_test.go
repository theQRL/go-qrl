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

package discover

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math/rand"
	"net"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/theQRL/go-qrl/common/mclock"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/internal/testlog"
	"github.com/theQRL/go-qrl/log"
	"github.com/theQRL/go-qrl/p2p/discover/v5wire"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
	"github.com/theQRL/go-qrl/rlp"
)

// Real sockets, real crypto: this test checks end-to-end connectivity for UDPv5.
//
// The bootstrap node is configured by ID and endpoint, like a node URL gives it. All
// records are obtained from the nodes themselves.
func TestUDPv5_lookupE2E(t *testing.T) {
	t.Parallel()

	const N = 5
	var nodes []*UDPv5
	for range N {
		// The nodes hand out all nodes they know. The default is to hand out
		// nodes after their liveness was checked, which takes a while.
		cfg := Config{NoFindnodeLivenessCheck: true}
		if len(nodes) > 0 {
			bn := nodes[0].Self()
			cfg.Bootnodes = []*qnode.Node{qnode.NewUnsigned(bn.ID(), bn.IP(), bn.TCP(), bn.UDP())}
		}
		node := startLocalhostV5(t, cfg)
		nodes = append(nodes, node)
		defer node.Close()
	}
	last := nodes[N-1]
	target := nodes[rand.Intn(N-2)].Self()

	// It is expected that all other nodes can be found.
	var expectedResult []*qnode.Node
	for _, n := range nodes[:N-1] {
		expectedResult = append(expectedResult, n.Self())
	}
	slices.SortFunc(expectedResult, func(a, b *qnode.Node) int {
		return qnode.DistCmp(target.ID(), a.ID(), b.ID())
	})

	// Do the lookup. The other nodes register with the bootstrap node when they
	// start, which is not finished when ListenV5 returns.
	var results []*qnode.Node
	for range 50 {
		results = last.Lookup(target.ID())
		if len(results) == len(expectedResult) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if len(results) != len(expectedResult) {
		t.Fatalf("lookup returned %d nodes, want %d", len(results), len(expectedResult))
	}
	if err := checkNodesEqual(results, expectedResult); err != nil {
		t.Fatalf("lookup returned wrong results: %v", err)
	}
	// The results carry the records of the nodes.
	for i, n := range results {
		if !n.HasRecord() {
			t.Fatalf("result %d has no record", i)
		}
		if _, err := qnode.New(qnode.ValidSchemes, n.Record()); err != nil {
			t.Fatalf("result %d has an invalid record: %v", i, err)
		}
		if n.Seq() != expectedResult[i].Seq() || !n.Pubkey().Equal(expectedResult[i].Pubkey()) {
			t.Fatalf("result %d has the wrong record", i)
		}
	}
}

// Real sockets, real crypto: this test checks that the record of a node which is known
// by ID and endpoint can be requested, and that calls to such a node work.
func TestUDPv5_requestRecordE2E(t *testing.T) {
	t.Parallel()

	nodeA := startLocalhostV5(t, Config{})
	defer nodeA.Close()
	nodeB := startLocalhostV5(t, Config{})
	defer nodeB.Close()
	nodeB.LocalNode().Set(qnr.WithEntry("test", "value"))

	selfB := nodeB.Self()
	unsignedB := qnode.NewUnsigned(selfB.ID(), selfB.IP(), selfB.TCP(), selfB.UDP())

	// A call to a node without record requests the record in the handshake.
	if _, err := nodeA.ping(unsignedB); err != nil {
		t.Fatalf("ping to node without record failed: %v", err)
	}
	if known := nodeA.getNode(selfB.ID()); known == nil || known.Seq() != selfB.Seq() {
		t.Fatalf("record of B not known to A after handshake: %v", known)
	}
	// B has received the record of A in the handshake.
	if known := nodeB.getNode(nodeA.Self().ID()); known == nil || known.Seq() != nodeA.Self().Seq() {
		t.Fatalf("record of A not known to B after handshake: %v", known)
	}

	// The record is requested again when it is asked for, and the new version is
	// returned. There is a session between the nodes now.
	nodeB.LocalNode().Set(qnr.WithEntry("test", "value2"))
	selfB = nodeB.Self()
	got, err := nodeA.RequestQNR(unsignedB)
	if err != nil {
		t.Fatalf("RequestQNR failed: %v", err)
	}
	if got.Seq() != selfB.Seq() || got.ID() != selfB.ID() {
		t.Fatalf("RequestQNR returned record with seq %d, want %d", got.Seq(), selfB.Seq())
	}
	var value string
	if err := got.Load(qnr.WithEntry("test", &value)); err != nil || value != "value2" {
		t.Fatalf("wrong entry in returned record: %q, %v", value, err)
	}
	if _, err := qnode.New(qnode.ValidSchemes, got.Record()); err != nil {
		t.Fatalf("RequestQNR returned an invalid record: %v", err)
	}
	// The session works in both directions afterwards.
	if _, err := nodeA.ping(got); err != nil {
		t.Fatalf("ping from A to B after RequestQNR failed: %v", err)
	}
	if _, err := nodeB.ping(nodeA.Self()); err != nil {
		t.Fatalf("ping from B to A failed: %v", err)
	}

	// Resolve returns the current record as well.
	if resolved := nodeA.Resolve(unsignedB); resolved.Seq() != selfB.Seq() {
		t.Fatalf("Resolve returned record with seq %d, want %d", resolved.Seq(), selfB.Seq())
	}

	// A node which is not the node that is asked for doesn't answer: the request
	// names another node.
	other := qnode.NewUnsigned(qnode.ID{1, 2, 3}, selfB.IP(), selfB.TCP(), selfB.UDP())
	if _, err := nodeA.RequestQNR(other); err != errTimeout {
		t.Fatalf("RequestQNR for another ID at the endpoint of B: got error %v, want %v", err, errTimeout)
	}
}

// Real sockets, real crypto: a talk request to a node that is known by ID and endpoint.
func TestUDPv5_talkRequestToIDE2E(t *testing.T) {
	t.Parallel()

	nodeA := startLocalhostV5(t, Config{})
	defer nodeA.Close()
	nodeB := startLocalhostV5(t, Config{})
	defer nodeB.Close()
	nodeB.RegisterTalkHandler("test", func(id qnode.ID, addr *net.UDPAddr, message []byte) []byte {
		return append([]byte("re: "), message...)
	})

	selfB := nodeB.Self()
	addrB := &net.UDPAddr{IP: selfB.IP(), Port: selfB.UDP()}
	resp, err := nodeA.TalkRequestToID(selfB.ID(), addrB, "test", []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if string(resp) != "re: hello" {
		t.Fatalf("wrong talk response %q", resp)
	}

	// A message which does not fit into a datagram is not sent. Only the packets
	// of a handshake are sent in fragments.
	if _, err := nodeA.TalkRequestToID(selfB.ID(), addrB, "test", make([]byte, maxPacketSize)); err != errTimeout {
		t.Fatalf("talk request with a message of %d bytes: got error %v, want %v", maxPacketSize, err, errTimeout)
	}
	// The session is not affected.
	if _, err := nodeA.TalkRequestToID(selfB.ID(), addrB, "test", []byte("hello")); err != nil {
		t.Fatal(err)
	}
}

func startLocalhostV5(t *testing.T, cfg Config) *UDPv5 {
	cfg.PrivateKey = newkey()
	db, _ := qnode.OpenDB("")
	ln := qnode.NewLocalNode(db, cfg.PrivateKey)

	// Prefix logs with node ID.
	lprefix := fmt.Sprintf("(%s)", ln.ID().TerminalString())
	cfg.Log = testlog.Logger(t, log.LevelTrace).With("node-id", lprefix)

	// Listen.
	socket, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IP{127, 0, 0, 1}})
	if err != nil {
		t.Fatal(err)
	}
	realaddr := socket.LocalAddr().(*net.UDPAddr)
	ln.SetStaticIP(realaddr.IP)
	ln.SetFallbackUDP(realaddr.Port)
	udp, err := ListenV5(socket, ln, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return udp
}

// This test checks that incoming PING calls are handled correctly.
func TestUDPv5_pingHandling(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	test.packetIn(&v5wire.Ping{ReqID: []byte("foo")})
	test.waitPacketOut(func(p *v5wire.Pong, addr *net.UDPAddr, _ v5wire.Nonce) {
		if !bytes.Equal(p.ReqID, []byte("foo")) {
			t.Error("wrong request ID in response:", p.ReqID)
		}
		if p.QNRSeq != test.table.self().Seq() {
			t.Error("wrong QNR sequence number in response:", p.QNRSeq)
		}
	})
}

// This test checks that records received in a handshake are only added to the table
// if their endpoint passes the same checks as records in NODES responses.
func TestUDPv5_handshakeRecordChecks(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	codec := &handshakeCodec{testCodec: test.udp.codec.(*testCodec)}
	test.udp.codec = codec
	for _, tt := range []struct {
		addr    *net.UDPAddr
		wantAdd bool
	}{
		{&net.UDPAddr{IP: net.IP{203, 0, 113, 1}, Port: 30303}, false}, // special network
		{&net.UDPAddr{IP: net.IP{10, 0, 1, 99}, Port: 1000}, false},    // low port
		{test.remoteaddr, true},
	} {
		key := newkey()
		var r qnr.Record
		r.Set(qnr.IP(tt.addr.IP))
		r.Set(qnr.UDP(tt.addr.Port))
		if err := qnode.Sign(&r, key); err != nil {
			t.Fatal(err)
		}
		codec.node, _ = qnode.New(qnode.ValidSchemes, &r)

		test.packetInFrom(key, test.remoteaddr, &v5wire.Ping{ReqID: []byte("foo")})
		test.waitPacketOut(func(p *v5wire.Pong, addr *net.UDPAddr, _ v5wire.Nonce) {})
		if added := test.table.getNode(codec.node.ID()) != nil; added != tt.wantAdd {
			t.Errorf("record with endpoint %v: added = %v, want %v", tt.addr, added, tt.wantAdd)
		}
	}
}

// handshakeCodec reports node as the record of a completed handshake for every packet.
type handshakeCodec struct {
	*testCodec
	node *qnode.Node
}

func (c *handshakeCodec) Decode(input []byte, addr string) (qnode.ID, *qnode.Node, v5wire.Packet, error) {
	id, _, p, err := c.testCodec.Decode(input, addr)
	return id, c.node, p, err
}

// This test checks that incoming 'unknown' packets trigger the handshake.
func TestUDPv5_unknownPacket(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	nonce := v5wire.Nonce{1, 2, 3}
	check := func(p *v5wire.Whoareyou, wantSeq uint64) {
		t.Helper()
		if p.Nonce != nonce {
			t.Error("wrong nonce in WHOAREYOU:", p.Nonce, nonce)
		}
		if p.IDNonce == ([32]byte{}) {
			t.Error("all zero ID nonce")
		}
		if p.RecordSeq != wantSeq {
			t.Errorf("wrong record seq %d in WHOAREYOU, want %d", p.RecordSeq, wantSeq)
		}
	}

	// Unknown packet from unknown node.
	test.packetIn(&v5wire.Unknown{Nonce: nonce})
	test.waitPacketOut(func(p *v5wire.Whoareyou, addr *net.UDPAddr, _ v5wire.Nonce) {
		check(p, 0)
	})
}

func TestUDPv5_unknownPacketKnownNode(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	nonce := v5wire.Nonce{1, 2, 3}
	check := func(p *v5wire.Whoareyou, wantSeq uint64) {
		t.Helper()
		if p.Nonce != nonce {
			t.Error("wrong nonce in WHOAREYOU:", p.Nonce, nonce)
		}
		if p.IDNonce == ([32]byte{}) {
			t.Error("all zero ID nonce")
		}
		if p.RecordSeq != wantSeq {
			t.Errorf("wrong record seq %d in WHOAREYOU, want %d", p.RecordSeq, wantSeq)
		}
	}

	// Make node known.
	n := test.getNode(test.remotekey, test.remoteaddr).Node()
	test.table.addSeenNode(wrapNode(n))

	test.packetIn(&v5wire.Unknown{Nonce: nonce})
	test.waitPacketOut(func(p *v5wire.Whoareyou, addr *net.UDPAddr, _ v5wire.Nonce) {
		check(p, n.Seq())
	})
}

// This test checks the challenge sent to a node which is in the table without record.
// The node is asked to send its record in the handshake.
func TestUDPv5_unknownPacketNodeWithoutRecord(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	n := test.getNode(test.remotekey, test.remoteaddr).Node()
	test.table.addSeenNode(wrapNode(qnode.NewUnsigned(n.ID(), n.IP(), n.TCP(), n.UDP())))

	nonce := v5wire.Nonce{1, 2, 3}
	test.packetIn(&v5wire.Unknown{Nonce: nonce})
	test.waitPacketOut(func(p *v5wire.Whoareyou, addr *net.UDPAddr, _ v5wire.Nonce) {
		if p.RecordSeq != 0 {
			t.Errorf("wrong record seq %d in WHOAREYOU, want 0", p.RecordSeq)
		}
		if p.Node != nil {
			t.Errorf("challenge has a node without record")
		}
	})
}

// This test checks that, when multiple 'unknown' packets are received during a handshake,
// the node sticks to the first handshake attempt.
func TestUDPv5_handshakeRepeatChallenge(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	nonce1 := v5wire.Nonce{1}
	nonce2 := v5wire.Nonce{2}
	nonce3 := v5wire.Nonce{3}
	var firstAuthTag *v5wire.Nonce
	check := func(p *v5wire.Whoareyou, authTag, wantNonce v5wire.Nonce) {
		t.Helper()
		if p.Nonce != wantNonce {
			t.Error("wrong nonce in WHOAREYOU:", p.Nonce, "want:", wantNonce)
		}
		if firstAuthTag == nil {
			firstAuthTag = &authTag
		} else if authTag != *firstAuthTag {
			t.Error("wrong auth tag in WHOAREYOU header:", authTag, "want:", *firstAuthTag)
		}
	}

	// Unknown packet from unknown node.
	test.packetIn(&v5wire.Unknown{Nonce: nonce1})
	test.waitPacketOut(func(p *v5wire.Whoareyou, addr *net.UDPAddr, authTag v5wire.Nonce) {
		check(p, authTag, nonce1)
	})

	// Second unknown packet. Here we expect the response to reference the
	// first unknown packet.
	test.packetIn(&v5wire.Unknown{Nonce: nonce2})
	test.waitPacketOut(func(p *v5wire.Whoareyou, addr *net.UDPAddr, authTag v5wire.Nonce) {
		check(p, authTag, nonce1)
	})
	// Third unknown packet. This should still return the first nonce.
	test.packetIn(&v5wire.Unknown{Nonce: nonce3})
	test.waitPacketOut(func(p *v5wire.Whoareyou, addr *net.UDPAddr, authTag v5wire.Nonce) {
		check(p, authTag, nonce1)
	})
}

// This test checks that incoming FINDNODE calls are handled correctly.
func TestUDPv5_findnodeHandling(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	// Create test nodes and insert them into the table.
	nodes509 := nodesAtDistance(test.table.self().ID(), 509, 16)
	nodes505 := nodesAtDistance(test.table.self().ID(), 505, 4)
	nodes504 := nodesAtDistance(test.table.self().ID(), 504, 10)
	fillTable(test.table, wrapNodes(nodes509), true)
	fillTable(test.table, wrapNodes(nodes505), true)
	fillTable(test.table, wrapNodes(nodes504), true)

	// Requesting with distance zero should return the node itself.
	test.packetIn(&v5wire.Findnode{ReqID: []byte{0}, Distances: []uint{0}})
	test.expectNodes([]byte{0}, 1, []*qnode.Node{test.udp.Self()})

	// Requesting with distance > 512 shouldn't crash.
	test.packetIn(&v5wire.Findnode{ReqID: []byte{1}, Distances: []uint{4234098}})
	test.expectNodes([]byte{1}, 1, nil)

	// Requesting with empty distance list shouldn't crash either.
	test.packetIn(&v5wire.Findnode{ReqID: []byte{2}, Distances: []uint{}})
	test.expectNodes([]byte{2}, 1, nil)

	// This request gets no nodes because the corresponding bucket is empty.
	test.packetIn(&v5wire.Findnode{ReqID: []byte{3}, Distances: []uint{510}})
	test.expectNodes([]byte{3}, 1, nil)

	// This request gets all the distance-509 nodes. A packet holds 12 of these
	// entries, so the 16 nodes come in two packets.
	test.packetIn(&v5wire.Findnode{ReqID: []byte{4}, Distances: []uint{509}})
	test.expectNodes([]byte{4}, 2, nodes509)

	// This request gets all the distance-505 nodes and some more at 504 because
	// the bucket at 505 is not full.
	test.packetIn(&v5wire.Findnode{ReqID: []byte{5}, Distances: []uint{505, 504}})
	var nodes []*qnode.Node
	nodes = append(nodes, nodes505...)
	nodes = append(nodes, nodes504[:10]...)
	test.expectNodes([]byte{5}, 2, nodes)
}

// This test checks that FINDNODE only returns table nodes which have passed a
// liveness check, unless the check is turned off.
func TestUDPv5_findnodeLivenessCheck(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	// Insert nodes at the same distance, only half of them verified live.
	nodes := nodesAtDistance(test.table.self().ID(), 509, 10)
	live, unverified := nodes[:5], nodes[5:]
	fillTable(test.table, wrapNodes(live), true)
	fillTable(test.table, wrapNodes(unverified), false)

	// By default, the unverified nodes are left out of the response.
	test.packetIn(&v5wire.Findnode{ReqID: []byte{0}, Distances: []uint{509}})
	test.expectNodes([]byte{0}, 1, live)

	// With the liveness check turned off, all nodes are returned.
	test.table.cfg.NoFindnodeLivenessCheck = true
	test.packetIn(&v5wire.Findnode{ReqID: []byte{1}, Distances: []uint{509}})
	test.expectNodes([]byte{1}, 1, nodes)
}

// This test checks that the NODES responses for a full result fit into datagrams.
func TestPackNodes(t *testing.T) {
	t.Parallel()

	// The largest entries: IPv6 addresses and sequence numbers of 8 bytes.
	var nodes []*qnode.Node
	for i := range findnodeResultLimit {
		var r qnr.Record
		r.Set(qnr.IP(net.ParseIP(fmt.Sprintf("2001:db8:85a3:8d3:1319:8a2e:370:%x", 0x7000+i))))
		r.Set(qnr.UDP(30303))
		r.Set(qnr.TCP(30304))
		r.SetSeq(1 << 62)
		nodes = append(nodes, qnode.SignNull(&r, qnode.ID{byte(i + 1)}))
	}
	reqid := []byte{1, 2, 3, 4, 5, 6, 7, 8}

	// The size of a message packet around the message: masking IV, static
	// header, source node ID, message type and authentication tag.
	const overhead = 16 + 23 + 32 + 1 + 16
	check := func(nodes []*qnode.Node, wantPackets int) {
		t.Helper()
		packets := packNodes(reqid, nodes)
		if len(packets) != wantPackets {
			t.Errorf("%d nodes: got %d packets, want %d", len(nodes), len(packets), wantPackets)
		}
		total := 0
		for _, p := range packets {
			if int(p.RespCount) != len(packets) {
				t.Errorf("wrong response count %d in packet, want %d", p.RespCount, len(packets))
			}
			enc, err := rlp.EncodeToBytes(p)
			if err != nil {
				t.Fatal(err)
			}
			if len(enc)+overhead > maxPacketSize {
				t.Errorf("NODES packet with %d nodes has %d bytes", len(p.Nodes), len(enc)+overhead)
			}
			for i, e := range p.Nodes {
				n := nodes[total+i]
				if e.ID != n.ID() || !e.IP.Equal(n.IP()) || e.UDP != 30303 || e.TCP != 30304 || e.Seq != 1<<62 {
					t.Errorf("wrong entry for node %d: %+v", total+i, e)
				}
			}
			total += len(p.Nodes)
		}
		if total != len(nodes) {
			t.Errorf("packets contain %d nodes, want %d", total, len(nodes))
		}
	}
	check(nodes, 2)
	check(nodes[:8], 1)
	check(nodes[:1], 1)
	check(nil, 1)
	if len(packNodes(reqid, nodes)) > totalNodesResponseLimit {
		t.Error("full result needs more packets than a caller accepts")
	}
}

func (test *udpV5Test) expectNodes(wantReqID []byte, wantTotal uint8, wantNodes []*qnode.Node) {
	test.t.Helper()
	nodeSet := make(map[qnode.ID]*qnode.Node, len(wantNodes))
	for _, n := range wantNodes {
		nodeSet[n.ID()] = n
	}

	for {
		test.waitPacketOut(func(p *v5wire.Nodes, addr *net.UDPAddr, _ v5wire.Nonce) {
			if !bytes.Equal(p.ReqID, wantReqID) {
				test.t.Fatalf("wrong request ID %v in response, want %v", p.ReqID, wantReqID)
			}
			if p.RespCount != wantTotal {
				test.t.Fatalf("wrong total response count %d, want %d", p.RespCount, wantTotal)
			}
			for _, e := range p.Nodes {
				want := nodeSet[e.ID]
				if want == nil {
					test.t.Fatalf("unexpected node in response: %v", e.ID)
				}
				if !e.IP.Equal(want.IP()) || int(e.UDP) != want.UDP() || int(e.TCP) != want.TCP() || e.Seq != want.Seq() {
					test.t.Fatalf("wrong entry in response: %+v, want %v", e, want)
				}
				delete(nodeSet, e.ID)
			}
		})
		if len(nodeSet) == 0 {
			return
		}
	}
}

// This test checks that outgoing PING calls work.
func TestUDPv5_pingCall(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	remote := test.getNode(test.remotekey, test.remoteaddr).Node()
	done := make(chan error, 1)

	// This ping times out.
	go func() {
		_, err := test.udp.ping(remote)
		done <- err
	}()
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, _ v5wire.Nonce) {})
	if err := <-done; err != errTimeout {
		t.Fatalf("want errTimeout, got %q", err)
	}

	// This ping works.
	go func() {
		_, err := test.udp.ping(remote)
		done <- err
	}()
	if test.db.LastPongReceived(remote.ID(), remote.IP()).Unix() != 0 {
		t.Fatal("pong time is set before any pong was received")
	}
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, _ v5wire.Nonce) {
		test.packetInFrom(test.remotekey, test.remoteaddr, &v5wire.Pong{ReqID: p.ReqID})
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// The time of the pong is stored. Nodes are taken from the database to fill
	// the table at startup only if it is.
	if time.Since(test.db.LastPongReceived(remote.ID(), remote.IP())) > time.Minute {
		t.Fatal("pong time was not stored in the database")
	}

	// This ping gets a reply from the wrong endpoint.
	go func() {
		_, err := test.udp.ping(remote)
		done <- err
	}()
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, _ v5wire.Nonce) {
		wrongAddr := &net.UDPAddr{IP: net.IP{33, 44, 55, 22}, Port: 10101}
		test.packetInFrom(test.remotekey, wrongAddr, &v5wire.Pong{ReqID: p.ReqID})
	})
	if err := <-done; err != errTimeout {
		t.Fatalf("want errTimeout for reply from wrong IP, got %q", err)
	}
}

// This test checks that outgoing FINDNODE calls work and multiple NODES
// replies are aggregated.
func TestUDPv5_findnodeCall(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	// Launch the request:
	var (
		distances = []uint{230}
		remote    = test.getNode(test.remotekey, test.remoteaddr).Node()
		nodes     = nodesAtDistance(remote.ID(), int(distances[0]), 8)
		done      = make(chan error, 1)
		response  []*qnode.Node
	)
	// The records of two of the nodes are known. The response says that there is
	// a later record of the second one.
	nodes[1] = withSeq(nodes[1], 5)
	nodes[2] = withSeq(nodes[2], 5)
	test.udp.records.Add(nodes[1].ID(), nodes[1])
	test.udp.records.Add(nodes[2].ID(), nodes[2])
	entries := nodesToEntries(nodes)
	entries[2].Seq = 6

	go func() {
		var err error
		response, err = test.udp.findnode(remote, distances)
		done <- err
	}()

	// Serve the responses:
	test.waitPacketOut(func(p *v5wire.Findnode, addr *net.UDPAddr, _ v5wire.Nonce) {
		if !reflect.DeepEqual(p.Distances, distances) {
			t.Fatalf("wrong distances in request: %v", p.Distances)
		}
		test.packetIn(&v5wire.Nodes{
			ReqID:     p.ReqID,
			RespCount: 2,
			Nodes:     entries[:4],
		})
		test.packetIn(&v5wire.Nodes{
			ReqID:     p.ReqID,
			RespCount: 2,
			Nodes:     entries[4:],
		})
	})

	// Check results:
	if err := <-done; err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(response) != len(nodes) {
		t.Fatalf("got %d nodes in response, want %d", len(response), len(nodes))
	}
	for i, n := range response {
		if n.ID() != nodes[i].ID() || !n.IP().Equal(nodes[i].IP()) || n.UDP() != nodes[i].UDP() {
			t.Fatalf("wrong node %d in response: %v, want %v", i, n, nodes[i])
		}
		// The nodes are returned without record, except for the one whose
		// current record is known.
		if wantRecord := i == 1; n.HasRecord() != wantRecord {
			t.Fatalf("node %d: HasRecord() == %v, want %v", i, n.HasRecord(), wantRecord)
		}
	}
	if response[1].Seq() != 5 {
		t.Fatalf("node 1 has record with seq %d, want 5", response[1].Seq())
	}
}

// withSeq returns a copy of the null-scheme node n with the given sequence number.
func withSeq(n *qnode.Node, seq uint64) *qnode.Node {
	r := n.Record()
	r.SetSeq(seq)
	return qnode.SignNull(r, n.ID())
}

// This test covers invalid NODES responses for the FINDNODE call in a single table-driven test.
func TestUDPv5_findnodeCall_InvalidNodes(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	var (
		distance = 230
		remote   = test.getNode(test.remotekey, test.remoteaddr).Node()
	)
	valid := func(i int) *v5wire.NodeEntry {
		return &v5wire.NodeEntry{ID: idAtDistance(remote.ID(), distance), IP: intIP(i + 1), UDP: 30303, TCP: 30303}
	}
	for i, tt := range []struct {
		name    string
		entries func() []*v5wire.NodeEntry
		want    int // number of nodes expected in the result
	}{
		{
			name:    "valid node",
			entries: func() []*v5wire.NodeEntry { return []*v5wire.NodeEntry{valid(0)} },
			want:    1,
		},
		{
			name: "invalid ip (unspecified 0.0.0.0)",
			entries: func() []*v5wire.NodeEntry {
				e := valid(0)
				e.IP = net.IPv4zero.To4()
				return []*v5wire.NodeEntry{e}
			},
		},
		{
			name: "invalid ip (wrong length)",
			entries: func() []*v5wire.NodeEntry {
				e := valid(0)
				e.IP = net.IP{1, 2, 3}
				return []*v5wire.NodeEntry{e}
			},
		},
		{
			name: "no ip",
			entries: func() []*v5wire.NodeEntry {
				e := valid(0)
				e.IP = nil
				return []*v5wire.NodeEntry{e}
			},
		},
		{
			name: "invalid ip (LAN address from WAN host)",
			entries: func() []*v5wire.NodeEntry {
				e := valid(0)
				e.IP = net.IP{127, 0, 0, 1}
				return []*v5wire.NodeEntry{e}
			},
		},
		{
			name: "invalid udp port (<=1024)",
			entries: func() []*v5wire.NodeEntry {
				e := valid(0)
				e.UDP = 1024
				return []*v5wire.NodeEntry{e}
			},
		},
		{
			name: "no udp port",
			entries: func() []*v5wire.NodeEntry {
				e := valid(0)
				e.UDP = 0
				return []*v5wire.NodeEntry{e}
			},
		},
		{
			name: "wrong distance",
			entries: func() []*v5wire.NodeEntry {
				e := valid(0)
				e.ID = idAtDistance(remote.ID(), distance+1)
				return []*v5wire.NodeEntry{e}
			},
		},
		{
			name: "duplicate node",
			entries: func() []*v5wire.NodeEntry {
				e := valid(0)
				cpy := *e
				cpy.IP = intIP(77)
				return []*v5wire.NodeEntry{e, &cpy}
			},
			want: 1,
		},
		{
			name:    "empty entry",
			entries: func() []*v5wire.NodeEntry { return []*v5wire.NodeEntry{{}} },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_ = i
			entries := tt.entries()

			// Launch findnode request.
			var (
				done = make(chan error, 1)
				got  []*qnode.Node
			)
			go func() {
				var err error
				got, err = test.udp.findnode(remote, []uint{uint(distance)})
				done <- err
			}()

			// Handle request.
			test.waitPacketOut(func(p *v5wire.Findnode, _ *net.UDPAddr, _ v5wire.Nonce) {
				test.packetIn(&v5wire.Nodes{ReqID: p.ReqID, RespCount: 1, Nodes: entries})
			})
			if err := <-done; err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != tt.want {
				t.Fatalf("expected %d nodes, got %d", tt.want, len(got))
			}
			for _, n := range got {
				if n.HasRecord() {
					t.Fatalf("node from NODES response has a record")
				}
			}
		})
	}
}

// badSigRecord returns a copy of the record of n with a signature that is not valid.
func badSigRecord(t *testing.T, n *qnode.Node) *qnr.Record {
	t.Helper()
	var elems []rlp.RawValue
	enc, err := rlp.EncodeToBytes(n.Record())
	if err != nil {
		t.Fatal(err)
	}
	if err := rlp.DecodeBytes(enc, &elems); err != nil {
		t.Fatal(err)
	}
	sig := bytes.Clone(elems[0])
	sig[len(sig)-1] ^= 1
	elems[0] = sig
	if enc, err = rlp.EncodeToBytes(elems); err != nil {
		t.Fatal(err)
	}
	var r qnr.Record
	if err := rlp.DecodeBytes(enc, &r); err != nil {
		t.Fatal(err)
	}
	if _, err := qnode.New(qnode.ValidSchemes, &r); err == nil {
		t.Fatal("record with modified signature is valid")
	}
	return &r
}

// This test checks the handshake of a call to a node which is known by ID and endpoint
// only. The handshake needs the key in the node's record, which is requested first.
func TestUDPv5_callNodeWithoutRecord(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	var (
		ln       = test.getNode(test.remotekey, test.remoteaddr)
		remote   = ln.Node()
		unsigned = qnode.NewUnsigned(remote.ID(), remote.IP(), remote.TCP(), remote.UDP())
		idnonce  = [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9}
		done     = make(chan error, 1)
	)
	// A later record of the node. It is valid, but sent in packets which are not
	// the answer to the request.
	ln.Set(qnr.WithEntry("x", "y"))
	later := ln.Node()
	if later.Seq() <= remote.Seq() {
		t.Fatal("sequence number did not increase")
	}
	// The record of another node.
	otherKey := newkey()
	other := test.getNode(otherKey, &net.UDPAddr{IP: net.IP{10, 0, 1, 98}, Port: 30303}).Node()

	go func() {
		_, err := test.udp.ping(unsigned)
		done <- err
	}()

	// Ping answered by WHOAREYOU.
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, nonce v5wire.Nonce) {
		test.packetIn(&v5wire.Whoareyou{Nonce: nonce, IDNonce: idnonce})
	})
	// The record is requested.
	test.waitPacketOut(func(p *v5wire.RecordRequest, addr *net.UDPAddr, nonce v5wire.Nonce) {
		if p.IDNonce != idnonce {
			t.Errorf("wrong ID nonce in record request: %x", p.IDNonce)
		}
		if !sameEndpoint(addr, test.remoteaddr) {
			t.Errorf("record request sent to %v", addr)
		}
		// These packets don't answer the request and are ignored: a record with
		// another nonce, and a record from another endpoint.
		test.packetIn(&v5wire.Record{Nonce: v5wire.Nonce{9, 9, 9}, Record: later.Record()})
		test.packetIn(&v5wire.Record{Record: later.Record()})
		wrongAddr := &net.UDPAddr{IP: net.IP{10, 0, 1, 97}, Port: 30303}
		test.packetInFrom(test.remotekey, wrongAddr, &v5wire.Record{Nonce: nonce, Record: later.Record()})
		// These records are not accepted, and the call keeps waiting: a record
		// with an invalid signature, and a valid record of another node.
		test.packetIn(&v5wire.Record{Nonce: nonce, Record: badSigRecord(t, later)})
		test.packetIn(&v5wire.Record{Nonce: nonce, Record: other.Record()})
		test.expectNoPacketOut()

		// This is the answer.
		test.packetIn(&v5wire.Record{Nonce: nonce, Record: remote.Record()})
	})
	// Ping is re-sent as handshake packet.
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, nonce v5wire.Nonce) {
		// The record is not accepted a second time.
		test.packetIn(&v5wire.Record{Nonce: nonce, Record: later.Record()})
		test.expectNoPacketOut()
		test.packetIn(&v5wire.Pong{ReqID: p.ReqID})
	})
	if err := <-done; err != nil {
		t.Fatalf("unexpected ping error: %v", err)
	}

	// The record which was accepted is known now.
	if known := test.udp.getNode(remote.ID()); known == nil || known.Seq() != remote.Seq() {
		t.Errorf("wrong record of the node after the call: %v", known)
	}
	if known := test.udp.getNode(other.ID()); known != nil {
		t.Errorf("record of another node was kept: %v", known)
	}

	// The next call to the node uses the record, also when the node is given
	// without record.
	go func() {
		_, err := test.udp.ping(unsigned)
		done <- err
	}()
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, nonce v5wire.Nonce) {
		test.packetIn(&v5wire.Whoareyou{Nonce: nonce, IDNonce: idnonce})
	})
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, _ v5wire.Nonce) {
		test.packetIn(&v5wire.Pong{ReqID: p.ReqID})
	})
	if err := <-done; err != nil {
		t.Fatalf("unexpected ping error: %v", err)
	}
}

// This test checks that a call fails when the record that was requested does not
// arrive, and that a second challenge is not accepted while waiting for it.
func TestUDPv5_callNodeWithoutRecordTimeout(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	remote := test.getNode(test.remotekey, test.remoteaddr).Node()
	unsigned := qnode.NewUnsigned(remote.ID(), remote.IP(), remote.TCP(), remote.UDP())
	done := make(chan error, 1)
	go func() {
		_, err := test.udp.ping(unsigned)
		done <- err
	}()

	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, nonce v5wire.Nonce) {
		test.packetIn(&v5wire.Whoareyou{Nonce: nonce, IDNonce: [32]byte{1}})
	})
	test.waitPacketOut(func(p *v5wire.RecordRequest, addr *net.UDPAddr, nonce v5wire.Nonce) {
		// A challenge for the record request is not answered.
		test.packetIn(&v5wire.Whoareyou{Nonce: nonce, IDNonce: [32]byte{2}})
		test.expectNoPacketOut()
	})
	if err := <-done; err != errTimeout {
		t.Fatalf("want errTimeout, got %q", err)
	}
	if known := test.udp.getNode(remote.ID()); known != nil {
		t.Errorf("record known after failed call: %v", known)
	}
}

// This test checks that the record is requested from the node, also when it is known,
// and that the handshake is completed.
func TestUDPv5_requestQNR(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	var (
		ln      = test.getNode(test.remotekey, test.remoteaddr)
		remote  = ln.Node()
		idnonce = [32]byte{7, 7, 7}
	)
	test.udp.records.Add(remote.ID(), remote)
	ln.Set(qnr.WithEntry("x", "y"))
	later := ln.Node()

	type result struct {
		n   *qnode.Node
		err error
	}
	done := make(chan result, 1)
	request := func() {
		n, err := test.udp.RequestQNR(remote)
		done <- result{n, err}
	}

	// The request starts with a packet which makes the node send a challenge.
	go request()
	test.waitPacketOut(func(p *v5wire.Unknown, addr *net.UDPAddr, nonce v5wire.Nonce) {
		// The challenge says that the caller's record is known. Its record is
		// requested in any case.
		test.packetIn(&v5wire.Whoareyou{Nonce: nonce, IDNonce: idnonce})
	})
	test.waitPacketOut(func(p *v5wire.RecordRequest, addr *net.UDPAddr, nonce v5wire.Nonce) {
		if p.IDNonce != idnonce {
			t.Errorf("wrong ID nonce in record request: %x", p.IDNonce)
		}
		test.packetIn(&v5wire.Record{Nonce: nonce, Record: later.Record()})
	})
	// The handshake is completed with a ping.
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, _ v5wire.Nonce) {
		test.packetIn(&v5wire.Pong{ReqID: p.ReqID})
	})
	res := <-done
	if res.err != nil {
		t.Fatalf("RequestQNR failed: %v", res.err)
	}
	if res.n.ID() != remote.ID() || res.n.Seq() != later.Seq() {
		t.Fatalf("RequestQNR returned seq %d, want %d", res.n.Seq(), later.Seq())
	}
	if known := test.udp.getNode(remote.ID()); known == nil || known.Seq() != later.Seq() {
		t.Errorf("wrong record of the node after the request: %v", known)
	}

	// The record is not returned if the node does not complete the handshake.
	// Nothing shows that the node which sent it holds the key of the record.
	go request()
	test.waitPacketOut(func(p *v5wire.Unknown, addr *net.UDPAddr, nonce v5wire.Nonce) {
		test.packetIn(&v5wire.Whoareyou{Nonce: nonce, IDNonce: idnonce})
	})
	test.waitPacketOut(func(p *v5wire.RecordRequest, addr *net.UDPAddr, nonce v5wire.Nonce) {
		test.packetIn(&v5wire.Record{Nonce: nonce, Record: later.Record()})
	})
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, _ v5wire.Nonce) {})
	if res := <-done; res.err != errTimeout || res.n != nil {
		t.Fatalf("RequestQNR without pong: got node %v, error %v", res.n, res.err)
	}

	// Nothing is returned if the node does not answer at all.
	go request()
	test.waitPacketOut(func(p *v5wire.Unknown, addr *net.UDPAddr, nonce v5wire.Nonce) {})
	if res := <-done; res.err != errTimeout || res.n != nil {
		t.Fatalf("RequestQNR without answer: got node %v, error %v", res.n, res.err)
	}

	// A record with an endpoint that the node can't have is not returned.
	ln.SetStaticIP(net.IP{127, 0, 0, 1})
	loopback := ln.Node()
	go request()
	test.waitPacketOut(func(p *v5wire.Unknown, addr *net.UDPAddr, nonce v5wire.Nonce) {
		test.packetIn(&v5wire.Whoareyou{Nonce: nonce, IDNonce: idnonce})
	})
	test.waitPacketOut(func(p *v5wire.RecordRequest, addr *net.UDPAddr, nonce v5wire.Nonce) {
		test.packetIn(&v5wire.Record{Nonce: nonce, Record: loopback.Record()})
	})
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, _ v5wire.Nonce) {
		test.packetIn(&v5wire.Pong{ReqID: p.ReqID})
	})
	if res := <-done; res.err == nil || res.n != nil {
		t.Fatalf("RequestQNR with loopback endpoint in record: got node %v, error %v", res.n, res.err)
	}
}

// This test checks that requestRecord asks the node only if the record is not known.
func TestUDPv5_requestRecord(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	remote := test.getNode(test.remotekey, test.remoteaddr).Node()
	test.udp.records.Add(remote.ID(), remote)

	// The known record is returned without a request.
	n, err := test.udp.requestRecord(remote, remote.Seq())
	if err != nil || n.Seq() != remote.Seq() {
		t.Fatalf("requestRecord returned node %v, error %v", n, err)
	}
	// A later record is requested.
	done := make(chan error, 1)
	go func() {
		_, err := test.udp.requestRecord(remote, remote.Seq()+1)
		done <- err
	}()
	test.waitPacketOut(func(p *v5wire.Unknown, addr *net.UDPAddr, nonce v5wire.Nonce) {})
	if err := <-done; err != errTimeout {
		t.Fatalf("want errTimeout, got %v", err)
	}
}

// This test checks that a record request is answered with the local record.
func TestUDPv5_recordRequestHandling(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	// The record is larger than a datagram, and can only be sent to a node which
	// was sent a challenge.
	var challenge *v5wire.Whoareyou
	test.packetIn(&v5wire.Unknown{Nonce: v5wire.Nonce{1}})
	test.waitPacketOut(func(p *v5wire.Whoareyou, addr *net.UDPAddr, _ v5wire.Nonce) {
		challenge = p
	})
	nonce := test.packetInChallenge(test.remotekey, test.remoteaddr, &v5wire.RecordRequest{}, challenge)
	test.waitPacketOut(func(p *v5wire.Record, addr *net.UDPAddr, _ v5wire.Nonce) {
		if p.Nonce != nonce {
			t.Errorf("wrong nonce in record packet: %x, want %x", p.Nonce, nonce)
		}
		if !sameEndpoint(addr, test.remoteaddr) {
			t.Errorf("record sent to %v", addr)
		}
		n, err := qnode.New(qnode.ValidSchemes, p.Record)
		if err != nil {
			t.Fatalf("invalid record sent: %v", err)
		}
		if self := test.udp.Self(); n.ID() != self.ID() || n.Seq() != self.Seq() {
			t.Errorf("wrong record sent: %v", n)
		}
	})
}

// split cuts an encoded packet into n fragments.
func split(fid v5wire.FragmentID, enc []byte, n int) []*v5wire.Fragment {
	fragments := make([]*v5wire.Fragment, n)
	size := (len(enc) + n - 1) / n
	for i := range fragments {
		data := enc[i*size : min((i+1)*size, len(enc))]
		fragments[i] = &v5wire.Fragment{ID: fid, Index: uint8(i), Count: uint8(n), Data: data}
	}
	return fragments
}

// encodeFrom encodes a packet of the node with the given key.
func (test *udpV5Test) encodeFrom(key *nodekey.PrivateKey, addr *net.UDPAddr, packet v5wire.Packet) []byte {
	test.t.Helper()
	codec := &testCodec{test: test, id: test.getNode(key, addr).ID()}
	enc, _, err := codec.Encode(test.udp.Self().ID(), addr.String(), packet, nil)
	if err != nil {
		test.t.Fatal(err)
	}
	return enc
}

// This test checks that fragments are put together into a packet only for a node which
// was sent a challenge, and only if they carry the ID of that challenge.
func TestUDPv5_fragments(t *testing.T) {
	t.Parallel()
	clock := new(mclock.Simulated)
	test := newUDPV5TestClock(t, clock)
	defer test.close()

	ping := func(reqid string) []byte {
		return test.encodeFrom(test.remotekey, test.remoteaddr, &v5wire.Ping{ReqID: []byte(reqid)})
	}
	expectPong := func(reqid string) {
		t.Helper()
		test.waitPacketOut(func(p *v5wire.Pong, addr *net.UDPAddr, _ v5wire.Nonce) {
			if string(p.ReqID) != reqid {
				t.Fatalf("got pong for %q, want %q", p.ReqID, reqid)
			}
		})
	}

	// Without a handshake in progress, no fragments are accepted.
	for _, f := range split(v5wire.FragmentID{}, ping("nohs"), 3) {
		test.packetIn(f)
	}
	test.expectNoPacketOut()

	// The node sends a packet which starts a handshake.
	var fid v5wire.FragmentID
	test.packetIn(&v5wire.Unknown{Nonce: v5wire.Nonce{1}})
	test.waitPacketOut(func(p *v5wire.Whoareyou, addr *net.UDPAddr, _ v5wire.Nonce) {
		fid = p.FragmentID()
	})
	if fid == (v5wire.FragmentID{}) {
		t.Fatal("challenge has no fragment ID")
	}

	// Fragments with another ID are not accepted.
	wrongID := fid
	wrongID[0] ^= 1
	for _, f := range split(wrongID, ping("wrongid"), 3) {
		test.packetIn(f)
	}
	test.expectNoPacketOut()

	// Fragments from another node or another address are not accepted.
	otherKey := newkey()
	otherAddr := &net.UDPAddr{IP: net.IP{10, 0, 1, 98}, Port: 30303}
	for _, f := range split(fid, test.encodeFrom(otherKey, otherAddr, &v5wire.Ping{ReqID: []byte("othnode")}), 3) {
		test.packetInFrom(otherKey, otherAddr, f)
	}
	for _, f := range split(fid, ping("othaddr"), 3) {
		test.packetInFrom(test.remotekey, otherAddr, f)
	}
	test.expectNoPacketOut()

	// Fragments with the ID of the challenge are put together, in any order.
	// Duplicates and fragments which don't fit the others are dropped.
	parts := split(fid, ping("frag"), 3)
	test.packetIn(parts[0])
	test.packetIn(&v5wire.Fragment{ID: fid, Index: 0, Count: 3, Data: []byte("duplicate")})
	test.packetIn(&v5wire.Fragment{ID: fid, Index: 1, Count: 4, Data: []byte("other count")})
	test.expectNoPacketOut()
	test.packetIn(parts[2])
	test.expectNoPacketOut()
	test.packetIn(parts[1])
	expectPong("frag")

	// Fragments which arrive too late are not added to the earlier ones.
	parts = split(fid, ping("timeout"), 3)
	test.packetIn(parts[0])
	test.packetIn(parts[1])
	clock.Run(fragmentTimeout + 1)
	test.packetIn(parts[2])
	test.expectNoPacketOut()
	// The late fragment has started a new packet.
	test.packetIn(parts[1])
	test.packetIn(parts[0])
	expectPong("timeout")

	// A packet which was put together can't be a fragment itself.
	inner := test.encodeFrom(test.remotekey, test.remoteaddr, split(fid, ping("nested"), 2)[0])
	for _, f := range split(fid, inner, 2) {
		test.packetIn(f)
	}
	test.expectNoPacketOut()
}

// This test checks that the number of packets which are being put together is limited.
func TestUDPv5_fragmentBufferLimit(t *testing.T) {
	t.Parallel()
	clock := new(mclock.Simulated)
	test := newUDPV5TestClock(t, clock)
	defer test.close()

	type remoteNode struct {
		key   *nodekey.PrivateKey
		addr  *net.UDPAddr
		fid   v5wire.FragmentID
		parts []*v5wire.Fragment
	}
	// One node more than there are buffers. All of them have started a handshake.
	nodes := make([]*remoteNode, maxFragmentBuffers+1)
	for i := range nodes {
		n := &remoteNode{key: newkey(), addr: &net.UDPAddr{IP: net.IP{10, 0, 2, byte(i)}, Port: 30303}}
		test.packetInFrom(n.key, n.addr, &v5wire.Unknown{Nonce: v5wire.Nonce{byte(i)}})
		test.waitPacketOut(func(p *v5wire.Whoareyou, addr *net.UDPAddr, _ v5wire.Nonce) {
			n.fid = p.FragmentID()
		})
		n.parts = split(n.fid, test.encodeFrom(n.key, n.addr, &v5wire.Ping{ReqID: []byte{byte(i)}}), 2)
		nodes[i] = n
	}
	send := func(i, part int) {
		test.packetInFrom(nodes[i].key, nodes[i].addr, nodes[i].parts[part])
	}
	expectPong := func(i int) {
		t.Helper()
		test.waitPacketOut(func(p *v5wire.Pong, addr *net.UDPAddr, _ v5wire.Nonce) {
			if !bytes.Equal(p.ReqID, []byte{byte(i)}) || !sameEndpoint(addr, nodes[i].addr) {
				t.Fatalf("got pong for %x to %v, want the one for node %d", p.ReqID, addr, i)
			}
		})
	}
	last := len(nodes) - 1

	// The first fragment of each node takes a buffer. There is none for the last node.
	for i := range nodes {
		send(i, 0)
	}
	send(last, 1)
	// A buffer becomes free when a packet is complete.
	send(0, 1)
	expectPong(0)
	send(last, 0)
	send(last, 1)
	expectPong(last)
	// All buffers are in use again after this.
	send(0, 0)
	send(last, 0)
	send(last, 1)
	// The buffers of packets which were not completed in time are given to others.
	clock.Run(fragmentTimeout + 1)
	send(last, 1)
	send(last, 0)
	expectPong(last)
	// The fragments which had been received before are gone.
	send(1, 1)
	// Nothing else was sent.
	test.expectNoPacketOut()
}

// This test checks that the record of a node is accepted in fragments from the node
// that was asked for it.
func TestUDPv5_recordInFragments(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	var (
		remote   = test.getNode(test.remotekey, test.remoteaddr).Node()
		unsigned = qnode.NewUnsigned(remote.ID(), remote.IP(), remote.TCP(), remote.UDP())
		idnonce  = [32]byte{1, 2, 3, 4, 5, 6, 7, 8, 9}
		fid      = (&v5wire.Whoareyou{IDNonce: idnonce}).FragmentID()
		done     = make(chan error, 1)
	)
	record := func(nonce v5wire.Nonce) []byte {
		return test.encodeFrom(test.remotekey, test.remoteaddr, &v5wire.Record{Nonce: nonce, Record: remote.Record()})
	}

	// Fragments are not accepted before the record was requested.
	for _, f := range split(fid, record(v5wire.Nonce{}), 4) {
		test.packetIn(f)
	}
	test.expectNoPacketOut()

	go func() {
		_, err := test.udp.ping(unsigned)
		done <- err
	}()
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, nonce v5wire.Nonce) {
		// Not after the call was sent either.
		for _, f := range split(fid, record(nonce), 4) {
			test.packetIn(f)
		}
		test.expectNoPacketOut()
		test.packetIn(&v5wire.Whoareyou{Nonce: nonce, IDNonce: idnonce})
	})
	test.waitPacketOut(func(p *v5wire.RecordRequest, addr *net.UDPAddr, nonce v5wire.Nonce) {
		// Fragments from another address or with another ID are not accepted.
		wrongAddr := &net.UDPAddr{IP: net.IP{10, 0, 1, 97}, Port: 30303}
		for _, f := range split(fid, record(nonce), 4) {
			test.packetInFrom(test.remotekey, wrongAddr, f)
		}
		for _, f := range split(v5wire.FragmentID{1}, record(nonce), 4) {
			test.packetIn(f)
		}
		test.expectNoPacketOut()

		for _, f := range split(fid, record(nonce), 4) {
			test.packetIn(f)
		}
	})
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, _ v5wire.Nonce) {
		// The handshake packet has been sent. Fragments are not expected any more.
		for _, f := range split(fid, test.encodeFrom(test.remotekey, test.remoteaddr, &v5wire.Ping{ReqID: []byte("x")}), 2) {
			test.packetIn(f)
		}
		test.expectNoPacketOut()
		test.packetIn(&v5wire.Pong{ReqID: p.ReqID})
	})
	if err := <-done; err != nil {
		t.Fatalf("unexpected ping error: %v", err)
	}
}

// This test checks that pending calls are re-sent when a handshake happens.
func TestUDPv5_callResend(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	remote := test.getNode(test.remotekey, test.remoteaddr).Node()
	done := make(chan error, 2)
	go func() {
		_, err := test.udp.ping(remote)
		done <- err
	}()
	go func() {
		_, err := test.udp.ping(remote)
		done <- err
	}()

	// Ping answered by WHOAREYOU.
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, nonce v5wire.Nonce) {
		test.packetIn(&v5wire.Whoareyou{Nonce: nonce})
	})
	// Ping should be re-sent.
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, _ v5wire.Nonce) {
		test.packetIn(&v5wire.Pong{ReqID: p.ReqID})
	})
	// Answer the other ping.
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, _ v5wire.Nonce) {
		test.packetIn(&v5wire.Pong{ReqID: p.ReqID})
	})
	if err := <-done; err != nil {
		t.Fatalf("unexpected ping error: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("unexpected ping error: %v", err)
	}
}

// This test ensures we don't allow multiple rounds of WHOAREYOU for a single call.
func TestUDPv5_multipleHandshakeRounds(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	remote := test.getNode(test.remotekey, test.remoteaddr).Node()
	done := make(chan error, 1)
	go func() {
		_, err := test.udp.ping(remote)
		done <- err
	}()

	// Ping answered by WHOAREYOU.
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, nonce v5wire.Nonce) {
		test.packetIn(&v5wire.Whoareyou{Nonce: nonce})
	})
	// Ping answered by WHOAREYOU again.
	test.waitPacketOut(func(p *v5wire.Ping, addr *net.UDPAddr, nonce v5wire.Nonce) {
		test.packetIn(&v5wire.Whoareyou{Nonce: nonce})
	})
	if err := <-done; err != errTimeout {
		t.Fatalf("unexpected ping error: %q", err)
	}
}

// This test checks that calls with n replies may take up to n * respTimeout.
func TestUDPv5_callTimeoutReset(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	// Launch the request:
	var (
		distance = uint(230)
		remote   = test.getNode(test.remotekey, test.remoteaddr).Node()
		nodes    = nodesAtDistance(remote.ID(), int(distance), 8)
		done     = make(chan error, 1)
	)
	go func() {
		_, err := test.udp.findnode(remote, []uint{distance})
		done <- err
	}()

	// Serve two responses, slowly.
	test.waitPacketOut(func(p *v5wire.Findnode, addr *net.UDPAddr, _ v5wire.Nonce) {
		time.Sleep(test.udp.respTimeout - 50*time.Millisecond)
		test.packetIn(&v5wire.Nodes{
			ReqID:     p.ReqID,
			RespCount: 2,
			Nodes:     nodesToEntries(nodes[:4]),
		})

		time.Sleep(test.udp.respTimeout - 50*time.Millisecond)
		test.packetIn(&v5wire.Nodes{
			ReqID:     p.ReqID,
			RespCount: 2,
			Nodes:     nodesToEntries(nodes[4:]),
		})
	})
	if err := <-done; err != nil {
		t.Fatalf("unexpected error: %q", err)
	}
}

// This test checks that TALKREQ calls the registered handler function.
func TestUDPv5_talkHandling(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	var recvMessage []byte
	test.udp.RegisterTalkHandler("test", func(id qnode.ID, addr *net.UDPAddr, message []byte) []byte {
		recvMessage = message
		return []byte("test response")
	})

	// Successful case:
	test.packetIn(&v5wire.TalkRequest{
		ReqID:    []byte("foo"),
		Protocol: "test",
		Message:  []byte("test request"),
	})
	test.waitPacketOut(func(p *v5wire.TalkResponse, addr *net.UDPAddr, _ v5wire.Nonce) {
		if !bytes.Equal(p.ReqID, []byte("foo")) {
			t.Error("wrong request ID in response:", p.ReqID)
		}
		if string(p.Message) != "test response" {
			t.Errorf("wrong talk response message: %q", p.Message)
		}
		if string(recvMessage) != "test request" {
			t.Errorf("wrong message received in handler: %q", recvMessage)
		}
	})

	// Check that empty response is returned for unregistered protocols.
	recvMessage = nil
	test.packetIn(&v5wire.TalkRequest{
		ReqID:    []byte("2"),
		Protocol: "wrong",
		Message:  []byte("test request"),
	})
	test.waitPacketOut(func(p *v5wire.TalkResponse, addr *net.UDPAddr, _ v5wire.Nonce) {
		if !bytes.Equal(p.ReqID, []byte("2")) {
			t.Error("wrong request ID in response:", p.ReqID)
		}
		if string(p.Message) != "" {
			t.Errorf("wrong talk response message: %q", p.Message)
		}
		if recvMessage != nil {
			t.Errorf("handler was called for wrong protocol: %q", recvMessage)
		}
	})
}

// This test checks that outgoing TALKREQ calls work.
func TestUDPv5_talkRequest(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	remote := test.getNode(test.remotekey, test.remoteaddr).Node()
	done := make(chan error, 1)

	// This request times out.
	go func() {
		_, err := test.udp.TalkRequest(remote, "test", []byte("test request"))
		done <- err
	}()
	test.waitPacketOut(func(p *v5wire.TalkRequest, addr *net.UDPAddr, _ v5wire.Nonce) {})
	if err := <-done; err != errTimeout {
		t.Fatalf("want errTimeout, got %q", err)
	}

	// This request works.
	go func() {
		_, err := test.udp.TalkRequest(remote, "test", []byte("test request"))
		done <- err
	}()
	test.waitPacketOut(func(p *v5wire.TalkRequest, addr *net.UDPAddr, _ v5wire.Nonce) {
		if p.Protocol != "test" {
			t.Errorf("wrong protocol ID in talk request: %q", p.Protocol)
		}
		if string(p.Message) != "test request" {
			t.Errorf("wrong message talk request: %q", p.Message)
		}
		test.packetInFrom(test.remotekey, test.remoteaddr, &v5wire.TalkResponse{
			ReqID:   p.ReqID,
			Message: []byte("test response"),
		})
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// Also check requesting without QNR.
	go func() {
		_, err := test.udp.TalkRequestToID(remote.ID(), test.remoteaddr, "test", []byte("test request 2"))
		done <- err
	}()
	test.waitPacketOut(func(p *v5wire.TalkRequest, addr *net.UDPAddr, _ v5wire.Nonce) {
		if p.Protocol != "test" {
			t.Errorf("wrong protocol ID in talk request: %q", p.Protocol)
		}
		if string(p.Message) != "test request 2" {
			t.Errorf("wrong message talk request: %q", p.Message)
		}
		test.packetInFrom(test.remotekey, test.remoteaddr, &v5wire.TalkResponse{
			ReqID:   p.ReqID,
			Message: []byte("test response 2"),
		})
	})
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// This test checks that lookupDistances works.
func TestUDPv5_lookupDistances(t *testing.T) {
	test := newUDPV5Test(t)
	lnID := test.table.self().ID()

	t.Run("target distance of 1", func(t *testing.T) {
		node := nodeAtDistance(lnID, 1, intIP(0))
		dists := lookupDistances(lnID, node.ID())
		require.Equal(t, []uint{1, 2, 3}, dists)
	})

	t.Run("target distance of 2", func(t *testing.T) {
		node := nodeAtDistance(lnID, 2, intIP(0))
		dists := lookupDistances(lnID, node.ID())
		require.Equal(t, []uint{2, 3, 1}, dists)
	})

	t.Run("target distance of 128", func(t *testing.T) {
		node := nodeAtDistance(lnID, 128, intIP(0))
		dists := lookupDistances(lnID, node.ID())
		require.Equal(t, []uint{128, 129, 127}, dists)
	})

	t.Run("target distance of 511", func(t *testing.T) {
		node := nodeAtDistance(lnID, 511, intIP(0))
		dists := lookupDistances(lnID, node.ID())
		require.Equal(t, []uint{511, 512, 510}, dists)
	})

	t.Run("target distance of 512", func(t *testing.T) {
		node := nodeAtDistance(lnID, 512, intIP(0))
		dists := lookupDistances(lnID, node.ID())
		require.Equal(t, []uint{512, 511, 510}, dists)
	})
}

// serveTestnet answers the packets which the node under test sends to the nodes of
// the testnet, until the test is closed. Nodes for which the 'silent' function returns
// true don't answer.
func serveTestnet(test *udpV5Test, testnet *preminedTestnet, silent func(*qnode.Node) bool) (asked map[qnode.ID]int) {
	asked = make(map[qnode.ID]int)
	for done := false; !done; {
		done = test.waitPacketOut(func(p v5wire.Packet, to *net.UDPAddr, nonce v5wire.Nonce) {
			recipient, key := testnet.nodeByAddr(to)
			if silent != nil && silent(recipient) {
				return
			}
			switch p := p.(type) {
			case *v5wire.Unknown:
				test.packetInFrom(key, to, &v5wire.Whoareyou{Nonce: nonce, IDNonce: [32]byte{1}})
			case *v5wire.RecordRequest:
				test.packetInFrom(key, to, &v5wire.Record{Nonce: p.Nonce, Record: recipient.Record()})
			case *v5wire.Ping:
				test.packetInFrom(key, to, &v5wire.Pong{ReqID: p.ReqID})
			case *v5wire.Findnode:
				asked[recipient.ID()]++
				nodes := testnet.neighborsAtDistances(recipient, p.Distances, 16)
				test.t.Logf("Got FINDNODE for %v, returning %d nodes", p.Distances, len(nodes))
				for _, resp := range packNodes(p.ReqID, nodes) {
					test.packetInFrom(key, to, resp)
				}
			}
		})
	}
	return asked
}

// registerTestnet ensures the tester knows all nodes in the testnet by IP.
func registerTestnet(test *udpV5Test, testnet *preminedTestnet) {
	for d, nn := range testnet.dists {
		for i, key := range nn {
			n := testnet.node(d, i)
			test.getNode(key, &net.UDPAddr{IP: n.IP(), Port: n.UDP()})
		}
	}
}

// This test checks that lookup works.
func TestUDPv5_lookup(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)

	// Lookup on empty table returns no nodes.
	if results := test.udp.Lookup(lookupTestnet.target); len(results) > 0 {
		t.Fatalf("lookup on empty table returned %d results: %#v", len(results), results)
	}
	registerTestnet(test, lookupTestnet)

	// Seed table with initial node.
	initialNode := lookupTestnet.node(hashBits, 0)
	fillTable(test.table, []*node{wrapNode(initialNode)}, true)

	// Start the lookup.
	resultC := make(chan []*qnode.Node, 1)
	go func() {
		resultC <- test.udp.Lookup(lookupTestnet.target)
		test.close()
	}()

	// Answer lookup packets.
	asked := serveTestnet(test, lookupTestnet, nil)
	for id, count := range asked {
		if count > 1 {
			t.Error("Asked node", id, "twice")
		}
	}

	// Verify result nodes.
	results := <-resultC
	if len(results) != bucketSize {
		t.Errorf("wrong number of results: got %d, want %d", len(results), bucketSize)
	}
	checkLookupResults(t, lookupTestnet, results)
	// The nodes found by a lookup are returned with their records.
	for _, n := range results {
		if !n.HasRecord() {
			t.Errorf("lookup returned node %v without record", n.ID())
		}
	}
}

// This test checks that Lookup leaves out the nodes which don't send their record.
func TestUDPv5_lookupUnresolved(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	registerTestnet(test, lookupTestnet)

	initialNode := lookupTestnet.node(hashBits, 0)
	fillTable(test.table, []*node{wrapNode(initialNode)}, true)

	resultC := make(chan []*qnode.Node, 1)
	go func() {
		resultC <- test.udp.Lookup(lookupTestnet.target)
		test.close()
	}()

	// The nodes closest to the target don't answer.
	silent := func(n *qnode.Node) bool { return qnode.LogDist(lookupTestnet.target, n.ID()) == hashBits-5 }
	serveTestnet(test, lookupTestnet, silent)

	results := <-resultC
	want := bucketSize - len(lookupTestnet.dists[hashBits-5])
	if len(results) != want {
		t.Errorf("wrong number of results: got %d, want %d", len(results), want)
	}
	for _, n := range results {
		if silent(n) {
			t.Errorf("lookup returned node %v, which did not answer", n.ID())
		}
		if !n.HasRecord() {
			t.Errorf("lookup returned node %v without record", n.ID())
		}
	}
}

// This test checks that the iterator returns all nodes of the network, with records.
func TestUDPv5_lookupIterator(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	registerTestnet(test, lookupTestnet)

	// Seed table with initial nodes, which are known by ID and endpoint.
	bootnodes := make([]*node, len(lookupTestnet.dists[hashBits]))
	for i := range lookupTestnet.dists[hashBits] {
		n := lookupTestnet.node(hashBits, i)
		bootnodes[i] = wrapNode(qnode.NewUnsigned(n.ID(), n.IP(), n.TCP(), n.UDP()))
	}
	fillTable(test.table, bootnodes, true)
	served := make(chan struct{})
	go func() {
		serveTestnet(test, lookupTestnet, nil)
		close(served)
	}()

	// Create the iterator and collect the nodes it yields. The iterator runs lookups
	// for as long as it is not closed. It is closed if the nodes are not found in time,
	// so that the test fails and does not hang.
	iter := test.udp.RandomNodes()
	timeout := time.AfterFunc(3*time.Minute, iter.Close)
	defer timeout.Stop()
	seen := make(map[qnode.ID]*qnode.Node)
	for limit := lookupTestnet.len(); iter.Next() && len(seen) < limit; {
		n := iter.Node()
		if !n.HasRecord() {
			t.Errorf("iterator returned node %v without record", n.ID())
		}
		seen[n.ID()] = n
	}
	iter.Close()

	// Check that all nodes in lookupTestnet were seen by the iterator.
	results := make([]*qnode.Node, 0, len(seen))
	for _, n := range seen {
		results = append(results, n)
	}
	sortByID(results)
	want := lookupTestnet.nodes()
	if len(results) != len(want) {
		t.Fatalf("iterator returned %d nodes, want %d", len(results), len(want))
	}
	if err := checkNodesEqual(results, want); err != nil {
		t.Fatal(err)
	}
	test.close()
	<-served

	// The iterator is closed. It returns what it has buffered and nothing more.
	ncalls := 0
	for ; ncalls < 100 && iter.Next(); ncalls++ {
		if iter.Node() == nil {
			t.Error("iterator returned nil node")
		}
	}
	if ncalls > bucketSize {
		t.Errorf("iterator returned %d more nodes after close", ncalls)
	}
	if n := iter.Node(); n != nil {
		t.Error("iterator has a current node after close")
	}
}

// This test checks the local node can be utilised to set key-values.
func TestUDPv5_LocalNode(t *testing.T) {
	t.Parallel()
	var cfg Config
	node := startLocalhostV5(t, cfg)
	defer node.Close()
	localNd := node.LocalNode()

	// set value in node's local record
	testVal := [4]byte{'A', 'B', 'C', 'D'}
	localNd.Set(qnr.WithEntry("testing", &testVal))

	// retrieve the value from self to make sure it matches.
	outputVal := [4]byte{}
	if err := node.Self().Load(qnr.WithEntry("testing", &outputVal)); err != nil {
		t.Errorf("Could not load value from record: %v", err)
	}
	if testVal != outputVal {
		t.Errorf("Wanted %#x to be retrieved from the record but instead got %#x", testVal, outputVal)
	}
}

func TestUDPv5_PingWithIPV4MappedAddress(t *testing.T) {
	t.Parallel()
	test := newUDPV5Test(t)
	defer test.close()

	rawIP := net.IPv4(0xFF, 0x12, 0x33, 0xE5)
	test.remoteaddr = &net.UDPAddr{
		IP:   rawIP.To16(),
		Port: 0,
	}
	remote := test.getNode(test.remotekey, test.remoteaddr).Node()
	done := make(chan struct{}, 1)

	// This handler will truncate the ipv4-mapped in ipv6 address.
	go func() {
		test.udp.handlePing(&v5wire.Ping{QNRSeq: 1}, remote.ID(), test.remoteaddr)
		done <- struct{}{}
	}()
	test.waitPacketOut(func(p *v5wire.Pong, addr *net.UDPAddr, _ v5wire.Nonce) {
		if len(p.ToIP) == net.IPv6len {
			t.Error("Received untruncated ip address")
		}
		if len(p.ToIP) != net.IPv4len {
			t.Errorf("Received ip address with incorrect length: %d", len(p.ToIP))
		}
		if !p.ToIP.Equal(rawIP) {
			t.Errorf("Received incorrect ip address: wanted %s but received %s", rawIP.String(), p.ToIP.String())
		}
	})
	<-done
}

// udpV5Test is the framework for all tests above.
// It runs the UDPv5 transport on a virtual socket and allows testing outgoing packets.
type udpV5Test struct {
	t                   *testing.T
	pipe                *dgramPipe
	table               *Table
	db                  *qnode.DB
	udp                 *UDPv5
	localkey, remotekey *nodekey.PrivateKey
	remoteaddr          *net.UDPAddr
	nodesByID           map[qnode.ID]*qnode.LocalNode
	nodesByIP           map[string]*qnode.LocalNode
}

// testCodec is the packet encoding used by protocol tests. This codec does not perform encryption.
type testCodec struct {
	test *udpV5Test
	id   qnode.ID
	ctr  uint64

	sentChallenges map[string]*v5wire.Whoareyou // by node ID and address
}

type testCodecFrame struct {
	NodeID  qnode.ID
	AuthTag v5wire.Nonce
	Ptype   byte
	Packet  rlp.RawValue
}

func (c *testCodec) Encode(toID qnode.ID, addr string, p v5wire.Packet, challenge *v5wire.Whoareyou) ([]byte, v5wire.Nonce, error) {
	if wp, ok := p.(*v5wire.Whoareyou); ok && len(wp.ChallengeData) > 0 {
		// To match the behavior of v5wire.Codec, we return the cached encoding of
		// WHOAREYOU challenges.
		return wp.ChallengeData, wp.Nonce, nil
	}

	c.ctr++
	var authTag v5wire.Nonce
	binary.BigEndian.PutUint64(authTag[:], c.ctr)

	// To match the behavior of v5wire.Codec: a record request without challenge is
	// sent as a packet which can't be decrypted, a record request with challenge
	// repeats the ID nonce, and a record packet contains the local record.
	switch rp := p.(type) {
	case *v5wire.RecordRequest:
		if challenge == nil {
			p = &v5wire.Unknown{Nonce: authTag}
		} else {
			p = &v5wire.RecordRequest{Nonce: authTag, IDNonce: challenge.IDNonce}
		}
	case *v5wire.Record:
		if rp.Record == nil {
			p = &v5wire.Record{Nonce: rp.Nonce, Record: c.test.nodesByID[c.id].Node().Record()}
		}
	}
	penc, _ := rlp.EncodeToBytes(p)
	frame, err := rlp.EncodeToBytes(testCodecFrame{c.id, authTag, p.Kind(), penc})
	if err != nil {
		return frame, authTag, err
	}

	// Store recently sent challenges.
	if w, ok := p.(*v5wire.Whoareyou); ok {
		w.Nonce = authTag
		w.ChallengeData = frame
		if c.sentChallenges == nil {
			c.sentChallenges = make(map[string]*v5wire.Whoareyou)
		}
		c.sentChallenges[toID.String()+addr] = w
	}
	return frame, authTag, err
}

func (c *testCodec) CurrentChallenge(id qnode.ID, addr string) *v5wire.Whoareyou {
	return c.sentChallenges[id.String()+addr]
}

// EncodeFragments does not split the packet. The virtual socket of the tests has no
// size limit. Fragments are fed into the transport by the tests which are about them.
func (c *testCodec) EncodeFragments(id qnode.ID, fid v5wire.FragmentID, packet []byte) ([][]byte, error) {
	return [][]byte{packet}, nil
}

func (c *testCodec) Decode(input []byte, addr string) (qnode.ID, *qnode.Node, v5wire.Packet, error) {
	frame, p, err := c.decodeFrame(input)
	if err != nil {
		return qnode.ID{}, nil, nil, err
	}
	return frame.NodeID, nil, p, nil
}

func (c *testCodec) decodeFrame(input []byte) (frame testCodecFrame, p v5wire.Packet, err error) {
	if err = rlp.DecodeBytes(input, &frame); err != nil {
		return frame, nil, fmt.Errorf("invalid frame: %v", err)
	}
	switch frame.Ptype {
	case v5wire.UnknownPacket:
		dec := new(v5wire.Unknown)
		err = rlp.DecodeBytes(frame.Packet, &dec)
		p = dec
	case v5wire.WhoareyouPacket:
		dec := new(v5wire.Whoareyou)
		err = rlp.DecodeBytes(frame.Packet, &dec)
		dec.ChallengeData = bytes.Clone(input)
		p = dec
	case v5wire.RecordRequestPacket:
		dec := new(v5wire.RecordRequest)
		err = rlp.DecodeBytes(frame.Packet, &dec)
		p = dec
	case v5wire.RecordPacket:
		dec := new(v5wire.Record)
		err = rlp.DecodeBytes(frame.Packet, &dec)
		p = dec
	case v5wire.FragmentPacket:
		dec := new(v5wire.Fragment)
		err = rlp.DecodeBytes(frame.Packet, &dec)
		p = dec
	default:
		p, err = v5wire.DecodeMessage(frame.Ptype, frame.Packet)
	}
	return frame, p, err
}

func newUDPV5Test(t *testing.T) *udpV5Test {
	return newUDPV5TestClock(t, nil)
}

// newUDPV5TestClock creates the test framework with a transport that uses the given
// clock. The system clock is used if clock is nil.
func newUDPV5TestClock(t *testing.T, clock mclock.Clock) *udpV5Test {
	test := &udpV5Test{
		t:          t,
		pipe:       newpipe(),
		localkey:   newkey(),
		remotekey:  newkey(),
		remoteaddr: &net.UDPAddr{IP: net.IP{10, 0, 1, 99}, Port: 30303},
		nodesByID:  make(map[qnode.ID]*qnode.LocalNode),
		nodesByIP:  make(map[string]*qnode.LocalNode),
	}
	test.db, _ = qnode.OpenDB("")
	ln := qnode.NewLocalNode(test.db, test.localkey)
	ln.SetStaticIP(net.IP{10, 0, 0, 1})
	ln.Set(qnr.UDP(30303))
	test.udp, _ = ListenV5(test.pipe, ln, Config{
		PrivateKey:   test.localkey,
		Log:          testlog.Logger(t, log.LvlTrace),
		ValidSchemes: qnode.ValidSchemesForTesting,
		PingInterval: 1000 * time.Hour,
		Clock:        clock,
	})
	test.udp.codec = &testCodec{test: test, id: ln.ID()}
	test.table = test.udp.tab
	test.nodesByID[ln.ID()] = ln
	// Wait for initial refresh so the table doesn't send unexpected findnode.
	<-test.table.initDone
	return test
}

// handles a packet as if it had been sent to the transport.
func (test *udpV5Test) packetIn(packet v5wire.Packet) {
	test.t.Helper()
	test.packetInFrom(test.remotekey, test.remoteaddr, packet)
}

// packetInFrom handles a packet as if it had been sent to the transport by the key/endpoint.
func (test *udpV5Test) packetInFrom(key *nodekey.PrivateKey, addr *net.UDPAddr, packet v5wire.Packet) {
	test.t.Helper()
	test.packetInChallenge(key, addr, packet, nil)
}

// packetInChallenge handles a packet as if it had been sent to the transport by the
// key/endpoint in answer to the given challenge. It returns the nonce of the packet.
func (test *udpV5Test) packetInChallenge(key *nodekey.PrivateKey, addr *net.UDPAddr, packet v5wire.Packet, challenge *v5wire.Whoareyou) v5wire.Nonce {
	test.t.Helper()

	ln := test.getNode(key, addr)
	codec := &testCodec{test: test, id: ln.ID()}
	enc, nonce, err := codec.Encode(test.udp.Self().ID(), addr.String(), packet, challenge)
	if err != nil {
		test.t.Errorf("%s encode error: %v", packet.Name(), err)
	}
	test.rawPacketIn(addr, enc)
	return nonce
}

// rawPacketIn handles an encoded packet as if it had been received from addr.
func (test *udpV5Test) rawPacketIn(addr *net.UDPAddr, enc []byte) {
	if test.udp.dispatchReadPacket(addr, enc) {
		<-test.udp.readNextCh // unblock UDPv5.dispatch
	}
}

// expectNoPacketOut checks that the packets which the test has put in so far have not
// made the transport send anything. It does this by sending a ping, which is handled
// after them: the pong must be the next packet that goes out.
func (test *udpV5Test) expectNoPacketOut() {
	test.t.Helper()

	reqid := []byte("nopacket")
	test.packetIn(&v5wire.Ping{ReqID: reqid})
	test.waitPacketOut(func(p v5wire.Packet, addr *net.UDPAddr, _ v5wire.Nonce) {
		if pong, ok := p.(*v5wire.Pong); !ok || !bytes.Equal(pong.ReqID, reqid) {
			test.t.Fatalf("unexpected %s sent", p.Name())
		}
	})
}

// getNode ensures the test knows about a node at the given endpoint.
func (test *udpV5Test) getNode(key *nodekey.PrivateKey, addr *net.UDPAddr) *qnode.LocalNode {
	id := qnode.PubkeyToID(key.Public())
	ln := test.nodesByID[id]
	if ln == nil {
		db, _ := qnode.OpenDB("")
		ln = qnode.NewLocalNode(db, key)
		ln.SetStaticIP(addr.IP)
		ln.Set(qnr.UDP(addr.Port))
		test.nodesByID[id] = ln
	}
	test.nodesByIP[string(addr.IP)] = ln
	return ln
}

// waitPacketOut waits for the next output packet and handles it using the given 'validate'
// function. The function must be of type func (X, *net.UDPAddr, v5wire.Nonce) where X is
// assignable to packetV5.
func (test *udpV5Test) waitPacketOut(validate any) (closed bool) {
	test.t.Helper()

	fn := reflect.ValueOf(validate)
	exptype := fn.Type().In(0)

	dgram, err := test.pipe.receive()
	if err == errClosed {
		return true
	}
	if err == errTimeout {
		test.t.Fatalf("timed out waiting for %v", exptype)
		return false
	}
	ln := test.nodesByIP[string(dgram.to.IP)]
	if ln == nil {
		test.t.Fatalf("attempt to send to non-existing node %v", &dgram.to)
		return false
	}
	codec := &testCodec{test: test, id: ln.ID()}
	frame, p, err := codec.decodeFrame(dgram.data)
	if err != nil {
		test.t.Errorf("sent packet decode error: %v", err)
		return false
	}
	if !reflect.TypeOf(p).AssignableTo(exptype) {
		test.t.Errorf("sent packet type mismatch, got: %v, want: %v", reflect.TypeOf(p), exptype)
		return false
	}
	fn.Call([]reflect.Value{reflect.ValueOf(p), reflect.ValueOf(&dgram.to), reflect.ValueOf(frame.AuthTag)})
	return false
}

func (test *udpV5Test) close() {
	test.t.Helper()

	test.udp.Close()
	test.db.Close()
	for id, n := range test.nodesByID {
		if id != test.udp.Self().ID() {
			n.Database().Close()
		}
	}
	if len(test.pipe.queue) != 0 {
		test.t.Fatalf("%d unmatched UDP packets in queue", len(test.pipe.queue))
	}
}
