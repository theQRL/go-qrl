// Copyright 2016 The go-ethereum Authors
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

package qrlclient

import (
	"bytes"
	"context"
	"errors"
	"math/big"
	"reflect"
	"testing"
	"time"

	qrl "github.com/theQRL/go-qrl"
	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/consensus/beacon"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/internal/testutil"
	"github.com/theQRL/go-qrl/node"
	"github.com/theQRL/go-qrl/params"
	qrlsvc "github.com/theQRL/go-qrl/qrl"
	"github.com/theQRL/go-qrl/qrl/qrlconfig"
	"github.com/theQRL/go-qrl/rpc"
)

// Verify that Client implements the qrl interfaces.
var (
	_ = qrl.ChainReader(&Client{})
	_ = qrl.TransactionReader(&Client{})
	_ = qrl.ChainStateReader(&Client{})
	_ = qrl.ChainSyncReader(&Client{})
	_ = qrl.ContractCaller(&Client{})
	_ = qrl.GasEstimator(&Client{})
	_ = qrl.GasPricer(&Client{})
	_ = qrl.LogFilterer(&Client{})
	_ = qrl.PendingStateReader(&Client{})
	// _ = qrl.PendingStateEventer(&Client{})
	_ = qrl.PendingContractCaller(&Client{})
)

func TestToFilterArg(t *testing.T) {
	blockHashErr := errors.New("cannot specify both BlockHash and FromBlock/ToBlock")
	address := common.MustParseAddress("Q0000000000000000000000000000000000000000000000000000000000000000000000000000000000000000D36722ADeC3EdCB29c8e7b5a47f352D701393462")
	addresses := []common.Address{
		address,
	}
	blockHash := common.HexToHash512(
		"0xeb94bb7d78b73657a9d7a99792413f50c0a45c51fc62bdcb08a53f18e9a2b4eb",
	)

	for _, testCase := range []struct {
		name   string
		input  qrl.FilterQuery
		output any
		err    error
	}{
		{
			"without addresses",
			qrl.FilterQuery{
				FromBlock: big.NewInt(1),
				ToBlock:   big.NewInt(2),
			},
			map[string]any{
				"fromBlock": "0x1",
				"toBlock":   "0x2",
			},
			nil,
		},
		{
			"without BlockHash",
			qrl.FilterQuery{
				Addresses: addresses,
				FromBlock: big.NewInt(1),
				ToBlock:   big.NewInt(2),
				Topics:    [][]common.LogTopic{},
			},
			map[string]any{
				"address":   addresses,
				"fromBlock": "0x1",
				"toBlock":   "0x2",
				"topics":    [][]common.LogTopic{},
			},
			nil,
		},
		{
			"with nil fromBlock and nil toBlock",
			qrl.FilterQuery{
				Addresses: addresses,
				Topics:    [][]common.LogTopic{},
			},
			map[string]any{
				"address":   addresses,
				"fromBlock": "0x0",
				"toBlock":   "latest",
				"topics":    [][]common.LogTopic{},
			},
			nil,
		},
		{
			"with negative fromBlock and negative toBlock",
			qrl.FilterQuery{
				Addresses: addresses,
				FromBlock: big.NewInt(-1),
				ToBlock:   big.NewInt(-1),
				Topics:    [][]common.LogTopic{},
			},
			map[string]any{
				"address":   addresses,
				"fromBlock": "pending",
				"toBlock":   "pending",
				"topics":    [][]common.LogTopic{},
			},
			nil,
		},
		{
			"with blockhash",
			qrl.FilterQuery{
				Addresses: addresses,
				BlockHash: &blockHash,
				Topics:    [][]common.LogTopic{},
			},
			map[string]any{
				"address":   addresses,
				"blockHash": blockHash,
				"topics":    [][]common.LogTopic{},
			},
			nil,
		},
		{
			"with blockhash and from block",
			qrl.FilterQuery{
				Addresses: addresses,
				BlockHash: &blockHash,
				FromBlock: big.NewInt(1),
				Topics:    [][]common.LogTopic{},
			},
			nil,
			blockHashErr,
		},
		{
			"with blockhash and to block",
			qrl.FilterQuery{
				Addresses: addresses,
				BlockHash: &blockHash,
				ToBlock:   big.NewInt(1),
				Topics:    [][]common.LogTopic{},
			},
			nil,
			blockHashErr,
		},
		{
			"with blockhash and both from / to block",
			qrl.FilterQuery{
				Addresses: addresses,
				BlockHash: &blockHash,
				FromBlock: big.NewInt(1),
				ToBlock:   big.NewInt(2),
				Topics:    [][]common.LogTopic{},
			},
			nil,
			blockHashErr,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			output, err := toFilterArg(testCase.input)
			if (testCase.err == nil) != (err == nil) {
				t.Fatalf("expected error %v but got %v", testCase.err, err)
			}
			if testCase.err != nil {
				if testCase.err.Error() != err.Error() {
					t.Fatalf("expected error %v but got %v", testCase.err, err)
				}
			} else if !reflect.DeepEqual(testCase.output, output) {
				t.Fatalf("expected filter arg %v but got %v", testCase.output, output)
			}
		})
	}
}

var (
	testWallet  = testutil.MustLoadAccount("alice").MustWallet()
	testAddr    = testWallet.GetAddress()
	testBalance = big.NewInt(2e18)
)

var genesis = &core.Genesis{
	Config:    params.AllBeaconProtocolChanges,
	Alloc:     core.GenesisAlloc{testAddr: {Balance: testBalance}},
	ExtraData: []byte("test genesis"),
	Timestamp: 9000,
	BaseFee:   big.NewInt(params.InitialBaseFee),
}

var testTx1 = types.MustSignNewTx(testWallet, types.NewZondSigner(genesis.Config.ChainID), &types.DynamicFeeTx{
	Nonce:     0,
	Value:     big.NewInt(12),
	Gas:       params.TxGas,
	GasTipCap: big.NewInt(76562500000),
	GasFeeCap: big.NewInt(100000000000),
	To:        &common.Address{2},
})

var testTx2 = types.MustSignNewTx(testWallet, types.NewZondSigner(genesis.Config.ChainID), &types.DynamicFeeTx{
	Nonce:     1,
	Value:     big.NewInt(8),
	Gas:       params.TxGas,
	GasTipCap: big.NewInt(76562500000),
	GasFeeCap: big.NewInt(100000000000),
	To:        &common.Address{2},
})

func newTestBackend(t *testing.T) (*node.Node, []*types.Block) {
	// Generate test chain.
	blocks := generateTestChain()

	// Create node
	n, err := node.New(&node.Config{})
	if err != nil {
		t.Fatalf("can't create new node: %v", err)
	}
	// Create QRL Service
	config := &qrlconfig.Config{Genesis: genesis}
	qrlservice, err := qrlsvc.New(n, config)
	if err != nil {
		t.Fatalf("can't create new qrl service: %v", err)
	}
	// Ensure tx pool starts the background operation
	txPool := qrlservice.TxPool()
	if err = txPool.Sync(); err != nil {
		t.Fatalf("can't sync transaction pool: %v", err)
	}

	// Import the test chain.
	if err := n.Start(); err != nil {
		t.Fatalf("can't start test node: %v", err)
	}
	if _, err := qrlservice.BlockChain().InsertChain(blocks[1:]); err != nil {
		t.Fatalf("can't import test blocks: %v", err)
	}
	// Ensure the tx indexing is fully generated
	for ; ; time.Sleep(time.Millisecond * 100) {
		progress, err := qrlservice.BlockChain().TxIndexProgress()
		if err == nil && progress.Done() {
			break
		}
	}
	return n, blocks
}

func generateTestChain() []*types.Block {
	generate := func(i int, g *core.BlockGen) {
		g.OffsetTime(5)
		g.SetExtra([]byte("test"))
		if i == 1 {
			// Test transactions are included in block #2.
			g.AddTx(testTx1)
			g.AddTx(testTx2)
		}
	}
	_, blocks, _ := core.GenerateChainWithGenesis(genesis, beacon.NewFaker(), 2, generate)
	return append([]*types.Block{genesis.ToBlock()}, blocks...)
}

func TestQRLClient(t *testing.T) {
	backend, chain := newTestBackend(t)
	client := backend.Attach()
	defer backend.Close()
	defer client.Close()

	tests := map[string]struct {
		test func(t *testing.T)
	}{
		"Header": {
			func(t *testing.T) { testHeader(t, chain, client) },
		},
		"BalanceAt": {
			func(t *testing.T) { testBalanceAt(t, client) },
		},
		"TxInBlockInterrupted": {
			func(t *testing.T) { testTransactionInBlock(t, client) },
		},
		"ChainID": {
			func(t *testing.T) { testChainID(t, client) },
		},
		"GetBlock": {
			func(t *testing.T) { testGetBlock(t, client) },
		},
		"StatusFunctions": {
			func(t *testing.T) { testStatusFunctions(t, client) },
		},
		"CallContract": {
			func(t *testing.T) { testCallContract(t, client) },
		},
		"CallContractAtHash": {
			func(t *testing.T) { testCallContractAtHash(t, client) },
		},
		"AtFunctions": {
			func(t *testing.T) { testAtFunctions(t, client) },
		},
		"TransactionSender": {
			func(t *testing.T) { testTransactionSender(t, client) },
		},
	}

	t.Parallel()
	for name, tt := range tests {
		t.Run(name, tt.test)
	}
}

func testHeader(t *testing.T, chain []*types.Block, client *rpc.Client) {
	tests := map[string]struct {
		block   *big.Int
		want    *types.Header
		wantErr error
	}{
		"genesis": {
			block: big.NewInt(0),
			want:  chain[0].Header(),
		},
		"first_block": {
			block: big.NewInt(1),
			want:  chain[1].Header(),
		},
		"future_block": {
			block:   big.NewInt(1000000000),
			want:    nil,
			wantErr: qrl.NotFound,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			zc := NewClient(client)
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()

			got, err := zc.HeaderByNumber(ctx, tt.block)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("HeaderByNumber(%v) error = %q, want %q", tt.block, err, tt.wantErr)
			}
			if got != nil && got.Number != nil && got.Number.Sign() == 0 {
				got.Number = big.NewInt(0) // hack to make DeepEqual work
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("HeaderByNumber(%v) got = %v, want %v", tt.block, got, tt.want)
			}
		})
	}
}

func testBalanceAt(t *testing.T, client *rpc.Client) {
	tests := map[string]struct {
		account common.Address
		block   *big.Int
		want    *big.Int
		wantErr error
	}{
		"valid_account_genesis": {
			account: testAddr,
			block:   big.NewInt(0),
			want:    testBalance,
		},
		"valid_account": {
			account: testAddr,
			block:   big.NewInt(1),
			want:    testBalance,
		},
		"non_existent_account": {
			account: common.Address{1},
			block:   big.NewInt(1),
			want:    big.NewInt(0),
		},
		"future_block": {
			account: testAddr,
			block:   big.NewInt(1000000000),
			want:    big.NewInt(0),
			wantErr: errors.New("header not found"),
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			zc := NewClient(client)
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()

			got, err := zc.BalanceAt(ctx, tt.account, tt.block)
			if tt.wantErr != nil && (err == nil || err.Error() != tt.wantErr.Error()) {
				t.Fatalf("BalanceAt(%x, %v) error = %q, want %q", tt.account, tt.block, err, tt.wantErr)
			}
			if got.Cmp(tt.want) != 0 {
				t.Fatalf("BalanceAt(%x, %v) = %v, want %v", tt.account, tt.block, got, tt.want)
			}
		})
	}
}

func testTransactionInBlock(t *testing.T, client *rpc.Client) {
	ec := NewClient(client)

	// Get current block by number.
	block, err := ec.BlockByNumber(t.Context(), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Test tx in block not found.
	if _, err := ec.TransactionInBlock(t.Context(), block.Hash(), 20); err != qrl.NotFound {
		t.Fatal("error should be qrl.NotFound")
	}

	// Test tx in block found.
	tx, err := ec.TransactionInBlock(t.Context(), block.Hash(), 0)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tx.Hash() != testTx1.Hash() {
		t.Fatalf("unexpected transaction: %v", tx)
	}

	tx, err = ec.TransactionInBlock(t.Context(), block.Hash(), 1)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tx.Hash() != testTx2.Hash() {
		t.Fatalf("unexpected transaction: %v", tx)
	}

	// Test pending block
	_, err = ec.BlockByNumber(t.Context(), big.NewInt(int64(rpc.PendingBlockNumber)))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func testChainID(t *testing.T, client *rpc.Client) {
	zc := NewClient(client)
	id, err := zc.ChainID(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if id == nil || id.Cmp(params.AllBeaconProtocolChanges.ChainID) != 0 {
		t.Fatalf("ChainID returned wrong number: %+v", id)
	}
}

func testGetBlock(t *testing.T, client *rpc.Client) {
	zc := NewClient(client)

	// Get current block number
	blockNumber, err := zc.BlockNumber(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if blockNumber != 2 {
		t.Fatalf("BlockNumber returned wrong number: %d", blockNumber)
	}
	// Get current block by number
	block, err := zc.BlockByNumber(t.Context(), new(big.Int).SetUint64(blockNumber))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if block.NumberU64() != blockNumber {
		t.Fatalf("BlockByNumber returned wrong block: want %d got %d", blockNumber, block.NumberU64())
	}
	// Get current block by hash
	blockH, err := zc.BlockByHash(t.Context(), block.Hash())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if block.Hash() != blockH.Hash() {
		t.Fatalf("BlockByHash returned wrong block: want %v got %v", block.Hash().Hex(), blockH.Hash().Hex())
	}
	// Get header by number
	header, err := zc.HeaderByNumber(t.Context(), new(big.Int).SetUint64(blockNumber))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if block.Header().Hash() != header.Hash() {
		t.Fatalf("HeaderByNumber returned wrong header: want %v got %v", block.Header().Hash().Hex(), header.Hash().Hex())
	}
	// Get header by hash
	headerH, err := zc.HeaderByHash(t.Context(), block.Hash())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if block.Header().Hash() != headerH.Hash() {
		t.Fatalf("HeaderByHash returned wrong header: want %v got %v", block.Header().Hash().Hex(), headerH.Hash().Hex())
	}
}

func testStatusFunctions(t *testing.T, client *rpc.Client) {
	zc := NewClient(client)

	// Sync progress
	progress, err := zc.SyncProgress(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if progress != nil {
		t.Fatalf("unexpected progress: %v", progress)
	}

	// NetworkID
	networkID, err := zc.NetworkID(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if networkID.Cmp(big.NewInt(1337)) != 0 {
		t.Fatalf("unexpected networkID: %v", networkID)
	}

	// SuggestGasPrice
	gasPrice, err := zc.SuggestGasPrice(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gasPrice.Cmp(big.NewInt(100000000000)) != 0 {
		t.Fatalf("unexpected gas price: %v", gasPrice)
	}

	// SuggestGasTipCap
	gasTipCap, err := zc.SuggestGasTipCap(t.Context())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gasTipCap.Cmp(big.NewInt(23437500000)) != 0 {
		t.Fatalf("unexpected gas tip cap: %v", gasTipCap)
	}

	// FeeHistory
	history, err := zc.FeeHistory(t.Context(), 1, big.NewInt(2), []float64{95, 99})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := &qrl.FeeHistory{
		OldestBlock: big.NewInt(2),
		Reward: [][]*big.Int{
			{
				big.NewInt(23437500000),
				big.NewInt(23437500000),
			},
		},
		BaseFee: []*big.Int{
			big.NewInt(76562500000),
			big.NewInt(67162781741),
		},
		GasUsedRatio: []float64{0.008912678667376286},
	}
	if !reflect.DeepEqual(history, want) {
		t.Fatalf("FeeHistory result doesn't match expected: (got: %v, want: %v)", history, want)
	}

	// FeeHistory without reward percentiles
	history, err = zc.FeeHistory(t.Context(), 1, big.NewInt(2), nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(history.Reward) != 0 || len(history.BaseFee) != 2 {
		t.Fatalf("unexpected fee history: %v", history)
	}
}

func testCallContractAtHash(t *testing.T, client *rpc.Client) {
	zc := NewClient(client)

	// EstimateGas
	msg := qrl.CallMsg{
		From:  testAddr,
		To:    &common.Address{},
		Gas:   21000,
		Value: big.NewInt(1),
	}
	gas, err := zc.EstimateGas(t.Context(), msg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gas != 21000 {
		t.Fatalf("unexpected gas price: %v", gas)
	}
	block, err := zc.HeaderByNumber(t.Context(), big.NewInt(1))
	if err != nil {
		t.Fatalf("BlockByNumber error: %v", err)
	}
	// CallContract
	if _, err := zc.CallContractAtHash(t.Context(), msg, block.Hash()); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func testCallContract(t *testing.T, client *rpc.Client) {
	zc := NewClient(client)

	// EstimateGas
	msg := qrl.CallMsg{
		From:  testAddr,
		To:    &common.Address{},
		Gas:   21000,
		Value: big.NewInt(1),
	}
	gas, err := zc.EstimateGas(t.Context(), msg)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gas != 21000 {
		t.Fatalf("unexpected gas price: %v", gas)
	}
	// CallContract
	if _, err := zc.CallContract(t.Context(), msg, big.NewInt(1)); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// PendingCallContract
	if _, err := zc.PendingCallContract(t.Context(), msg); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func testAtFunctions(t *testing.T, client *rpc.Client) {
	zc := NewClient(client)

	// send a transaction for some interesting pending status
	// and wait for the transaction to be included in the pending block
	if err := sendTransaction(zc); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// wait for the transaction to be included in the pending block
	for {
		// Check pending transaction count
		pending, err := zc.PendingTransactionCount(t.Context())
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if pending == 1 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// Query balance
	balance, err := zc.BalanceAt(t.Context(), testAddr, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	penBalance, err := zc.PendingBalanceAt(t.Context(), testAddr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if balance.Cmp(penBalance) == 0 {
		t.Fatalf("unexpected balance: %v %v", balance, penBalance)
	}
	// NonceAt
	nonce, err := zc.NonceAt(t.Context(), testAddr, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	penNonce, err := zc.PendingNonceAt(t.Context(), testAddr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if penNonce != nonce+1 {
		t.Fatalf("unexpected nonce: %v %v", nonce, penNonce)
	}
	// StorageAt
	storage, err := zc.StorageAt(t.Context(), testAddr, common.StorageKey{}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	penStorage, err := zc.PendingStorageAt(t.Context(), testAddr, common.StorageKey{})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(storage, penStorage) {
		t.Fatalf("unexpected storage: %v %v", storage, penStorage)
	}
	// CodeAt
	code, err := zc.CodeAt(t.Context(), testAddr, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	penCode, err := zc.PendingCodeAt(t.Context(), testAddr)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !bytes.Equal(code, penCode) {
		t.Fatalf("unexpected code: %v %v", code, penCode)
	}

	// Verify that sender address of pending transaction is saved in cache.
	pendingBlock, err := zc.BlockByNumber(t.Context(), big.NewInt(int64(rpc.PendingBlockNumber)))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// No additional RPC should be required, ensure the server is not asked by
	// canceling the context.
	sender, err := zc.TransactionSender(newCanceledContext(), pendingBlock.Transactions()[0], pendingBlock.Hash(), 0)
	if err != nil {
		t.Fatal("unable to recover sender:", err)
	}
	if sender != testAddr {
		t.Fatal("wrong sender:", sender)
	}
}

func testTransactionSender(t *testing.T, client *rpc.Client) {
	zc := NewClient(client)

	// Retrieve testTx1 via RPC.
	block2, err := zc.HeaderByNumber(t.Context(), big.NewInt(2))
	if err != nil {
		t.Fatal("can't get block 1:", err)
	}
	tx1, err := zc.TransactionInBlock(t.Context(), block2.Hash(), 0)
	if err != nil {
		t.Fatal("can't get tx:", err)
	}
	if tx1.Hash() != testTx1.Hash() {
		t.Fatalf("wrong tx hash %v, want %v", tx1.Hash(), testTx1.Hash())
	}

	// The sender address is cached in tx1, so no additional RPC should be required in
	// TransactionSender. Ensure the server is not asked by canceling the context here.
	sender1, err := zc.TransactionSender(newCanceledContext(), tx1, block2.Hash(), 0)
	if err != nil {
		t.Fatal(err)
	}
	if sender1 != testAddr {
		t.Fatal("wrong sender:", sender1)
	}

	// Now try to get the sender of testTx2, which was not fetched through RPC.
	// TransactionSender should query the server here.
	sender2, err := zc.TransactionSender(t.Context(), testTx2, block2.Hash(), 1)
	if err != nil {
		t.Fatal(err)
	}
	if sender2 != testAddr {
		t.Fatal("wrong sender:", sender2)
	}
}

func TestBlockReceiptsPreservesCanonicalFlag(t *testing.T) {
	srv := rpc.NewServer()
	service := &blockReceiptsTestService{calls: make(chan rpc.BlockNumberOrHash, 1)}
	if err := srv.RegisterName("qrl", service); err != nil {
		t.Fatalf("failed to register service: %v", err)
	}
	defer srv.Stop()

	client := rpc.DialInProc(srv)
	defer client.Close()

	qc := NewClient(client)
	defer qc.Close()

	hash := common.Hash512{0x01}
	ref := rpc.BlockNumberOrHashWithHash(hash, true)

	if _, err := qc.BlockReceipts(t.Context(), ref); err != nil {
		t.Fatalf("BlockReceipts returned error: %v", err)
	}

	select {
	case call := <-service.calls:
		if call.BlockHash == nil || *call.BlockHash != hash {
			t.Fatalf("unexpected block hash: got %v, want %v", call.BlockHash, hash)
		}
		if !call.RequireCanonical {
			t.Fatalf("requireCanonical flag was lost: %+v", call)
		}
	default:
		t.Fatal("service was not called")
	}
}

type blockReceiptsTestService struct {
	calls chan rpc.BlockNumberOrHash
}

func (s *blockReceiptsTestService) GetBlockReceipts(ctx context.Context, block rpc.BlockNumberOrHash) ([]*types.Receipt, error) {
	s.calls <- block
	return []*types.Receipt{}, nil
}

func newCanceledContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	<-ctx.Done() // Ensure the close of the Done channel
	return ctx
}

func sendTransaction(zc *Client) error {
	chainID, err := zc.ChainID(context.Background())
	if err != nil {
		return err
	}
	nonce, err := zc.NonceAt(context.Background(), testAddr, nil)
	if err != nil {
		return err
	}

	signer := types.NewZondSigner(chainID)
	tx, err := types.SignNewTx(testWallet, signer, &types.DynamicFeeTx{
		Nonce:     nonce,
		To:        &common.Address{2},
		Value:     big.NewInt(1),
		Gas:       22000,
		GasTipCap: big.NewInt(params.Shor),
		GasFeeCap: big.NewInt(100000000000),
	})
	if err != nil {
		return err
	}
	return zc.SendTransaction(context.Background(), tx)
}
