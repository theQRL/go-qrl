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

package discover

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/discover/v5wire"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
)

var nullNode *qnode.Node

func init() {
	var r qnr.Record
	r.Set(qnr.IP{0, 0, 0, 0})
	nullNode = qnode.SignNull(&r, qnode.ID{})
}

func newTestTable(t transport) (*Table, *qnode.DB) {
	cfg := Config{}
	db, _ := qnode.OpenDB("")
	tab, _ := newTable(t, db, cfg)
	go tab.loop()
	return tab, db
}

// nodeAtDistance creates a node for which qnode.LogDist(base, n.id) == ld.
func nodeAtDistance(base qnode.ID, ld int, ip net.IP) *node {
	var r qnr.Record
	r.Set(qnr.IP(ip))
	r.Set(qnr.UDP(30303))
	return wrapNode(qnode.SignNull(&r, idAtDistance(base, ld)))
}

// nodesAtDistance creates n nodes for which qnode.LogDist(base, node.ID()) == ld.
func nodesAtDistance(base qnode.ID, ld int, n int) []*qnode.Node {
	results := make([]*qnode.Node, n)
	for i := range results {
		results[i] = unwrapNode(nodeAtDistance(base, ld, intIP(i)))
	}
	return results
}

// nodesToEntries creates the entries of a NODES response for the given nodes.
func nodesToEntries(nodes []*qnode.Node) []*v5wire.NodeEntry {
	entries := make([]*v5wire.NodeEntry, len(nodes))
	for i, n := range nodes {
		entries[i] = &v5wire.NodeEntry{ID: n.ID(), IP: n.IP(), UDP: uint16(n.UDP()), TCP: uint16(n.TCP()), Seq: n.Seq()}
	}
	return entries
}

// idAtDistance returns a random hash such that qnode.LogDist(a, b) == n
func idAtDistance(a qnode.ID, n int) (b qnode.ID) {
	if n == 0 {
		return a
	}
	// flip bit at position n, fill the rest with random bits
	b = a
	pos := len(a) - n/8 - 1
	bit := byte(0x01) << (byte(n%8) - 1)
	if bit == 0 {
		pos++
		bit = 0x80
	}
	b[pos] = a[pos]&^bit | ^a[pos]&bit // TODO: randomize end bits
	for i := pos + 1; i < len(a); i++ {
		b[i] = byte(rand.Intn(255))
	}
	return b
}

func intIP(i int) net.IP {
	return net.IP{byte(i), 0, 2, byte(i)}
}

// fillBucket inserts nodes into the given bucket until it is full.
func fillBucket(tab *Table, n *node) (last *node) {
	ld := qnode.LogDist(tab.self().ID(), n.ID())
	b := tab.bucket(n.ID())
	for len(b.entries) < bucketSize {
		b.entries = append(b.entries, nodeAtDistance(tab.self().ID(), ld, intIP(ld)))
	}
	return b.entries[bucketSize-1]
}

// fillTable adds nodes the table to the end of their corresponding bucket
// if the bucket is not full. The caller must not hold tab.mutex.
func fillTable(tab *Table, nodes []*node, setLive bool) {
	for _, n := range nodes {
		if setLive {
			n.livenessChecks = 1
		}
		tab.addSeenNode(n)
	}
}

type pingRecorder struct {
	mu           sync.Mutex
	dead, pinged map[qnode.ID]bool
	records      map[qnode.ID]*qnode.Node
	n            *qnode.Node
}

func newPingRecorder() *pingRecorder {
	var r qnr.Record
	r.Set(qnr.IP{0, 0, 0, 0})
	n := qnode.SignNull(&r, qnode.ID{})

	return &pingRecorder{
		dead:    make(map[qnode.ID]bool),
		pinged:  make(map[qnode.ID]bool),
		records: make(map[qnode.ID]*qnode.Node),
		n:       n,
	}
}

// updateRecord updates a node record. Future calls to ping and
// requestRecord will return this record.
func (t *pingRecorder) updateRecord(n *qnode.Node) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.records[n.ID()] = n
}

// Stubs to satisfy the transport interface.
func (t *pingRecorder) Self() *qnode.Node           { return nullNode }
func (t *pingRecorder) lookupSelf() []*qnode.Node   { return nil }
func (t *pingRecorder) lookupRandom() []*qnode.Node { return nil }

// ping simulates a ping request.
func (t *pingRecorder) ping(n *qnode.Node) (seq uint64, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.pinged[n.ID()] = true
	if t.dead[n.ID()] {
		return 0, errTimeout
	}
	if t.records[n.ID()] != nil {
		seq = t.records[n.ID()].Seq()
	}
	return seq, nil
}

// requestRecord simulates a QNR request.
func (t *pingRecorder) requestRecord(n *qnode.Node, seq uint64) (*qnode.Node, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if t.dead[n.ID()] || t.records[n.ID()] == nil {
		return nil, errTimeout
	}
	return t.records[n.ID()], nil
}

func hasDuplicates(slice []*node) bool {
	seen := make(map[qnode.ID]bool, len(slice))
	for i, e := range slice {
		if e == nil {
			panic(fmt.Sprintf("nil *Node at %d", i))
		}
		if seen[e.ID()] {
			return true
		}
		seen[e.ID()] = true
	}
	return false
}

// checkNodesEqual checks whether the two given node lists contain the same nodes.
func checkNodesEqual(got, want []*qnode.Node) error {
	if len(got) == len(want) {
		for i := range got {
			if !nodeEqual(got[i], want[i]) {
				goto NotEqual
			}
		}
	}
	return nil

NotEqual:
	output := new(bytes.Buffer)
	fmt.Fprintf(output, "got %d nodes:\n", len(got))
	for _, n := range got {
		fmt.Fprintf(output, "  %v %v\n", n.ID(), n)
	}
	fmt.Fprintf(output, "want %d:\n", len(want))
	for _, n := range want {
		fmt.Fprintf(output, "  %v %v\n", n.ID(), n)
	}
	return errors.New(output.String())
}

func nodeEqual(n1 *qnode.Node, n2 *qnode.Node) bool {
	return n1.ID() == n2.ID() && n1.IP().Equal(n2.IP())
}

func sortByID(nodes []*qnode.Node) {
	slices.SortFunc(nodes, func(a, b *qnode.Node) int {
		return bytes.Compare(a.ID().Bytes(), b.ID().Bytes())
	})
}

func sortedByDistanceTo(distbase qnode.ID, slice []*node) bool {
	return slices.IsSortedFunc(slice, func(a, b *node) int {
		return qnode.DistCmp(distbase, a.ID(), b.ID())
	})
}

func newkey() *nodekey.PrivateKey {
	key, err := nodekey.GenerateKey()
	if err != nil {
		panic("couldn't generate key: " + err.Error())
	}
	return key
}

// hexSeedKey creates the node key of the given seed.
func hexSeedKey(h string) *nodekey.PrivateKey {
	key, err := nodekey.HexToKey(h)
	if err != nil {
		panic(err)
	}
	return key
}

// dgramPipe is a fake UDP socket. It queues all sent datagrams.
type dgramPipe struct {
	mu      *sync.Mutex
	cond    *sync.Cond
	closing chan struct{}
	closed  bool
	queue   []dgram
}

type dgram struct {
	to   net.UDPAddr
	data []byte
}

func newpipe() *dgramPipe {
	mu := new(sync.Mutex)
	return &dgramPipe{
		closing: make(chan struct{}),
		cond:    &sync.Cond{L: mu},
		mu:      mu,
	}
}

// WriteToUDP queues a datagram.
func (c *dgramPipe) WriteToUDP(b []byte, to *net.UDPAddr) (n int, err error) {
	msg := make([]byte, len(b))
	copy(msg, b)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return 0, errors.New("closed")
	}
	c.queue = append(c.queue, dgram{*to, msg})
	c.cond.Signal()
	return len(b), nil
}

// ReadFromUDP just hangs until the pipe is closed.
func (c *dgramPipe) ReadFromUDP(b []byte) (n int, addr *net.UDPAddr, err error) {
	<-c.closing
	return 0, nil, io.EOF
}

func (c *dgramPipe) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.closed {
		close(c.closing)
		c.closed = true
	}
	c.cond.Broadcast()
	return nil
}

func (c *dgramPipe) LocalAddr() net.Addr {
	return &net.UDPAddr{IP: net.IP{3, 3, 3, 3}, Port: 5}
}

func (c *dgramPipe) receive() (dgram, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	var timedOut bool
	timer := time.AfterFunc(3*time.Second, func() {
		c.mu.Lock()
		timedOut = true
		c.mu.Unlock()
		c.cond.Broadcast()
	})
	defer timer.Stop()

	for len(c.queue) == 0 && !c.closed && !timedOut {
		c.cond.Wait()
	}
	if c.closed {
		return dgram{}, errClosed
	}
	if timedOut {
		return dgram{}, errTimeout
	}
	p := c.queue[0]
	copy(c.queue, c.queue[1:])
	c.queue = c.queue[:len(c.queue)-1]
	return p, nil
}
