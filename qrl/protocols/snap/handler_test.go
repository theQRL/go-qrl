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
	"testing"
	"time"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/consensus/beacon"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/vm"
	"github.com/theQRL/go-qrl/crypto"
	"github.com/theQRL/go-qrl/p2p"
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
