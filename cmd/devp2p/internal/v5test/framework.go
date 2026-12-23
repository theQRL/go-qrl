// Copyright 2020 The go-ethereum Authors
// This file is part of go-ethereum.
//
// go-ethereum is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// go-ethereum is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with go-ethereum. If not, see <http://www.gnu.org/licenses/>.

package v5test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/theQRL/go-qrl/common/mclock"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/discover/v5wire"
	"github.com/theQRL/go-qrl/p2p/qnode"
)

// readError represents an error during packet reading.
// This exists to facilitate type-switching on the result of conn.read.
type readError struct {
	err error
}

func (p *readError) Kind() byte          { return 99 }
func (p *readError) Name() string        { return fmt.Sprintf("error: %v", p.err) }
func (p *readError) Error() string       { return p.err.Error() }
func (p *readError) Unwrap() error       { return p.err }
func (p *readError) RequestID() []byte   { return nil }
func (p *readError) SetRequestID([]byte) {}

func (p *readError) AppendLogInfo(ctx []any) []any { return ctx }

// readErrorf creates a readError with the given text.
func readErrorf(format string, args ...any) *readError {
	return &readError{fmt.Errorf(format, args...)}
}

// This is the response timeout used in tests.
const waitTime = 300 * time.Millisecond

// maxPacketSize is the largest size of a datagram of the protocol. A packet which is
// larger is sent in fragments.
const maxPacketSize = 1280

// conn is a connection to the node under test.
type conn struct {
	localNode  *qnode.LocalNode
	localKey   *nodekey.PrivateKey
	remote     *qnode.Node // has the record of the node once it was received
	remoteAddr *net.UDPAddr
	listeners  []net.PacketConn

	log       logger
	codec     *v5wire.Codec
	idCounter uint32

	// lastFragmentID is the ID of the fragments which the last packet read was put
	// together from. It is nil if that packet came in a single datagram.
	lastFragmentID *v5wire.FragmentID
}

type logger interface {
	Logf(string, ...any)
}

// newConn sets up a connection to the given node.
func newConn(dest *qnode.Node, log logger) *conn {
	key, err := nodekey.GenerateKey()
	if err != nil {
		panic(err)
	}
	db, err := qnode.OpenDB("")
	if err != nil {
		panic(err)
	}
	ln := qnode.NewLocalNode(db, key)

	return &conn{
		localKey:   key,
		localNode:  ln,
		remote:     dest,
		remoteAddr: &net.UDPAddr{IP: dest.IP(), Port: dest.UDP()},
		codec:      v5wire.NewCodec(ln, key, mclock.System{}, nil),
		log:        log,
	}
}

func (tc *conn) setEndpoint(c net.PacketConn) {
	tc.localNode.SetStaticIP(laddr(c).IP)
	tc.localNode.SetFallbackUDP(laddr(c).Port)
}

func (tc *conn) listen(ip string) net.PacketConn {
	l, err := net.ListenPacket("udp", fmt.Sprintf("%v:0", ip))
	if err != nil {
		panic(err)
	}
	tc.listeners = append(tc.listeners, l)
	return l
}

// close shuts down all listeners and the local node.
func (tc *conn) close() {
	for _, l := range tc.listeners {
		l.Close()
	}
	tc.localNode.Database().Close()
}

// nextReqID creates a request id.
func (tc *conn) nextReqID() []byte {
	id := make([]byte, 4)
	tc.idCounter++
	binary.BigEndian.PutUint32(id, tc.idCounter)
	return id
}

// reqresp performs a request/response interaction on the given connection.
// The request is retried if a handshake is requested.
func (tc *conn) reqresp(c net.PacketConn, req v5wire.Packet) v5wire.Packet {
	reqnonce := tc.write(c, req, nil)
	resp, from := tc.readFrom(c)
	switch resp := resp.(type) {
	case *v5wire.Whoareyou:
		if resp.Nonce != reqnonce {
			return readErrorf("wrong nonce %x in WHOAREYOU (want %x)", resp.Nonce[:], reqnonce[:])
		}
		if err := tc.handshake(c, req, resp, from); err != nil {
			return &readError{err}
		}
		resp2, _ := tc.readFrom(c)
		return resp2
	default:
		return resp
	}
}

// handshake answers a WHOAREYOU challenge of the remote node: it sends req again, as
// a handshake packet. The handshake is performed with the key in the record of the
// remote node. If the record is not known, which is the case when the node was given
// as a URL, it is requested from the node first.
func (tc *conn) handshake(c net.PacketConn, req v5wire.Packet, challenge *v5wire.Whoareyou, to *net.UDPAddr) error {
	if !tc.remote.HasRecord() {
		n, err := tc.requestRecord(c, challenge, to)
		if err != nil {
			return err
		}
		tc.remote = n
	}
	challenge.Node = tc.remote
	tc.writeTo(c, req, challenge, to)
	return nil
}

// requestRecord answers a WHOAREYOU challenge with a request for the record of the
// remote node, and checks the response.
func (tc *conn) requestRecord(c net.PacketConn, challenge *v5wire.Whoareyou, to *net.UDPAddr) (*qnode.Node, error) {
	nonce := tc.writeTo(c, &v5wire.RecordRequest{}, challenge, to)
	resp, _ := tc.readFrom(c)
	record, ok := resp.(*v5wire.Record)
	if !ok {
		return nil, fmt.Errorf("expected RECORD, got %v", resp.Name())
	}
	if record.Nonce != nonce {
		return nil, fmt.Errorf("wrong nonce %x in RECORD (want %x)", record.Nonce[:], nonce[:])
	}
	// The record is larger than a datagram. Its fragments carry the ID of the
	// challenge.
	if tc.lastFragmentID == nil {
		return nil, errors.New("RECORD was not sent in fragments")
	}
	if want := challenge.FragmentID(); *tc.lastFragmentID != want {
		return nil, fmt.Errorf("wrong ID %x in fragments of RECORD (want %x)", tc.lastFragmentID[:], want[:])
	}
	n, err := qnode.New(qnode.ValidSchemes, record.Record)
	if err != nil {
		return nil, fmt.Errorf("invalid record in RECORD: %v", err)
	}
	if n.ID() != tc.remote.ID() {
		return nil, fmt.Errorf("RECORD has record of node %v (want %v)", n.ID(), tc.remote.ID())
	}
	return n, nil
}

// findnode sends a FINDNODE request and waits for its responses.
func (tc *conn) findnode(c net.PacketConn, dists []uint) ([]*qnode.Node, error) {
	var (
		findnode = &v5wire.Findnode{ReqID: tc.nextReqID(), Distances: dists}
		reqnonce = tc.write(c, findnode, nil)
		first    = true
		total    uint8
		results  []*qnode.Node
	)
	for n := 1; n > 0; {
		resp, from := tc.readFrom(c)
		switch resp := resp.(type) {
		case *v5wire.Whoareyou:
			// Handle handshake.
			if resp.Nonce == reqnonce {
				if err := tc.handshake(c, findnode, resp, from); err != nil {
					return nil, err
				}
			} else {
				return nil, fmt.Errorf("unexpected WHOAREYOU (nonce %x), waiting for NODES", resp.Nonce[:])
			}
		case *v5wire.Ping:
			// Handle ping from remote.
			tc.writeTo(c, &v5wire.Pong{
				ReqID:  resp.ReqID,
				QNRSeq: tc.localNode.Seq(),
				ToIP:   from.IP,
				ToPort: uint16(from.Port),
			}, nil, from)
		case *v5wire.Nodes:
			// Got NODES! Check request ID.
			if !bytes.Equal(resp.ReqID, findnode.ReqID) {
				return nil, fmt.Errorf("NODES response has wrong request id %x", resp.ReqID)
			}
			// Check total count. It should be greater than one
			// and needs to be the same across all responses.
			if first {
				if resp.RespCount == 0 || resp.RespCount > 6 {
					return nil, fmt.Errorf("invalid NODES response count %d (not in (0,7))", resp.RespCount)
				}
				total = resp.RespCount
				n = int(total) - 1
				first = false
			} else {
				n--
				if resp.RespCount != total {
					return nil, fmt.Errorf("invalid NODES response count %d (!= %d)", resp.RespCount, total)
				}
			}
			// Check nodes.
			nodes, err := tc.checkEntries(resp.Nodes)
			if err != nil {
				return nil, fmt.Errorf("invalid node in NODES response: %v", err)
			}
			results = append(results, nodes...)
		default:
			return nil, fmt.Errorf("expected NODES, got %v", resp)
		}
	}
	return results, nil
}

// write sends a packet on the given connection.
func (tc *conn) write(c net.PacketConn, p v5wire.Packet, challenge *v5wire.Whoareyou) v5wire.Nonce {
	return tc.writeTo(c, p, challenge, tc.remoteAddr)
}

// writeTo sends a packet on the given connection to the given UDP address.
//
// A packet which is larger than a datagram is sent in fragments. This is the case
// for a handshake packet which contains the local node record. The fragments carry
// the ID of the challenge which the packet answers.
func (tc *conn) writeTo(c net.PacketConn, p v5wire.Packet, challenge *v5wire.Whoareyou, to *net.UDPAddr) v5wire.Nonce {
	packet, nonce, err := tc.codec.Encode(tc.remote.ID(), tc.remoteAddr.String(), p, challenge)
	if err != nil {
		panic(fmt.Errorf("can't encode %v packet: %v", p.Name(), err))
	}
	datagrams := [][]byte{packet}
	if len(packet) > maxPacketSize {
		if challenge == nil {
			panic(fmt.Errorf("%v packet of %d bytes is too large for a datagram and is not part of a handshake", p.Name(), len(packet)))
		}
		datagrams, err = tc.codec.EncodeFragments(tc.remote.ID(), challenge.FragmentID(), packet)
		if err != nil {
			panic(fmt.Errorf("can't split %v packet: %v", p.Name(), err))
		}
	}
	for _, d := range datagrams {
		if _, err := c.WriteTo(d, to); err != nil {
			tc.logf("Can't send %s: %v", p.Name(), err)
			return nonce
		}
	}
	if len(datagrams) > 1 {
		tc.logf(">> %s (%d fragments)", p.Name(), len(datagrams))
	} else {
		tc.logf(">> %s", p.Name())
	}
	return nonce
}

// read waits for an incoming packet on the given connection.
func (tc *conn) read(c net.PacketConn) v5wire.Packet {
	p, _ := tc.readFrom(c)
	return p
}

// readFrom waits for an incoming packet and returns its source address.
//
// A packet which arrives in fragments is put together, and is returned as if it had
// arrived in one datagram. The ID of its fragments is kept in tc.lastFragmentID.
func (tc *conn) readFrom(c net.PacketConn) (v5wire.Packet, *net.UDPAddr) {
	tc.lastFragmentID = nil
	if err := c.SetReadDeadline(time.Now().Add(waitTime)); err != nil {
		return &readError{err}, nil
	}
	var (
		buf      = make([]byte, maxPacketSize)
		parts    [][]byte
		received int
	)
	for {
		n, from, err := c.ReadFrom(buf)
		if err != nil {
			return &readError{err}, nil
		}
		udpFrom, _ := from.(*net.UDPAddr)
		// Use tc.remoteAddr for codec/session lookup because the fixture keys sessions
		// by the advertised endpoint, but return the actual UDP source so responses can
		// comply with the spec and go back to the request envelope address.
		_, _, p, err := tc.codec.Decode(buf[:n], tc.remoteAddr.String())
		if err != nil {
			return &readError{err}, udpFrom
		}
		f, ok := p.(*v5wire.Fragment)
		if !ok {
			if parts != nil {
				return readErrorf("%s received while %d of %d fragments are missing", p.Name(), len(parts)-received, len(parts)), udpFrom
			}
			tc.logf("<< %s", p.Name())
			return p, udpFrom
		}
		// Collect the fragments of the packet.
		switch {
		case parts == nil:
			parts = make([][]byte, f.Count)
			tc.lastFragmentID = &f.ID
		case f.ID != *tc.lastFragmentID:
			return readErrorf("fragment with ID %x among fragments with ID %x", f.ID[:], tc.lastFragmentID[:]), udpFrom
		case int(f.Count) != len(parts):
			return readErrorf("fragment says the packet has %d fragments, earlier ones said %d", f.Count, len(parts)), udpFrom
		case parts[f.Index] != nil:
			return readErrorf("fragment %d received twice", f.Index), udpFrom
		}
		parts[f.Index] = f.Data
		if received++; received < len(parts) {
			continue
		}
		_, _, p, err = tc.codec.Decode(bytes.Join(parts, nil), tc.remoteAddr.String())
		if err != nil {
			return &readError{err}, udpFrom
		}
		if p.Kind() == v5wire.FragmentPacket {
			return readErrorf("fragment in fragments"), udpFrom
		}
		tc.logf("<< %s (%d fragments)", p.Name(), len(parts))
		return p, udpFrom
	}
}

// logf prints to the test log.
func (tc *conn) logf(format string, args ...any) {
	if tc.log != nil {
		tc.log.Logf("(%s) %s", tc.localNode.ID().TerminalString(), fmt.Sprintf(format, args...))
	}
}

func laddr(c net.PacketConn) *net.UDPAddr {
	return c.LocalAddr().(*net.UDPAddr)
}

// checkEntries checks the nodes of a NODES response. The response gives the ID and
// the endpoint of each node. Only the entry of the remote node itself may come without
// an endpoint.
func (tc *conn) checkEntries(entries []*v5wire.NodeEntry) ([]*qnode.Node, error) {
	nodes := make([]*qnode.Node, len(entries))
	for i, e := range entries {
		if e == nil {
			return nil, errors.New("empty entry")
		}
		validIP := len(e.IP) == net.IPv4len || len(e.IP) == net.IPv6len
		switch {
		case len(e.IP) == 0 && e.ID == tc.remote.ID():
			// The node does not know its own address.
			nodes[i] = qnode.NewUnsigned(e.ID, nil, int(e.TCP), int(e.UDP))
			continue
		case !validIP:
			return nil, fmt.Errorf("node %v has invalid IP address %x", e.ID, []byte(e.IP))
		case e.UDP == 0:
			return nil, fmt.Errorf("node %v has no UDP port", e.ID)
		}
		nodes[i] = qnode.NewUnsigned(e.ID, e.IP, int(e.TCP), int(e.UDP))
	}
	return nodes, nil
}
