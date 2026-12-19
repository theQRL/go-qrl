// Copyright 2026 The go-ethereum Authors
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

package qrl

import (
	"context"
	"errors"
	"math/big"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/consensus/beacon"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/core/vm"
	"github.com/theQRL/go-qrl/internal/testutil"
	"github.com/theQRL/go-qrl/params"
)

// newAccessorChain generates a block with a transfer per transaction and
// imports it into a fresh chain.
func newAccessorChain(t *testing.T, txs int) (*QRL, []*types.Block) {
	t.Helper()
	var (
		key     = testutil.LoadAccount(t, "alice").Wallet(t)
		address = common.Address(key.GetAddress())
		genesis = &core.Genesis{
			Config:  params.TestChainConfig,
			Alloc:   core.GenesisAlloc{address: {Balance: big.NewInt(100_000_000_000_000_000)}},
			BaseFee: big.NewInt(params.InitialBaseFee),
		}
		signer = types.NewZondSigner(genesis.Config.ChainID)
		engine = beacon.NewFaker()
	)
	_, blocks, _ := core.GenerateChainWithGenesis(genesis, engine, 1, func(i int, b *core.BlockGen) {
		for range txs {
			tx, err := types.SignTx(types.NewTx(&types.DynamicFeeTx{
				Nonce:     b.TxNonce(address),
				To:        &common.Address{1},
				Value:     big.NewInt(1),
				Gas:       params.TxGas,
				GasTipCap: big.NewInt(params.InitialBaseFee),
				GasFeeCap: big.NewInt(params.InitialBaseFee),
			}), signer, key)
			if err != nil {
				t.Fatal(err)
			}
			b.AddTx(tx)
		}
	})
	db := rawdb.NewMemoryDatabase()
	chain, err := core.NewBlockChain(db, nil, genesis, engine, vm.Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(chain.Stop)
	if _, err := chain.InsertChain(blocks); err != nil {
		t.Fatal(err)
	}
	return &QRL{blockchain: chain, chainDb: db}, blocks
}

// The state before a transaction is the one left by the transactions ahead
// of it in the block.
func TestStateAtTransaction(t *testing.T) {
	qrl, blocks := newAccessorChain(t, 2)

	for idx, want := range []uint64{0, 1} {
		msg, _, statedb, release, err := qrl.stateAtTransaction(t.Context(), blocks[0], idx, 0)
		if err != nil {
			t.Fatalf("tx %d: %v", idx, err)
		}
		if have := statedb.GetNonce(msg.From); have != want {
			t.Errorf("tx %d: sender nonce: have %d, want %d", idx, have, want)
		}
		release()
	}
	if _, _, _, _, err := qrl.stateAtTransaction(t.Context(), blocks[0], 2, 0); err == nil {
		t.Fatal("no error for a transaction index out of range")
	}
}

// A cancelled request does not replay the transactions before the target.
func TestStateAtTransactionCancelled(t *testing.T) {
	qrl, blocks := newAccessorChain(t, 2)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, _, _, err := qrl.stateAtTransaction(ctx, blocks[0], 1, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("have %v, want %v", err, context.Canceled)
	}
}
