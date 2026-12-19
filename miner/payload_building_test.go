// Copyright 2022 The go-ethereum Authors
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

package miner

import (
	"math/big"
	"reflect"
	"testing"
	"time"

	"github.com/theQRL/go-qrl/beacon/engine"
	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/consensus"
	"github.com/theQRL/go-qrl/consensus/beacon"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/txpool"
	"github.com/theQRL/go-qrl/core/txpool/legacypool"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/core/vm"
	"github.com/theQRL/go-qrl/crypto/pqcrypto/wallet"
	"github.com/theQRL/go-qrl/params"
	"github.com/theQRL/go-qrl/qrldb"
)

var (
	// Test chain configurations
	testTxPoolConfig  legacypool.Config
	beaconChainConfig *params.ChainConfig

	// Test accounts
	testBankWallet, _ = wallet.Generate(wallet.ML_DSA_87)
	testBankAddress   = testBankWallet.GetAddress()
	testBankFunds     = big.NewInt(1000000000000000000)

	testUserAddress = common.MustParseAddress("Q0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")

	// Test transactions
	pendingTxs []*types.Transaction
	newTxs     []*types.Transaction

	testConfig = Config{
		PendingFeeRecipient: testBankAddress,
		Recommit:            time.Second,
		GasCeil:             params.GenesisGasLimit,
	}
)

func init() {
	testTxPoolConfig = legacypool.DefaultConfig
	testTxPoolConfig.Journal = ""
	beaconChainConfig = new(params.ChainConfig)
	*beaconChainConfig = *params.TestChainConfig

	signer := types.NewZondSigner(params.TestChainConfig.ChainID)
	tx1 := types.MustSignNewTx(testBankWallet, signer, &types.DynamicFeeTx{
		ChainID:   params.TestChainConfig.ChainID,
		Nonce:     0,
		To:        &testUserAddress,
		Value:     big.NewInt(1000),
		Gas:       params.TxGas,
		GasFeeCap: big.NewInt(params.InitialBaseFee),
	})
	pendingTxs = append(pendingTxs, tx1)

	tx2 := types.MustSignNewTx(testBankWallet, signer, &types.DynamicFeeTx{
		Nonce:     1,
		To:        &testUserAddress,
		Value:     big.NewInt(1000),
		Gas:       params.TxGas,
		GasFeeCap: big.NewInt(params.InitialBaseFee),
	})
	newTxs = append(newTxs, tx2)
}

// testWorkerBackend implements worker.Backend interfaces and wraps all information needed during the testing.
type testWorkerBackend struct {
	db      qrldb.Database
	txPool  *txpool.TxPool
	chain   *core.BlockChain
	genesis *core.Genesis
}

func newTestWorkerBackend(t *testing.T, chainConfig *params.ChainConfig, engine consensus.Engine, db qrldb.Database, n int) *testWorkerBackend {
	var gspec = &core.Genesis{
		Config: chainConfig,
		Alloc:  core.GenesisAlloc{testBankAddress: {Balance: testBankFunds}},
	}
	switch engine.(type) {
	case *beacon.Beacon:
	default:
		t.Fatalf("unexpected consensus engine type: %T", engine)
	}
	chain, err := core.NewBlockChain(db, &core.CacheConfig{TrieDirtyDisabled: true}, gspec, engine, vm.Config{}, nil)
	if err != nil {
		t.Fatalf("core.NewBlockChain failed: %v", err)
	}
	pool := legacypool.New(testTxPoolConfig, chain)
	txpool, _ := txpool.New(new(big.Int).SetUint64(testTxPoolConfig.PriceLimit), chain, []txpool.SubPool{pool})

	return &testWorkerBackend{
		db:      db,
		chain:   chain,
		txPool:  txpool,
		genesis: gspec,
	}
}

func (b *testWorkerBackend) BlockChain() *core.BlockChain { return b.chain }
func (b *testWorkerBackend) TxPool() *txpool.TxPool       { return b.txPool }

func newTestWorker(t *testing.T, chainConfig *params.ChainConfig, engine consensus.Engine, db qrldb.Database, blocks int) (*Miner, *testWorkerBackend) {
	backend := newTestWorkerBackend(t, chainConfig, engine, db, blocks)
	backend.txPool.Add(pendingTxs, true, true)
	w := New(backend, testConfig, engine)
	return w, backend
}

func TestBuildPayload(t *testing.T) {
	var (
		db        = rawdb.NewMemoryDatabase()
		recipient = common.MustParseAddress("Q000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000deadbeef")
	)
	w, b := newTestWorker(t, params.TestChainConfig, beacon.NewFaker(), db, 0)

	timestamp := uint64(time.Now().Unix())
	args := &BuildPayloadArgs{
		Parent:       b.chain.CurrentBlock().Hash(),
		Timestamp:    timestamp,
		Random:       common.Hash512{},
		FeeRecipient: recipient,
	}
	payload, err := w.buildPayload(args)
	if err != nil {
		t.Fatalf("Failed to build payload %v", err)
	}
	verify := func(outer *engine.ExecutionPayloadEnvelope, txs int) {
		payload := outer.ExecutionPayload
		if payload.ParentHash != b.chain.CurrentBlock().Hash() {
			t.Fatal("Unexpected parent hash")
		}
		if payload.Random != (common.Hash512{}) {
			t.Fatal("Unexpected random value")
		}
		if payload.Timestamp != timestamp {
			t.Fatal("Unexpected timestamp")
		}
		if payload.FeeRecipient != recipient {
			t.Fatal("Unexpected fee recipient")
		}
		if len(payload.Transactions) != txs {
			t.Fatal("Unexpected transaction set")
		}
	}
	empty := payload.ResolveEmpty()
	verify(empty, 0)

	full := payload.ResolveFull()
	verify(full, len(pendingTxs))

	// Ensure resolve can be called multiple times and the
	// result should be unchanged
	dataOne := payload.Resolve()
	dataTwo := payload.Resolve()
	if !reflect.DeepEqual(dataOne, dataTwo) {
		t.Fatal("Unexpected payload data")
	}
}

func TestPayloadId(t *testing.T) {
	t.Parallel()
	ids := make(map[string]int)
	for i, tt := range []*BuildPayloadArgs{
		{
			Parent:       common.Hash512{1},
			Timestamp:    1,
			Random:       common.Hash512{0x1},
			FeeRecipient: common.Address{0x1},
		},
		// Different parent
		{
			Parent:       common.Hash512{2},
			Timestamp:    1,
			Random:       common.Hash512{0x1},
			FeeRecipient: common.Address{0x1},
		},
		// Different timestamp
		{
			Parent:       common.Hash512{2},
			Timestamp:    2,
			Random:       common.Hash512{0x1},
			FeeRecipient: common.Address{0x1},
		},
		// Different Random
		{
			Parent:       common.Hash512{2},
			Timestamp:    2,
			Random:       common.Hash512{0x2},
			FeeRecipient: common.Address{0x1},
		},
		// Different fee-recipient
		{
			Parent:       common.Hash512{2},
			Timestamp:    2,
			Random:       common.Hash512{0x2},
			FeeRecipient: common.Address{0x2},
		},
		// Different withdrawals (non-empty)
		{
			Parent:       common.Hash512{2},
			Timestamp:    2,
			Random:       common.Hash512{0x2},
			FeeRecipient: common.Address{0x2},
			Withdrawals: []*types.Withdrawal{
				{
					Index:     0,
					Validator: 0,
					Address:   common.Address{},
					Amount:    0,
				},
			},
		},
		// Different withdrawals (non-empty)
		{
			Parent:       common.Hash512{2},
			Timestamp:    2,
			Random:       common.Hash512{0x2},
			FeeRecipient: common.Address{0x2},
			Withdrawals: []*types.Withdrawal{
				{
					Index:     2,
					Validator: 0,
					Address:   common.Address{},
					Amount:    0,
				},
			},
		},
	} {
		id := tt.Id().String()
		if prev, exists := ids[id]; exists {
			t.Errorf("ID collision, case %d and case %d: id %v", prev, i, id)
		}
		ids[id] = i
	}
}

func TestReceiptBlockHash(t *testing.T) {
	w, b := newTestWorker(t, params.TestChainConfig, beacon.NewFaker(), rawdb.NewMemoryDatabase(), 0)
	defer b.chain.Stop()
	defer b.txPool.Close()

	// A contract creation whose init code emits a log: PUSH1 0, PUSH1 0, LOG0, STOP.
	tx := types.MustSignNewTx(testBankWallet, types.NewZondSigner(params.TestChainConfig.ChainID), &types.DynamicFeeTx{
		ChainID:   params.TestChainConfig.ChainID,
		Nonce:     1,
		Gas:       100_000,
		GasFeeCap: big.NewInt(params.InitialBaseFee),
		Data:      []byte{byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.LOG0), byte(vm.STOP)},
	})
	for i, err := range b.txPool.Add([]*types.Transaction{tx}, true, true) {
		if err != nil {
			t.Fatalf("Failed to add transaction %d: %v", i, err)
		}
	}
	res := w.generateWork(&generateParams{
		timestamp: b.chain.CurrentBlock().Time + 1,
		forceTime: true,
		coinbase:  testUserAddress,
	})
	if res.err != nil {
		t.Fatalf("Failed to build block: %v", res.err)
	}
	if len(res.receipts) != 2 || len(res.receipts[1].Logs) != 1 {
		t.Fatalf("Unexpected receipts: %d, want 2 with a log in the second", len(res.receipts))
	}
	hash := res.block.Hash()
	for i, receipt := range res.receipts {
		if receipt.BlockHash != hash {
			t.Errorf("Receipt %d: block hash %x, want %x", i, receipt.BlockHash, hash)
		}
		for j, l := range receipt.Logs {
			if l.BlockHash != hash {
				t.Errorf("Receipt %d, log %d: block hash %x, want %x", i, j, l.BlockHash, hash)
			}
		}
	}
}
