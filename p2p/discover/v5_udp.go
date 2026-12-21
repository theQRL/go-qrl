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
	"context"
	crand "crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/theQRL/go-qrl/common/lru"
	"github.com/theQRL/go-qrl/common/mclock"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/log"
	"github.com/theQRL/go-qrl/p2p/discover/v5wire"
	"github.com/theQRL/go-qrl/p2p/netutil"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
	"github.com/theQRL/go-qrl/rlp"
)

const (
	lookupRequestLimit      = 3  // max requests against a single node during lookup
	findnodeResultLimit     = 16 // applies in FINDNODE handler
	totalNodesResponseLimit = 5  // applies in waitForNodes

	// recordCacheSize is the number of node records kept in memory beyond the
	// records in the node table. A record takes about 10 kB.
	recordCacheSize = 1000

	// fragmentTimeout is the time in which all fragments of a packet must arrive.
	fragmentTimeout = 1 * time.Second

	// maxFragmentBuffers is the number of packets that can be put together from
	// fragments at the same time. A packet has up to 10.5 kB.
	maxFragmentBuffers = 128
)

// codecV5 is implemented by v5wire.Codec (and testCodec).
//
// The UDPv5 transport is split into two objects: the codec object deals with
// encoding/decoding and with the handshake; the UDPv5 object handles higher-level concerns.
type codecV5 interface {
	// Encode encodes a packet.
	//
	// If the underlying type of 'p' is *v5wire.Whoareyou, a Whoareyou challenge packet is
	// encoded. If the 'challenge' parameter is non-nil, the packet is encoded as a
	// handshake message packet. Otherwise, the packet will be encoded as an ordinary
	// message packet.
	Encode(id qnode.ID, addr string, p v5wire.Packet, challenge *v5wire.Whoareyou) ([]byte, v5wire.Nonce, error)

	// EncodeFragments splits an encoded packet which is larger than a datagram into
	// fragment packets.
	EncodeFragments(id qnode.ID, fid v5wire.FragmentID, packet []byte) ([][]byte, error)

	// Decode decodes a packet. It returns a *v5wire.Unknown packet if decryption fails.
	// The *qnode.Node return value is non-nil when the input contains a handshake response.
	Decode(b []byte, addr string) (qnode.ID, *qnode.Node, v5wire.Packet, error)

	// CurrentChallenge returns the most recent WHOAREYOU challenge that was encoded to given node.
	// This will return a non-nil value if there is an active handshake attempt with the node, and nil otherwise.
	CurrentChallenge(id qnode.ID, addr string) *v5wire.Whoareyou
}

// UDPv5 is the implementation of the node discovery protocol.
//
// The protocol is Discovery v5 with post-quantum cryptography. It differs from Discovery
// v5 in three places, all of which follow from the size of the keys and signatures:
//
// A node record has about 4.7 kB and doesn't fit into a datagram. NODES responses
// therefore don't contain records. They contain the ID and the endpoint of each node,
// and the record is requested from the node itself when it is needed.
//
// The handshake can only be performed with the record of the other node, because the
// record contains the key that the session keys are agreed with. A node which is
// challenged by a node whose record it doesn't have requests the record first. The
// request repeats a value from the challenge, so a record is only ever sent to an
// address which is known to receive the packets sent to it.
//
// Handshake packets and records are larger than a datagram and are sent in fragments.
// Fragments carry an ID which is taken from the challenge of the handshake, and
// fragments are only collected for challenges that are open with the sender.
type UDPv5 struct {
	// static fields
	conn         UDPConn
	tab          *Table
	netrestrict  *netutil.Netlist
	priv         *nodekey.PrivateKey
	localNode    *qnode.LocalNode
	db           *qnode.DB
	log          log.Logger
	clock        mclock.Clock
	validSchemes qnr.IdentityScheme
	respTimeout  time.Duration

	// misc buffers used during message handling
	logcontext []any

	// talkreq handler registry
	talk *talkSystem

	// records contains node records received from the nodes themselves.
	records *lru.Cache[qnode.ID, *qnode.Node]

	// channels into dispatch
	packetInCh    chan ReadPacket
	readNextCh    chan struct{}
	callCh        chan *callV5
	callDoneCh    chan *callV5
	respTimeoutCh chan *callTimeout
	sendCh        chan sendRequest
	unhandled     chan<- ReadPacket

	// state of dispatch
	codec            codecV5
	activeCallByNode map[qnode.ID]*callV5
	activeCallByAuth map[v5wire.Nonce]*callV5
	callQueue        map[qnode.ID][]*callV5
	fragments        map[fragmentKey]*fragmentBuffer

	// shutdown stuff
	closeOnce      sync.Once
	closeCtx       context.Context
	cancelCloseCtx context.CancelFunc
	wg             sync.WaitGroup
}

type sendRequest struct {
	destID   qnode.ID
	destAddr *net.UDPAddr
	msg      v5wire.Packet
}

// callV5 represents a remote procedure call against another node.
type callV5 struct {
	id   qnode.ID
	addr *net.UDPAddr
	node *qnode.Node // This is required to perform handshakes.

	// refreshRecord makes the call perform a new handshake, in which the record of
	// the node is requested from it. When the call has succeeded, node is the node
	// with that record.
	refreshRecord bool

	packet       v5wire.Packet
	responseType byte // expected packet type of response
	reqid        []byte
	ch           chan v5wire.Packet // responses sent here
	err          chan error         // errors sent here

	// Valid for active calls only:
	nonce           v5wire.Nonce      // nonce of request packet
	handshakeCount  int               // # times we attempted handshake for this call
	challenge       *v5wire.Whoareyou // last sent handshake challenge
	recordRequested bool              // whether the record was requested with the challenge
	timeout         mclock.Timer
}

// fragmentKey identifies a packet which is being put together from fragments. There is
// one such packet for a node at a time.
type fragmentKey struct {
	id   qnode.ID
	addr string
}

// fragmentBuffer holds the fragments of a packet.
type fragmentBuffer struct {
	fid      v5wire.FragmentID
	parts    [][]byte
	received int
	created  mclock.AbsTime
}

// callTimeout is the response timeout event of a call.
type callTimeout struct {
	c     *callV5
	timer mclock.Timer
}

// ListenV5 listens on the given connection.
func ListenV5(conn UDPConn, ln *qnode.LocalNode, cfg Config) (*UDPv5, error) {
	t, err := newUDPv5(conn, ln, cfg)
	if err != nil {
		return nil, err
	}
	go t.tab.loop()
	t.wg.Add(2)
	go t.readLoop()
	go t.dispatch()
	return t, nil
}

// newUDPv5 creates a UDPv5 transport, but doesn't start any goroutines.
func newUDPv5(conn UDPConn, ln *qnode.LocalNode, cfg Config) (*UDPv5, error) {
	closeCtx, cancelCloseCtx := context.WithCancel(context.Background())
	cfg = cfg.withDefaults()
	t := &UDPv5{
		// static fields
		conn:         newMeteredConn(conn),
		localNode:    ln,
		db:           ln.Database(),
		netrestrict:  cfg.NetRestrict,
		priv:         cfg.PrivateKey,
		log:          cfg.Log,
		validSchemes: cfg.ValidSchemes,
		clock:        cfg.Clock,
		respTimeout:  cfg.V5RespTimeout,
		// channels into dispatch
		packetInCh:    make(chan ReadPacket, 1),
		readNextCh:    make(chan struct{}, 1),
		callCh:        make(chan *callV5),
		callDoneCh:    make(chan *callV5),
		sendCh:        make(chan sendRequest),
		respTimeoutCh: make(chan *callTimeout),
		unhandled:     cfg.Unhandled,
		records:       lru.NewCache[qnode.ID, *qnode.Node](recordCacheSize),
		// state of dispatch
		codec:            v5wire.NewCodec(ln, cfg.PrivateKey, cfg.Clock, cfg.V5ProtocolID),
		activeCallByNode: make(map[qnode.ID]*callV5),
		activeCallByAuth: make(map[v5wire.Nonce]*callV5),
		callQueue:        make(map[qnode.ID][]*callV5),
		fragments:        make(map[fragmentKey]*fragmentBuffer),
		// shutdown
		closeCtx:       closeCtx,
		cancelCloseCtx: cancelCloseCtx,
	}
	t.talk = newTalkSystem(t)
	tab, err := newMeteredTable(t, t.db, cfg)
	if err != nil {
		return nil, err
	}
	t.tab = tab
	return t, nil
}

// Self returns the local node record.
func (t *UDPv5) Self() *qnode.Node {
	return t.localNode.Node()
}

// Close shuts down packet processing.
func (t *UDPv5) Close() {
	t.closeOnce.Do(func() {
		t.cancelCloseCtx()
		t.conn.Close()
		t.talk.wait()
		t.wg.Wait()
		t.tab.close()
	})
}

// Ping sends a ping message to the given node.
func (t *UDPv5) Ping(n *qnode.Node) error {
	_, err := t.ping(n)
	return err
}

// Resolve searches for a specific node with the given ID and tries to get the most recent
// version of the node record for it. It returns n if the node could not be resolved.
func (t *UDPv5) Resolve(n *qnode.Node) *qnode.Node {
	if intable := t.tab.getNode(n.ID()); intable != nil && intable.Seq() > n.Seq() {
		n = intable
	}
	// Try asking directly. This works if the node is still responding on the endpoint we have.
	if n.UDP() != 0 {
		if resp, err := t.RequestQNR(n); err == nil {
			return resp
		}
	}
	// Otherwise do a network lookup. The lookup yields the endpoint that other
	// nodes know, and the record is requested from that endpoint.
	for _, rn := range t.newLookup(t.closeCtx, n.ID()).run() {
		if rn.ID() != n.ID() {
			continue
		}
		if resolved, err := t.resolveNode(rn); err == nil && resolved.Seq() > n.Seq() {
			return resolved
		}
	}
	return n
}

// resolveNode returns the given node with its record. Nodes which are learned from
// other nodes are known by ID and endpoint only. If the record of such a node is not
// known, it is requested from the node.
func (t *UDPv5) resolveNode(n *qnode.Node) (*qnode.Node, error) {
	if n.HasRecord() {
		return n, nil
	}
	if known := t.getNode(n.ID()); known != nil {
		return known, nil
	}
	return t.RequestQNR(n)
}

// resolveNodes returns the given nodes with their records. Nodes whose record can't
// be obtained are left out. The records are requested concurrently.
func (t *UDPv5) resolveNodes(nodes []*node) []*node {
	var (
		resolved = make([]*node, len(nodes))
		wg       sync.WaitGroup
	)
	for i, n := range nodes {
		if n.HasRecord() {
			resolved[i] = n
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			rn, err := t.resolveNode(unwrapNode(n))
			if err != nil {
				t.log.Trace("Can't get record of node", "id", n.ID(), "addr", n.addr(), "err", err)
				return
			}
			resolved[i] = &node{Node: *rn, addedAt: n.addedAt, livenessChecks: n.livenessChecks}
		}()
	}
	wg.Wait()
	return slices.DeleteFunc(resolved, func(n *node) bool { return n == nil })
}

// AllNodes returns all the nodes stored in the local table.
func (t *UDPv5) AllNodes() []*qnode.Node {
	t.tab.mutex.Lock()
	defer t.tab.mutex.Unlock()
	nodes := make([]*qnode.Node, 0)

	for _, b := range &t.tab.buckets {
		for _, n := range b.entries {
			nodes = append(nodes, unwrapNode(n))
		}
	}
	return nodes
}

// LocalNode returns the current local Node running the
// protocol.
func (t *UDPv5) LocalNode() *qnode.LocalNode {
	return t.localNode
}

// RegisterTalkHandler adds a handler for 'talk requests'. The handler function is called
// whenever a request for the given protocol is received and should return the response
// data or nil.
func (t *UDPv5) RegisterTalkHandler(protocol string, handler TalkRequestHandler) {
	t.talk.register(protocol, handler)
}

// TalkRequest sends a talk request to a node and waits for a response.
func (t *UDPv5) TalkRequest(n *qnode.Node, protocol string, request []byte) ([]byte, error) {
	req := &v5wire.TalkRequest{Protocol: protocol, Message: request}
	resp := t.callToNode(n, v5wire.TalkResponseMsg, req)
	defer t.callDone(resp)
	select {
	case respMsg := <-resp.ch:
		return respMsg.(*v5wire.TalkResponse).Message, nil
	case err := <-resp.err:
		return nil, err
	}
}

// TalkRequestToID sends a talk request to a node and waits for a response.
func (t *UDPv5) TalkRequestToID(id qnode.ID, addr *net.UDPAddr, protocol string, request []byte) ([]byte, error) {
	req := &v5wire.TalkRequest{Protocol: protocol, Message: request}
	resp := t.callToID(id, addr, v5wire.TalkResponseMsg, req)
	defer t.callDone(resp)
	select {
	case respMsg := <-resp.ch:
		return respMsg.(*v5wire.TalkResponse).Message, nil
	case err := <-resp.err:
		return nil, err
	}
}

// RandomNodes returns an iterator that finds random nodes in the DHT.
// The iterator returns nodes with their records. Nodes which don't answer
// the request for their record are not returned.
func (t *UDPv5) RandomNodes() qnode.Iterator {
	return newLookupIterator(t.closeCtx, t.newRandomLookup, t.resolveNodes)
}

// Lookup performs a recursive lookup for the given target.
// It returns the closest nodes to target, with their records. Nodes which
// don't answer the request for their record are not returned.
func (t *UDPv5) Lookup(target qnode.ID) []*qnode.Node {
	result := t.newLookup(t.closeCtx, target).run()
	return unwrapNodes(t.resolveNodes(wrapNodes(result)))
}

// lookupRandom looks up a random target.
// This is needed to satisfy the transport interface.
func (t *UDPv5) lookupRandom() []*qnode.Node {
	return t.newRandomLookup(t.closeCtx).run()
}

// lookupSelf looks up our own node ID.
// This is needed to satisfy the transport interface.
func (t *UDPv5) lookupSelf() []*qnode.Node {
	return t.newLookup(t.closeCtx, t.Self().ID()).run()
}

func (t *UDPv5) newRandomLookup(ctx context.Context) *lookup {
	var target qnode.ID
	crand.Read(target[:])
	return t.newLookup(ctx, target)
}

func (t *UDPv5) newLookup(ctx context.Context, target qnode.ID) *lookup {
	return newLookup(ctx, t.tab, target, func(n *node) ([]*node, error) {
		return t.lookupWorker(n, target)
	})
}

// lookupWorker performs FINDNODE calls against a single node during lookup.
func (t *UDPv5) lookupWorker(destNode *node, target qnode.ID) ([]*node, error) {
	var (
		dists = lookupDistances(target, destNode.ID())
		nodes = nodesByDistance{target: target}
		err   error
	)
	var r []*qnode.Node
	r, err = t.findnode(unwrapNode(destNode), dists)
	if errors.Is(err, errClosed) {
		return nil, err
	}
	for _, n := range r {
		if n.ID() != t.Self().ID() {
			nodes.push(wrapNode(n), findnodeResultLimit)
		}
	}
	return nodes.entries, err
}

// lookupDistances computes the distance parameter for FINDNODE calls to dest.
// It chooses distances adjacent to logdist(target, dest), e.g. for a target
// with logdist(target, dest) = 511 the result is [511, 512, 510].
func lookupDistances(target, dest qnode.ID) (dists []uint) {
	td := qnode.LogDist(target, dest)
	dists = append(dists, uint(td))
	for i := 1; len(dists) < lookupRequestLimit; i++ {
		if td+i <= hashBits {
			dists = append(dists, uint(td+i))
		}
		if td-i > 0 {
			dists = append(dists, uint(td-i))
		}
	}
	return dists
}

// ping calls PING on a node and waits for a PONG response.
func (t *UDPv5) ping(n *qnode.Node) (uint64, error) {
	req := &v5wire.Ping{QNRSeq: t.localNode.Node().Seq()}
	resp := t.callToNode(n, v5wire.PongMsg, req)
	defer t.callDone(resp)

	select {
	case pong := <-resp.ch:
		// The time of the pong makes the node a candidate for seeding the table
		// from the database.
		t.db.UpdateLastPongReceived(n.ID(), n.IP(), time.Now())
		return pong.(*v5wire.Pong).QNRSeq, nil
	case err := <-resp.err:
		return 0, err
	}
}

// RequestQNR requests n's record.
//
// The record is requested from the node at the endpoint of n in a new handshake, and
// the handshake is completed with a PING. A record which RequestQNR returns therefore
// comes from a node which holds the key of the record.
func (t *UDPv5) RequestQNR(n *qnode.Node) (*qnode.Node, error) {
	addr := &net.UDPAddr{IP: n.IP(), Port: n.UDP()}
	c := &callV5{id: n.ID(), addr: addr, refreshRecord: true}
	t.initCall(c, v5wire.PongMsg, &v5wire.Ping{QNRSeq: t.localNode.Node().Seq()})
	defer t.callDone(c)

	select {
	case <-c.ch:
		// The call has replaced c.node with the node of the received record.
		if c.node == nil || !c.node.HasRecord() {
			return nil, errors.New("no record received")
		}
		if err := t.checkNodeAddr(addr.IP, c.node); err != nil {
			return nil, err
		}
		return c.node, nil
	case err := <-c.err:
		return nil, err
	}
}

// requestRecord returns the record of n with the given sequence number, or a later
// one. It is requested from the node if it is not known.
func (t *UDPv5) requestRecord(n *qnode.Node, seq uint64) (*qnode.Node, error) {
	if known := t.getNode(n.ID()); known != nil && known.Seq() >= seq {
		return known, nil
	}
	return t.RequestQNR(n)
}

// findnode calls FINDNODE on a node and waits for responses.
func (t *UDPv5) findnode(n *qnode.Node, distances []uint) ([]*qnode.Node, error) {
	resp := t.callToNode(n, v5wire.NodesMsg, &v5wire.Findnode{Distances: distances})
	return t.waitForNodes(resp, distances)
}

// waitForNodes waits for NODES responses to the given call.
func (t *UDPv5) waitForNodes(c *callV5, distances []uint) ([]*qnode.Node, error) {
	defer t.callDone(c)

	var (
		nodes           []*qnode.Node
		seen            = make(map[qnode.ID]struct{})
		received, total = 0, -1
	)
	for {
		select {
		case responseP := <-c.ch:
			response := responseP.(*v5wire.Nodes)
			for _, entry := range response.Nodes {
				node, err := t.verifyResponseNode(c, entry, distances, seen)
				if err != nil {
					t.log.Debug("Invalid node in "+response.Name(), "id", c.id, "err", err)
					continue
				}
				nodes = append(nodes, node)
			}
			if total == -1 {
				total = min(int(response.RespCount), totalNodesResponseLimit)
			}
			if received++; received >= total {
				return nodes, nil
			}
		case err := <-c.err:
			return nodes, err
		}
	}
}

// verifyResponseNode checks validity of a node in a NODES response.
//
// The response gives the ID and the endpoint of the node. If the record of the node is
// known, and is not older than the record the sender of the response has, the returned
// node has that record. Otherwise it has none.
func (t *UDPv5) verifyResponseNode(c *callV5, e *v5wire.NodeEntry, distances []uint, seen map[qnode.ID]struct{}) (*qnode.Node, error) {
	if e == nil {
		return nil, errors.New("empty entry")
	}
	if len(e.IP) != net.IPv4len && len(e.IP) != net.IPv6len {
		return nil, errors.New("invalid IP")
	}
	node := qnode.NewUnsigned(e.ID, e.IP, int(e.TCP), int(e.UDP))
	if err := t.checkNodeAddr(c.addr.IP, node); err != nil {
		return nil, err
	}
	if distances != nil {
		nd := qnode.LogDist(c.id, node.ID())
		if !slices.Contains(distances, uint(nd)) {
			return nil, errors.New("does not match any requested distance")
		}
	}
	if _, ok := seen[node.ID()]; ok {
		return nil, errors.New("duplicate node")
	}
	seen[node.ID()] = struct{}{}

	if known := t.getNode(e.ID); known != nil && known.Seq() >= e.Seq && t.checkNodeAddr(c.addr.IP, known) == nil {
		return known, nil
	}
	return node, nil
}

// checkNodeAddr checks that the endpoint of a node record received from sender is
// acceptable for use in the table.
func (t *UDPv5) checkNodeAddr(sender net.IP, node *qnode.Node) error {
	if err := netutil.CheckRelayIP(sender, node.IP()); err != nil {
		return err
	}
	if t.netrestrict != nil && !t.netrestrict.Contains(node.IP()) {
		return errors.New("not contained in netrestrict list")
	}
	if node.UDP() <= 1024 {
		return errLowPort
	}
	return nil
}

// callToNode sends the given call and sets up a handler for response packets (of message
// type responseType). Responses are dispatched to the call's response channel.
func (t *UDPv5) callToNode(n *qnode.Node, responseType byte, req v5wire.Packet) *callV5 {
	addr := &net.UDPAddr{IP: n.IP(), Port: n.UDP()}
	c := &callV5{id: n.ID(), addr: addr, node: n}
	t.initCall(c, responseType, req)
	return c
}

// callToID is like callToNode, but for cases where the node record is not available.
func (t *UDPv5) callToID(id qnode.ID, addr *net.UDPAddr, responseType byte, req v5wire.Packet) *callV5 {
	c := &callV5{id: id, addr: addr}
	t.initCall(c, responseType, req)
	return c
}

func (t *UDPv5) initCall(c *callV5, responseType byte, packet v5wire.Packet) {
	c.packet = packet
	c.responseType = responseType
	c.reqid = make([]byte, 8)
	c.ch = make(chan v5wire.Packet, 1)
	c.err = make(chan error, 1)
	// Assign request ID.
	crand.Read(c.reqid)
	packet.SetRequestID(c.reqid)
	// Send call to dispatch.
	select {
	case t.callCh <- c:
	case <-t.closeCtx.Done():
		c.err <- errClosed
	}
}

// callDone tells dispatch that the active call is done.
func (t *UDPv5) callDone(c *callV5) {
	// This needs a loop because further responses may be incoming until the
	// send to callDoneCh has completed. Such responses need to be discarded
	// in order to avoid blocking the dispatch loop.
	for {
		select {
		case <-c.ch:
			// late response, discard.
		case <-c.err:
			// late error, discard.
		case t.callDoneCh <- c:
			return
		case <-t.closeCtx.Done():
			return
		}
	}
}

// dispatch runs in its own goroutine, handles incoming packets and deals with calls.
//
// For any destination node there is at most one 'active call', stored in the t.activeCall*
// maps. A call is made active when it is sent. The active call can be answered by a
// matching response, in which case c.ch receives the response; or by timing out, in which case
// c.err receives the error. When the function that created the call signals the active
// call is done through callDone, the next call from the call queue is started.
//
// Calls may also be answered by a WHOAREYOU packet referencing the call packet's authTag.
// When that happens the call is simply re-sent to complete the handshake. We allow one
// handshake attempt per call.
func (t *UDPv5) dispatch() {
	defer t.wg.Done()

	// Arm first read.
	t.readNextCh <- struct{}{}

	for {
		select {
		case c := <-t.callCh:
			t.callQueue[c.id] = append(t.callQueue[c.id], c)
			t.sendNextCall(c.id)

		case ct := <-t.respTimeoutCh:
			active := t.activeCallByNode[ct.c.id]
			if ct.c == active && ct.timer == active.timeout {
				ct.c.err <- errTimeout
			}

		case c := <-t.callDoneCh:
			active := t.activeCallByNode[c.id]
			if active != c {
				panic("BUG: callDone for inactive call")
			}
			c.timeout.Stop()
			delete(t.activeCallByAuth, c.nonce)
			delete(t.activeCallByNode, c.id)
			t.sendNextCall(c.id)

		case r := <-t.sendCh:
			t.send(r.destID, r.destAddr, r.msg, nil)

		case p := <-t.packetInCh:
			t.handlePacket(p.Data, p.Addr)
			// Arm next read.
			t.readNextCh <- struct{}{}

		case <-t.closeCtx.Done():
			close(t.readNextCh)
			clear(t.fragments)
			for id, queue := range t.callQueue {
				for _, c := range queue {
					c.err <- errClosed
				}
				delete(t.callQueue, id)
			}
			for id, c := range t.activeCallByNode {
				c.err <- errClosed
				delete(t.activeCallByNode, id)
				delete(t.activeCallByAuth, c.nonce)
			}
			return
		}
	}
}

// startResponseTimeout sets the response timer for a call.
func (t *UDPv5) startResponseTimeout(c *callV5) {
	if c.timeout != nil {
		c.timeout.Stop()
	}
	var (
		timer mclock.Timer
		done  = make(chan struct{})
	)
	timer = t.clock.AfterFunc(t.respTimeout, func() {
		<-done
		select {
		case t.respTimeoutCh <- &callTimeout{c, timer}:
		case <-t.closeCtx.Done():
		}
	})
	c.timeout = timer
	close(done)
}

// sendNextCall sends the next call in the call queue if there is no active call.
func (t *UDPv5) sendNextCall(id qnode.ID) {
	queue := t.callQueue[id]
	if len(queue) == 0 || t.activeCallByNode[id] != nil {
		return
	}
	t.activeCallByNode[id] = queue[0]
	t.sendCall(t.activeCallByNode[id])
	if len(queue) == 1 {
		delete(t.callQueue, id)
	} else {
		copy(queue, queue[1:])
		t.callQueue[id] = queue[:len(queue)-1]
	}
}

// sendCall encodes and sends a request packet to the call's recipient node.
// This performs a handshake if needed.
func (t *UDPv5) sendCall(c *callV5) {
	// The call might have a nonce from a previous handshake attempt. Remove the entry for
	// the old nonce because we're about to generate a new nonce for this call.
	if c.nonce != (v5wire.Nonce{}) {
		delete(t.activeCallByAuth, c.nonce)
	}

	packet := c.packet
	if c.refreshRecord && c.challenge == nil {
		// The record can only be requested in a handshake. A record request
		// without challenge is sent as a packet which makes the node start one,
		// also when there is a session with the node.
		packet = &v5wire.RecordRequest{}
	}
	newNonce, _ := t.send(c.id, c.addr, packet, c.challenge)
	c.nonce = newNonce
	t.activeCallByAuth[newNonce] = c
	t.startResponseTimeout(c)
}

// sendResponse sends a response packet to the given node.
// This doesn't trigger a handshake even if no keys are available.
func (t *UDPv5) sendResponse(toID qnode.ID, toAddr *net.UDPAddr, packet v5wire.Packet) error {
	_, err := t.send(toID, toAddr, packet, nil)
	return err
}

func (t *UDPv5) sendFromAnotherThread(toID qnode.ID, toAddr *net.UDPAddr, packet v5wire.Packet) {
	select {
	case t.sendCh <- sendRequest{toID, toAddr, packet}:
	case <-t.closeCtx.Done():
	}
}

// send sends a packet to the given node.
func (t *UDPv5) send(toID qnode.ID, toAddr *net.UDPAddr, packet v5wire.Packet, c *v5wire.Whoareyou) (v5wire.Nonce, error) {
	addr := toAddr.String()
	t.logcontext = append(t.logcontext[:0], "id", toID, "addr", addr)
	t.logcontext = packet.AppendLogInfo(t.logcontext)

	enc, nonce, err := t.codec.Encode(toID, addr, packet, c)
	if err != nil {
		t.logcontext = append(t.logcontext, "err", err)
		t.log.Warn(">> "+packet.Name(), t.logcontext...)
		return nonce, err
	}

	if len(enc) > maxPacketSize {
		err = t.sendFragments(toID, toAddr, enc, c)
	} else {
		_, err = t.conn.WriteToUDP(enc, toAddr)
	}
	t.log.Trace(">> "+packet.Name(), t.logcontext...)
	return nonce, err
}

var errPacketTooLarge = errors.New("packet too large for a datagram and not part of a handshake")

// sendFragments sends a packet which is too large for a datagram. Only the packets
// of a handshake can be this large: the handshake packet itself, which answers the
// challenge c, and the node record, which is sent to a node that was challenged. The
// fragments are marked with the ID of the challenge.
func (t *UDPv5) sendFragments(toID qnode.ID, toAddr *net.UDPAddr, enc []byte, c *v5wire.Whoareyou) error {
	if c == nil {
		c = t.codec.CurrentChallenge(toID, toAddr.String())
	}
	if c == nil {
		return errPacketTooLarge
	}
	fragments, err := t.codec.EncodeFragments(toID, c.FragmentID(), enc)
	if err != nil {
		return err
	}
	for _, f := range fragments {
		if _, err := t.conn.WriteToUDP(f, toAddr); err != nil {
			return err
		}
	}
	return nil
}

// addFragment handles a fragment packet. It returns the complete packet when f is
// the last fragment that was missing, and nil otherwise.
func (t *UDPv5) addFragment(f *v5wire.Fragment, fromID qnode.ID, fromAddr *net.UDPAddr) []byte {
	if !t.expectsFragments(f.ID, fromID, fromAddr) {
		t.log.Debug("Unexpected "+f.Name(), "id", fromID, "addr", fromAddr)
		return nil
	}
	var (
		key = fragmentKey{fromID, fromAddr.String()}
		now = t.clock.Now()
		buf = t.fragments[key]
	)
	if buf != nil && (buf.fid != f.ID || now.Sub(buf.created) > fragmentTimeout) {
		// The fragments in the buffer belong to an earlier handshake.
		delete(t.fragments, key)
		buf = nil
	}
	if buf == nil {
		if len(t.fragments) >= maxFragmentBuffers {
			for k, b := range t.fragments {
				if now.Sub(b.created) > fragmentTimeout {
					delete(t.fragments, k)
				}
			}
		}
		if len(t.fragments) >= maxFragmentBuffers {
			t.log.Debug("Too many fragmented packets, dropping "+f.Name(), "id", fromID, "addr", fromAddr)
			return nil
		}
		buf = &fragmentBuffer{fid: f.ID, parts: make([][]byte, f.Count), created: now}
		t.fragments[key] = buf
	}
	if int(f.Count) != len(buf.parts) || buf.parts[f.Index] != nil {
		return nil // inconsistent or duplicate fragment
	}
	buf.parts[f.Index] = f.Data
	if buf.received++; buf.received < len(buf.parts) {
		return nil
	}
	delete(t.fragments, key)
	return bytes.Join(buf.parts, nil)
}

// expectsFragments reports whether a packet in fragments is expected from the given
// node. This is the case in a handshake with the node, and the fragments must carry
// the ID of the challenge of that handshake.
func (t *UDPv5) expectsFragments(fid v5wire.FragmentID, fromID qnode.ID, fromAddr *net.UDPAddr) bool {
	// The node was sent a challenge, and answers it with a handshake packet.
	if c := t.codec.CurrentChallenge(fromID, fromAddr.String()); c != nil && c.FragmentID() == fid {
		return true
	}
	// The node has sent a challenge, and was asked for its record.
	c := t.activeCallByNode[fromID]
	return c != nil && c.recordRequested && c.challenge.FragmentID() == fid && sameEndpoint(c.addr, fromAddr)
}

func sameEndpoint(a, b *net.UDPAddr) bool {
	return a.IP.Equal(b.IP) && a.Port == b.Port
}

// readLoop runs in its own goroutine and reads packets from the network.
func (t *UDPv5) readLoop() {
	defer t.wg.Done()

	buf := make([]byte, maxPacketSize)
	for range t.readNextCh {
		nbytes, from, err := t.conn.ReadFromUDP(buf)
		if netutil.IsTemporaryError(err) {
			// Ignore temporary read errors.
			t.log.Debug("Temporary UDP read error", "err", err)
			continue
		} else if err != nil {
			// Shut down the loop for permanent errors.
			if !errors.Is(err, io.EOF) {
				t.log.Debug("UDP read error", "err", err)
			}
			return
		}
		t.dispatchReadPacket(from, buf[:nbytes])
	}
}

// dispatchReadPacket sends a packet into the dispatch loop.
func (t *UDPv5) dispatchReadPacket(from *net.UDPAddr, content []byte) bool {
	select {
	case t.packetInCh <- ReadPacket{content, from}:
		return true
	case <-t.closeCtx.Done():
		return false
	}
}

// handlePacket decodes and processes an incoming packet from the network.
func (t *UDPv5) handlePacket(rawpacket []byte, fromAddr *net.UDPAddr) error {
	addr := fromAddr.String()
	fromID, fromNode, packet, err := t.codec.Decode(rawpacket, addr)
	if err != nil {
		if t.unhandled != nil && v5wire.IsInvalidHeader(err) {
			// The packet seems unrelated to discv5, send it to the next protocol.
			// t.log.Trace("Unhandled discv5 packet", "id", fromID, "addr", addr, "err", err)
			up := ReadPacket{Data: make([]byte, len(rawpacket)), Addr: fromAddr}
			copy(up.Data, rawpacket)
			t.unhandled <- up
			return nil
		}
		t.log.Debug("Bad discv5 packet", "id", fromID, "addr", addr, "err", err)
		return err
	}
	if f, ok := packet.(*v5wire.Fragment); ok {
		// Put the fragments together. The complete packet is processed as if it
		// had arrived in one piece.
		rawpacket = t.addFragment(f, fromID, fromAddr)
		if rawpacket == nil {
			return nil
		}
		fromID, fromNode, packet, err = t.codec.Decode(rawpacket, addr)
		if err == nil && packet.Kind() == v5wire.FragmentPacket {
			err = errors.New("fragment in fragments")
		}
		if err != nil {
			t.log.Debug("Bad discv5 packet", "id", fromID, "addr", addr, "err", err)
			return err
		}
	}
	if fromNode != nil {
		// Handshake succeeded. Keep the record for handshakes with the node.
		if fromNode.HasRecord() {
			t.records.Add(fromNode.ID(), fromNode)
		}
		// Add to table if the record's endpoint is acceptable.
		if err := t.checkNodeAddr(fromAddr.IP, fromNode); err != nil {
			t.log.Debug("Ignoring handshake record", "id", fromID, "addr", addr, "err", err)
		} else {
			t.tab.addSeenNode(wrapNode(fromNode))
		}
	}
	if packet.Kind() != v5wire.WhoareyouPacket {
		// WHOAREYOU logged separately to report errors.
		t.logcontext = append(t.logcontext[:0], "id", fromID, "addr", addr)
		t.logcontext = packet.AppendLogInfo(t.logcontext)
		t.log.Trace("<< "+packet.Name(), t.logcontext...)
	}
	t.handle(packet, fromID, fromAddr)
	return nil
}

// handleCallResponse dispatches a response packet to the call waiting for it.
func (t *UDPv5) handleCallResponse(fromID qnode.ID, fromAddr *net.UDPAddr, p v5wire.Packet) bool {
	ac := t.activeCallByNode[fromID]
	if ac == nil || !bytes.Equal(p.RequestID(), ac.reqid) {
		t.log.Debug(fmt.Sprintf("Unsolicited/late %s response", p.Name()), "id", fromID, "addr", fromAddr)
		return false
	}
	if !fromAddr.IP.Equal(ac.addr.IP) || fromAddr.Port != ac.addr.Port {
		t.log.Debug(fmt.Sprintf("%s from wrong endpoint", p.Name()), "id", fromID, "addr", fromAddr)
		return false
	}
	if p.Kind() != ac.responseType {
		t.log.Debug(fmt.Sprintf("Wrong discv5 response type %s", p.Name()), "id", fromID, "addr", fromAddr)
		return false
	}
	t.startResponseTimeout(ac)
	ac.ch <- p
	return true
}

// getNode looks for a node record in table, record cache and database.
// The returned node has a record. Nodes which are known without record are not
// returned.
func (t *UDPv5) getNode(id qnode.ID) *qnode.Node {
	var best *qnode.Node
	if n := t.tab.getNode(id); n != nil && n.HasRecord() {
		best = n
	}
	if n, ok := t.records.Get(id); ok && (best == nil || n.Seq() > best.Seq()) {
		best = n
	}
	if best != nil {
		return best
	}
	if n := t.localNode.Database().Node(id); n != nil && n.HasRecord() {
		return n
	}
	return nil
}

// handle processes incoming packets according to their message type.
func (t *UDPv5) handle(p v5wire.Packet, fromID qnode.ID, fromAddr *net.UDPAddr) {
	switch p := p.(type) {
	case *v5wire.Unknown:
		t.handleUnknown(p, fromID, fromAddr)
	case *v5wire.Whoareyou:
		t.handleWhoareyou(p, fromID, fromAddr)
	case *v5wire.RecordRequest:
		t.handleRecordRequest(p, fromID, fromAddr)
	case *v5wire.Record:
		t.handleRecord(p, fromAddr)
	case *v5wire.Ping:
		t.handlePing(p, fromID, fromAddr)
	case *v5wire.Pong:
		if t.handleCallResponse(fromID, fromAddr, p) {
			t.localNode.UDPEndpointStatement(fromAddr, &net.UDPAddr{IP: p.ToIP, Port: int(p.ToPort)})
		}
	case *v5wire.Findnode:
		t.handleFindnode(p, fromID, fromAddr)
	case *v5wire.Nodes:
		t.handleCallResponse(fromID, fromAddr, p)
	case *v5wire.TalkRequest:
		t.talk.handleRequest(fromID, fromAddr, p)
	case *v5wire.TalkResponse:
		t.handleCallResponse(fromID, fromAddr, p)
	}
}

// handleUnknown initiates a handshake by responding with WHOAREYOU.
func (t *UDPv5) handleUnknown(p *v5wire.Unknown, fromID qnode.ID, fromAddr *net.UDPAddr) {
	currentChallenge := t.codec.CurrentChallenge(fromID, fromAddr.String())
	if currentChallenge != nil {
		// This case happens when the sender issues multiple concurrent requests.
		// Since we only support one in-progress handshake at a time, we need to tell
		// them which handshake attempt they need to complete. We tell them to use the
		// existing handshake attempt since the response to that one might still be in
		// transit.
		t.log.Debug("Repeating discv5 handshake challenge", "id", fromID, "addr", fromAddr)
		t.sendResponse(fromID, fromAddr, currentChallenge)
		return
	}

	// Send a fresh challenge.
	challenge := &v5wire.Whoareyou{Nonce: p.Nonce}
	crand.Read(challenge.IDNonce[:])
	if n := t.getNode(fromID); n != nil {
		challenge.Node = n
		challenge.RecordSeq = n.Seq()
	}
	t.sendResponse(fromID, fromAddr, challenge)
}

var (
	errChallengeNoCall = errors.New("no matching call")
	errChallengeTwice  = errors.New("second handshake")
)

// handleWhoareyou resends the active call as a handshake packet.
// If the record of the node is not known, the record is requested first.
func (t *UDPv5) handleWhoareyou(p *v5wire.Whoareyou, fromID qnode.ID, fromAddr *net.UDPAddr) {
	c, err := t.matchWithCall(fromID, p.Nonce)
	if err != nil {
		t.log.Debug("Invalid "+p.Name(), "addr", fromAddr, "err", err)
		return
	}
	t.log.Trace("<< "+p.Name(), "id", c.id, "addr", fromAddr)
	c.handshakeCount++
	c.challenge = p

	// The handshake is performed with the key in the record of the node.
	node := c.node
	if c.refreshRecord {
		node = nil
	} else if node == nil || !node.HasRecord() {
		node = t.getNode(c.id)
	}
	if node == nil {
		// The record packet which answers the request repeats its nonce.
		c.recordRequested = true
		delete(t.activeCallByAuth, c.nonce)
		c.nonce, _ = t.send(c.id, c.addr, &v5wire.RecordRequest{}, p)
		t.activeCallByAuth[c.nonce] = c
		t.startResponseTimeout(c)
		return
	}
	// Resend the call that was answered by WHOAREYOU.
	c.node = node
	p.Node = node
	t.sendCall(c)
}

// handleRecordRequest sends the local node record. The codec has checked that the
// request answers a challenge which was sent to the node, and that it is the first
// request to do so.
func (t *UDPv5) handleRecordRequest(p *v5wire.RecordRequest, fromID qnode.ID, fromAddr *net.UDPAddr) {
	t.sendResponse(fromID, fromAddr, &v5wire.Record{Nonce: p.Nonce})
}

// handleRecord continues the handshake of the call which requested the record.
//
// The packet is not authenticated. It is accepted if it repeats the nonce of the record
// request and contains a valid record of the node that was called. Anything else is
// ignored, and the call goes on waiting: a packet from somebody else must not end it.
func (t *UDPv5) handleRecord(p *v5wire.Record, fromAddr *net.UDPAddr) {
	// Look for the call before verifying the signature, to do that work only for
	// records which were asked for.
	c := t.activeCallByAuth[p.Nonce]
	if c == nil || !c.recordRequested || !sameEndpoint(c.addr, fromAddr) {
		t.log.Debug("Unsolicited "+p.Name(), "addr", fromAddr)
		return
	}
	n, err := qnode.New(t.validSchemes, p.Record)
	if err != nil {
		t.log.Debug("Invalid "+p.Name(), "id", c.id, "addr", fromAddr, "err", err)
		return
	}
	if n.ID() != c.id {
		t.log.Debug(p.Name()+" of another node", "id", c.id, "addr", fromAddr, "record", n.ID())
		return
	}
	t.log.Trace("<< "+p.Name(), "id", c.id, "addr", fromAddr, "seq", n.Seq())
	t.records.Add(c.id, n)

	// Send the call as a handshake packet, which answers the challenge.
	c.recordRequested = false
	c.node = n
	c.challenge.Node = n
	t.sendCall(c)
}

// matchWithCall checks whether a handshake attempt matches the active call.
func (t *UDPv5) matchWithCall(fromID qnode.ID, nonce v5wire.Nonce) (*callV5, error) {
	c := t.activeCallByAuth[nonce]
	if c == nil {
		return nil, errChallengeNoCall
	}
	if c.handshakeCount > 0 {
		return nil, errChallengeTwice
	}
	return c, nil
}

// handlePing sends a PONG response.
func (t *UDPv5) handlePing(p *v5wire.Ping, fromID qnode.ID, fromAddr *net.UDPAddr) {
	remoteIP := fromAddr.IP
	// Handle IPv4 mapped IPv6 addresses in the event the local node is binded
	// to an ipv6 interface.
	if remoteIP.To4() != nil {
		remoteIP = remoteIP.To4()
	}
	t.sendResponse(fromID, fromAddr, &v5wire.Pong{
		ReqID:  p.ReqID,
		ToIP:   remoteIP,
		ToPort: uint16(fromAddr.Port),
		QNRSeq: t.localNode.Node().Seq(),
	})
}

// handleFindnode returns nodes to the requester.
func (t *UDPv5) handleFindnode(p *v5wire.Findnode, fromID qnode.ID, fromAddr *net.UDPAddr) {
	nodes := t.collectTableNodes(fromAddr.IP, p.Distances, findnodeResultLimit)
	for _, resp := range packNodes(p.ReqID, nodes) {
		t.sendResponse(fromID, fromAddr, resp)
	}
}

// collectTableNodes creates a FINDNODE result set for the given distances.
func (t *UDPv5) collectTableNodes(rip net.IP, distances []uint, limit int) []*qnode.Node {
	var bn []*qnode.Node
	var nodes []*qnode.Node
	var processed = make(map[uint]struct{})
	for _, dist := range distances {
		// Reject duplicate / invalid distances.
		_, seen := processed[dist]
		if seen || dist > uint(hashBits) {
			continue
		}
		processed[dist] = struct{}{}

		checkLive := !t.tab.cfg.NoFindnodeLivenessCheck
		for _, n := range t.tab.appendBucketNodes(dist, bn[:0], checkLive) {
			// Apply some pre-checks to avoid sending invalid nodes.
			// Note liveness is checked by appendLiveNodes.
			if netutil.CheckRelayIP(rip, n.IP()) != nil {
				continue
			}
			nodes = append(nodes, n)
			if len(nodes) >= limit {
				return nodes
			}
		}
	}
	return nodes
}

// packNodes creates NODES response packets for the given node list.
func packNodes(reqid []byte, nodes []*qnode.Node) []*v5wire.Nodes {
	if len(nodes) == 0 {
		return []*v5wire.Nodes{{ReqID: reqid, RespCount: 1}}
	}

	// This limit represents the available space for nodes in output packets. Maximum
	// packet size is 1280, and out of this ~120 bytes will be taken up by the packet
	// frame. So limiting to 1000 bytes here leaves 160 bytes for other fields of the
	// NODES message, which is a lot. An entry takes 80 to 100 bytes, so a packet
	// holds 10 to 12 nodes.
	const sizeLimit = 1000

	var resp []*v5wire.Nodes
	for len(nodes) > 0 {
		p := &v5wire.Nodes{ReqID: reqid}
		size := 0
		for len(nodes) > 0 {
			e := &v5wire.NodeEntry{
				ID:  nodes[0].ID(),
				IP:  nodes[0].IP(),
				UDP: uint16(nodes[0].UDP()),
				TCP: uint16(nodes[0].TCP()),
				Seq: nodes[0].Seq(),
			}
			if size += rlp.IntSize(e.Seq) + len(e.ID) + len(e.IP) + 12; size > sizeLimit {
				break
			}
			p.Nodes = append(p.Nodes, e)
			nodes = nodes[1:]
		}
		resp = append(resp, p)
	}
	for _, msg := range resp {
		msg.RespCount = uint8(len(resp))
	}
	return resp
}
