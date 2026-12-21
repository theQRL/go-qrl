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
	"fmt"
	"net"

	"github.com/theQRL/go-qrl/common/hexutil"
	"github.com/theQRL/go-qrl/common/mclock"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
	"github.com/theQRL/go-qrl/rlp"
)

// Packet is implemented by all message types.
type Packet interface {
	Name() string        // Name returns a string corresponding to the message type.
	Kind() byte          // Kind returns the message type.
	RequestID() []byte   // Returns the request ID.
	SetRequestID([]byte) // Sets the request ID.

	// AppendLogInfo returns its argument 'ctx' with additional fields
	// appended for logging purposes.
	AppendLogInfo(ctx []any) []any
}

// Message types.
const (
	PingMsg byte = iota + 1
	PongMsg
	FindnodeMsg
	NodesMsg
	TalkRequestMsg
	TalkResponseMsg
	RequestTicketMsg
	TicketMsg

	UnknownPacket       = byte(255) // any non-decryptable packet
	WhoareyouPacket     = byte(254) // the WHOAREYOU packet
	FragmentPacket      = byte(253) // one datagram of a packet that was split
	RecordRequestPacket = byte(252) // request for the node record, sent before a session exists
	RecordPacket        = byte(251) // the node record, sent in response to RecordRequestPacket
)

// Protocol messages.
type (
	// Unknown represents any packet that can't be decrypted.
	Unknown struct {
		Nonce Nonce
	}

	// WHOAREYOU contains the handshake challenge.
	Whoareyou struct {
		Nonce     Nonce               // Nonce of request packet
		IDNonce   [sizeofIDNonce]byte // Identity proof data
		RecordSeq uint64              // QNR sequence number of recipient

		// Node is the locally known node record of recipient.
		// This must be set by the caller of Encode.
		Node *qnode.Node `rlp:"-"`

		// ChallengeData stores the unmasked encoding of the whole packet. This is the
		// input data for verification. It is assigned by both Encode and Decode
		// operations.
		ChallengeData []byte `rlp:"-"`

		sent       mclock.AbsTime // for handshake GC.
		recordSent bool           // whether the local record was requested with this challenge
	}

	// Fragment is one datagram of a packet that is too large for a single datagram.
	// Only handshake packets and node records are sent this way.
	Fragment struct {
		ID    FragmentID // identifies the packet the fragment belongs to
		Index uint8      // position of the fragment in the packet
		Count uint8      // number of fragments of the packet
		Data  []byte
	}

	// RecordRequest asks for the node record of the recipient. It is sent in response
	// to WHOAREYOU by a node which doesn't have the record of the challenger, and thus
	// can't perform the handshake. The request repeats the IDNonce of the challenge,
	// which shows that the sender can receive packets at its address.
	RecordRequest struct {
		Nonce   Nonce // nonce of the request packet, set by the codec
		IDNonce [sizeofIDNonce]byte
	}

	// Record is the response to RecordRequest. It contains the node record of the
	// sender, which the encoder fills in. The record is not verified by the decoder.
	//
	// The packet repeats the nonce of the request, which shows that the sender has
	// received the request.
	Record struct {
		Nonce  Nonce
		Record *qnr.Record
	}

	// PING is sent during liveness checks.
	Ping struct {
		ReqID  []byte
		QNRSeq uint64
	}

	// PONG is the reply to PING.
	Pong struct {
		ReqID  []byte
		QNRSeq uint64
		ToIP   net.IP // These fields should mirror the UDP envelope address of the ping
		ToPort uint16 // packet, which provides a way to discover the external address (after NAT).
	}

	// FINDNODE is a query for nodes in the given bucket.
	Findnode struct {
		ReqID     []byte
		Distances []uint

		// OpID is for debugging purposes and is not part of the packet encoding.
		// It identifies the 'operation' on behalf of which the request was sent.
		OpID uint64 `rlp:"-"`
	}

	// NODES is a response to FINDNODE.
	Nodes struct {
		ReqID     []byte
		RespCount uint8 // total number of responses to the request
		Nodes     []*NodeEntry
	}

	// NodeEntry describes a node in a NODES response. Node records are too large to
	// be sent in numbers. A node which learns about another node this way requests the
	// record from that node itself.
	NodeEntry struct {
		ID  qnode.ID
		IP  net.IP
		UDP uint16
		TCP uint16
		Seq uint64 // sequence number of the record known to the sender
	}

	// TALKREQ is an application-level request.
	TalkRequest struct {
		ReqID    []byte
		Protocol string
		Message  []byte
	}

	// TALKRESP is the reply to TALKREQ.
	TalkResponse struct {
		ReqID   []byte
		Message []byte
	}
)

// DecodeMessage decodes the message body of a packet.
func DecodeMessage(ptype byte, body []byte) (Packet, error) {
	var dec Packet
	switch ptype {
	case PingMsg:
		dec = new(Ping)
	case PongMsg:
		dec = new(Pong)
	case FindnodeMsg:
		dec = new(Findnode)
	case NodesMsg:
		dec = new(Nodes)
	case TalkRequestMsg:
		dec = new(TalkRequest)
	case TalkResponseMsg:
		dec = new(TalkResponse)
	default:
		return nil, fmt.Errorf("unknown packet type %d", ptype)
	}
	if err := rlp.DecodeBytes(body, dec); err != nil {
		return nil, err
	}
	if dec.RequestID() != nil && len(dec.RequestID()) > 8 {
		return nil, ErrInvalidReqID
	}
	return dec, nil
}

func (*Whoareyou) Name() string        { return "WHOAREYOU/v5" }
func (*Whoareyou) Kind() byte          { return WhoareyouPacket }
func (*Whoareyou) RequestID() []byte   { return nil }
func (*Whoareyou) SetRequestID([]byte) {}

func (*Whoareyou) AppendLogInfo(ctx []any) []any {
	return ctx
}

func (*Fragment) Name() string        { return "FRAGMENT/v5" }
func (*Fragment) Kind() byte          { return FragmentPacket }
func (*Fragment) RequestID() []byte   { return nil }
func (*Fragment) SetRequestID([]byte) {}

func (p *Fragment) AppendLogInfo(ctx []any) []any {
	return append(ctx, "fragment", fmt.Sprintf("%d/%d", p.Index+1, p.Count), "len", len(p.Data))
}

func (*RecordRequest) Name() string        { return "RECORDREQUEST/v5" }
func (*RecordRequest) Kind() byte          { return RecordRequestPacket }
func (*RecordRequest) RequestID() []byte   { return nil }
func (*RecordRequest) SetRequestID([]byte) {}

func (*RecordRequest) AppendLogInfo(ctx []any) []any {
	return ctx
}

func (*Record) Name() string        { return "RECORD/v5" }
func (*Record) Kind() byte          { return RecordPacket }
func (*Record) RequestID() []byte   { return nil }
func (*Record) SetRequestID([]byte) {}

func (p *Record) AppendLogInfo(ctx []any) []any {
	if p.Record != nil {
		ctx = append(ctx, "seq", p.Record.Seq())
	}
	return ctx
}

func (*Unknown) Name() string        { return "UNKNOWN/v5" }
func (*Unknown) Kind() byte          { return UnknownPacket }
func (*Unknown) RequestID() []byte   { return nil }
func (*Unknown) SetRequestID([]byte) {}

func (*Unknown) AppendLogInfo(ctx []any) []any {
	return ctx
}

func (*Ping) Name() string             { return "PING/v5" }
func (*Ping) Kind() byte               { return PingMsg }
func (p *Ping) RequestID() []byte      { return p.ReqID }
func (p *Ping) SetRequestID(id []byte) { p.ReqID = id }

func (p *Ping) AppendLogInfo(ctx []any) []any {
	return append(ctx, "req", hexutil.Bytes(p.ReqID), "qnrseq", p.QNRSeq)
}

func (*Pong) Name() string             { return "PONG/v5" }
func (*Pong) Kind() byte               { return PongMsg }
func (p *Pong) RequestID() []byte      { return p.ReqID }
func (p *Pong) SetRequestID(id []byte) { p.ReqID = id }

func (p *Pong) AppendLogInfo(ctx []any) []any {
	return append(ctx, "req", hexutil.Bytes(p.ReqID), "qnrseq", p.QNRSeq)
}

func (p *Findnode) Name() string           { return "FINDNODE/v5" }
func (p *Findnode) Kind() byte             { return FindnodeMsg }
func (p *Findnode) RequestID() []byte      { return p.ReqID }
func (p *Findnode) SetRequestID(id []byte) { p.ReqID = id }

func (p *Findnode) AppendLogInfo(ctx []any) []any {
	ctx = append(ctx, "req", hexutil.Bytes(p.ReqID))
	if p.OpID != 0 {
		ctx = append(ctx, "opid", p.OpID)
	}
	return ctx
}

func (*Nodes) Name() string             { return "NODES/v5" }
func (*Nodes) Kind() byte               { return NodesMsg }
func (p *Nodes) RequestID() []byte      { return p.ReqID }
func (p *Nodes) SetRequestID(id []byte) { p.ReqID = id }

func (p *Nodes) AppendLogInfo(ctx []any) []any {
	return append(ctx,
		"req", hexutil.Bytes(p.ReqID),
		"tot", p.RespCount,
		"n", len(p.Nodes),
	)
}

func (*TalkRequest) Name() string             { return "TALKREQ/v5" }
func (*TalkRequest) Kind() byte               { return TalkRequestMsg }
func (p *TalkRequest) RequestID() []byte      { return p.ReqID }
func (p *TalkRequest) SetRequestID(id []byte) { p.ReqID = id }

func (p *TalkRequest) AppendLogInfo(ctx []any) []any {
	return append(ctx, "proto", p.Protocol, "req", hexutil.Bytes(p.ReqID), "len", len(p.Message))
}

func (*TalkResponse) Name() string             { return "TALKRESP/v5" }
func (*TalkResponse) Kind() byte               { return TalkResponseMsg }
func (p *TalkResponse) RequestID() []byte      { return p.ReqID }
func (p *TalkResponse) SetRequestID(id []byte) { p.ReqID = id }

func (p *TalkResponse) AppendLogInfo(ctx []any) []any {
	return append(ctx, "req", hexutil.Bytes(p.ReqID), "len", len(p.Message))
}
