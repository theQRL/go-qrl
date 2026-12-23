// Copyright 2026 The go-qrl Authors
// This file is part of the go-qrl library.
//
// The go-qrl library is free software: you can redistribute it and/or modify
// it under the terms of the GNU Lesser General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// The go-qrl library is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU Lesser General Public License for more details.
//
// You should have received a copy of the GNU Lesser General Public License
// along with the go-qrl library. If not, see <http://www.gnu.org/licenses/>.

package snap

import (
	"bytes"
	"errors"
	"math/big"
	"net"
	"slices"
	"testing"
	"time"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/consensus/beacon"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/vm"
	"github.com/theQRL/go-qrl/crypto"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
	"github.com/theQRL/go-qrl/p2p/tracker"
	"github.com/theQRL/go-qrl/params"
)

// Tests that a message exceeding the size limit is rejected, and that its
// payload is discarded nonetheless.
func TestOversizedMessageDiscarded(t *testing.T) {
	t.Parallel()

	app, net := p2p.MsgPipe()
	defer app.Close()

	peer := NewFakePeer(SNAP1, "oversized", net)

	payload := bytes.NewReader(make([]byte, maxMessageSize+1))
	go app.WriteMsg(p2p.Msg{Code: GetAccountRangeMsg, Size: uint32(payload.Len()), Payload: payload})

	if err := HandleMessage(&dummyBackend{}, peer); !errors.Is(err, errMsgTooLarge) {
		t.Fatalf("error mismatch: have %v, want %v", err, errMsgTooLarge)
	}
	if unread := payload.Len(); unread != 0 {
		t.Errorf("message payload not discarded: %d bytes unread", unread)
	}
}

// Tests that responses are checked against the requests made to the peer before
// their items are decoded: a response nobody asked for and a response larger than
// the request allows are both rejected.
func TestResponseRequestCheck(t *testing.T) {
	t.Parallel()

	// The items are valid RLP, but they are neither accounts nor storage slots,
	// so decoding them first gives a different error.
	var (
		blob = bytes.Repeat([]byte{0x01}, 100)
		two  = []any{blob, blob}
	)
	tests := []struct {
		name     string
		code     uint64
		request  func(p *Peer, id uint64) error
		response func(id uint64) any // holds more than the request allows
	}{
		{"AccountRange", AccountRangeMsg,
			func(p *Peer, id uint64) error {
				return p.RequestAccountRange(id, common.Hash512{}, common.Hash512{}, common.Hash512{}, 64)
			},
			func(id uint64) any { return []any{id, two, []any{}} },
		},
		{"StorageRanges", StorageRangesMsg,
			func(p *Peer, id uint64) error {
				return p.RequestStorageRanges(id, common.Hash512{}, []common.Hash512{{1}}, nil, nil, 64)
			},
			func(id uint64) any { return []any{id, two, []any{}} },
		},
		{"ByteCodes", ByteCodesMsg,
			func(p *Peer, id uint64) error {
				return p.RequestByteCodes(id, []common.Hash512{{1}}, 64)
			},
			func(id uint64) any { return []any{id, two} },
		},
		{"TrieNodes", TrieNodesMsg,
			func(p *Peer, id uint64) error {
				return p.RequestTrieNodes(id, common.Hash512{}, 1, []TrieNodePathSet{{[]byte{0}}}, 64)
			},
			func(id uint64) any { return []any{id, two} },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			app, net := p2p.MsgPipe()
			defer app.Close()

			peer := NewFakePeer(SNAP1, "response", net)
			defer peer.Close()

			// A response to a request that was never made.
			go p2p.Send(app, tt.code, tt.response(99))
			if err := HandleMessage(&dummyBackend{}, peer); !errors.Is(err, tracker.ErrNoMatchingRequest) {
				t.Fatalf("unsolicited response: have %v, want %v", err, tracker.ErrNoMatchingRequest)
			}

			// A response larger than the request allows.
			sent := make(chan error, 1)
			go func() { sent <- tt.request(peer, 7) }()

			msg, err := app.ReadMsg()
			if err != nil {
				t.Fatalf("failed to read request: %v", err)
			}
			msg.Discard()
			if err := <-sent; err != nil {
				t.Fatalf("failed to send request: %v", err)
			}
			go p2p.Send(app, tt.code, tt.response(7))
			if err := HandleMessage(&dummyBackend{}, peer); !errors.Is(err, tracker.ErrTooManyItems) {
				t.Fatalf("oversized response: have %v, want %v", err, tracker.ErrTooManyItems)
			}
		})
	}
}

// Tests that storage range serving enforces both the per-request account lookup
// limit and the wall-clock time budget.
func TestServiceGetStorageRangesQueryLimits(t *testing.T) {
	t.Parallel()

	contractAddr := common.BytesToAddress([]byte{0x01, 0x02, 0x03})
	accountHash := crypto.Keccak512Hash(contractAddr.Bytes())
	slotKey := common.Hash512{63: 0x01}
	slotVal := common.StorageValue64{63: 0x42}

	gspec := &core.Genesis{
		Config: params.TestChainConfig,
		Alloc: core.GenesisAlloc{
			contractAddr: {
				Balance: big.NewInt(1),
				Storage: map[common.StorageKey]common.StorageValue64{
					slotKey: slotVal,
				},
			},
		},
	}
	_, blocks, _ := core.GenerateChainWithGenesis(gspec, beacon.NewFaker(), 1, func(int, *core.BlockGen) {})
	cacheConf := &core.CacheConfig{
		TrieCleanLimit:      0,
		TrieDirtyLimit:      0,
		TrieTimeLimit:       time.Minute,
		TrieCleanNoPrefetch: true,
		SnapshotLimit:       16,
		SnapshotWait:        true,
	}
	chain, err := core.NewBlockChain(rawdb.NewMemoryDatabase(), cacheConf, gspec, beacon.NewFaker(), vm.Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer chain.Stop()
	if _, err := chain.InsertChain(blocks); err != nil {
		t.Fatal(err)
	}
	root := blocks[len(blocks)-1].Root()

	makeRequest := func(index int) *GetStorageRangesPacket {
		accounts := make([]common.Hash512, index+1)
		for i := range index {
			accounts[i] = common.BigToHash512(big.NewInt(int64(i + 1)))
		}
		accounts[index] = accountHash
		return &GetStorageRangesPacket{
			Root:     root,
			Accounts: accounts,
			Bytes:    softResponseLimit,
		}
	}

	// Account at the last permitted lookup index is served.
	if slots, _ := ServiceGetStorageRangesQuery(chain, makeRequest(maxStorageRangeLookups-1)); len(slots) != 1 || len(slots[0]) != 1 {
		t.Fatalf("storage within lookup cap not served: have %d accounts", len(slots))
	}
	// Account past maxStorageRangeLookups is not inspected.
	if slots, _ := ServiceGetStorageRangesQuery(chain, makeRequest(maxStorageRangeLookups)); len(slots) != 0 {
		t.Fatalf("storage beyond lookup cap served: have %d accounts, want 0", len(slots))
	}
	// Expired time budget aborts before serving storage.
	expiredStart := time.Now().Add(-maxStorageRangeTimeSpent)
	if slots, proofs := serviceGetStorageRangesQuery(chain, makeRequest(0), expiredStart); len(slots) != 0 || len(proofs) != 0 {
		t.Fatalf("storage served after time budget expired: slots=%d proofs=%d", len(slots), len(proofs))
	}
}

// Tests which nodes of the discovery iterator are dial candidates. A node which comes
// with its record must advertise snap in it. A node of a node list comes without a
// record and is a candidate as the list names it.
func TestDialCandidates(t *testing.T) {
	t.Parallel()

	signed := func(entries ...qnr.Entry) *qnode.Node {
		key, err := nodekey.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		var r qnr.Record
		r.Set(qnr.IP{203, 0, 113, 1})
		r.Set(qnr.TCP(30303))
		for _, e := range entries {
			r.Set(e)
		}
		if err := qnode.Sign(&r, key); err != nil {
			t.Fatal(err)
		}
		n, err := qnode.New(qnode.ValidSchemes, &r)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	var (
		withSnap    = signed(&qnrEntry{})
		withoutSnap = signed()
		listed      = qnode.NewUnsigned(qnode.ID{1}, net.IP{203, 0, 113, 2}, 30303, 30303)
	)
	protos := MakeProtocols(nil, qnode.IterNodes([]*qnode.Node{withSnap, withoutSnap, listed}))
	var got []qnode.ID
	for it := protos[0].DialCandidates; it.Next(); {
		got = append(got, it.Node().ID())
	}
	if want := []qnode.ID{withSnap.ID(), listed.ID()}; !slices.Equal(got, want) {
		t.Fatalf("wrong dial candidates %v, want %v", got, want)
	}
}
