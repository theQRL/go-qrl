// Copyright 2015 The go-ethereum Authors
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

package filters

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/theQRL/go-qrl/accounts/abi"
	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/consensus/beacon"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/core/vm"
	"github.com/theQRL/go-qrl/internal/testutil"
	"github.com/theQRL/go-qrl/params"
	"github.com/theQRL/go-qrl/qrldb"
	"github.com/theQRL/go-qrl/rpc"
	"github.com/theQRL/go-qrl/triedb"
)

func makeReceipt(addr common.Address) *types.Receipt {
	receipt := &types.Receipt{
		Type:              types.DynamicFeeTxType,
		CumulativeGasUsed: 0,
		Status:            types.ReceiptStatusSuccessful,
	}
	receipt.Logs = []*types.Log{
		{Address: addr},
	}
	receipt.Bloom = types.CreateBloom(types.Receipts{receipt})
	return receipt
}

func BenchmarkFilters(b *testing.B) {
	var (
		db      = rawdb.NewMemoryDatabase()
		_, sys  = newTestFilterSystem(b, db, Config{})
		wallet1 = testutil.MustLoadAccount("alice").MustWallet()
		addr1   = wallet1.GetAddress()
		addr2   = common.BytesToAddress([]byte("jeff"))
		addr3   = common.BytesToAddress([]byte("ethereum"))
		addr4   = common.BytesToAddress([]byte("random addresses please"))
		to      = common.MustParseAddress("Q00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000999")

		gspec = &core.Genesis{
			Alloc:   core.GenesisAlloc{addr1: {Balance: big.NewInt(1000000)}},
			BaseFee: big.NewInt(params.InitialBaseFee),
			Config:  params.TestChainConfig,
		}
	)
	defer db.Close()
	_, chain, receipts := core.GenerateChainWithGenesis(gspec, beacon.NewFaker(), 100010, func(i int, gen *core.BlockGen) {
		switch i {
		case 2403:
			receipt := makeReceipt(addr1)
			gen.AddUncheckedReceipt(receipt)
			gen.AddUncheckedTx(types.NewTx(&types.DynamicFeeTx{Nonce: 999, To: &to, Value: big.NewInt(999), Gas: 999, GasFeeCap: gen.BaseFee(), Data: nil}))
		case 1034:
			receipt := makeReceipt(addr2)
			gen.AddUncheckedReceipt(receipt)
			gen.AddUncheckedTx(types.NewTx(&types.DynamicFeeTx{Nonce: 999, To: &to, Value: big.NewInt(999), Gas: 999, GasFeeCap: gen.BaseFee(), Data: nil}))
		case 34:
			receipt := makeReceipt(addr3)
			gen.AddUncheckedReceipt(receipt)
			gen.AddUncheckedTx(types.NewTx(&types.DynamicFeeTx{Nonce: 999, To: &to, Value: big.NewInt(999), Gas: 999, GasFeeCap: gen.BaseFee(), Data: nil}))
		case 99999:
			receipt := makeReceipt(addr4)
			gen.AddUncheckedReceipt(receipt)
			gen.AddUncheckedTx(types.NewTx(&types.DynamicFeeTx{Nonce: 999, To: &to, Value: big.NewInt(999), Gas: 999, GasFeeCap: gen.BaseFee(), Data: nil}))
		}
	})
	// The test txs are not properly signed, can't simply create a chain
	// and then import blocks. TODO(rjl493456442) try to get rid of the
	// manual database writes.
	gspec.MustCommit(db, triedb.NewDatabase(db, triedb.HashDefaults))

	for i, block := range chain {
		rawdb.WriteBlock(db, block)
		rawdb.WriteCanonicalHash(db, block.Hash(), block.NumberU64())
		rawdb.WriteHeadBlockHash(db, block.Hash())
		rawdb.WriteReceipts(db, block.Hash(), block.NumberU64(), receipts[i])
	}

	filter := sys.NewRangeFilter(0, int64(rpc.LatestBlockNumber), []common.Address{addr1, addr2, addr3, addr4}, nil, 0)

	for b.Loop() {
		filter.begin = 0
		logs, _ := filter.Logs(b.Context())
		if len(logs) != 4 {
			b.Fatal("expected 4 logs, got", len(logs))
		}
	}
}

func TestFilters(t *testing.T) {
	var (
		db           = rawdb.NewMemoryDatabase()
		backend, sys = newTestFilterSystem(t, db, Config{})
		// Sender account
		wallet1 = testutil.MustLoadAccount("alice").MustWallet()
		addr    = wallet1.GetAddress()
		signer  = types.NewZondSigner(big.NewInt(1))
		// Logging contract
		contract  = common.Address{0xfe}
		contract2 = common.Address{0xff}
		abiStr    = `[{"inputs":[],"name":"log0","outputs":[],"stateMutability":"nonpayable","type":"function"},{"inputs":[{"internalType":"uint256","name":"t1","type":"uint256"}],"name":"log1","outputs":[],"stateMutability":"nonpayable","type":"function"},{"inputs":[{"internalType":"uint256","name":"t1","type":"uint256"},{"internalType":"uint256","name":"t2","type":"uint256"}],"name":"log2","outputs":[],"stateMutability":"nonpayable","type":"function"},{"inputs":[{"internalType":"uint256","name":"t1","type":"uint256"},{"internalType":"uint256","name":"t2","type":"uint256"},{"internalType":"uint256","name":"t3","type":"uint256"}],"name":"log3","outputs":[],"stateMutability":"nonpayable","type":"function"},{"inputs":[{"internalType":"uint256","name":"t1","type":"uint256"},{"internalType":"uint256","name":"t2","type":"uint256"},{"internalType":"uint256","name":"t3","type":"uint256"},{"internalType":"uint256","name":"t4","type":"uint256"}],"name":"log4","outputs":[],"stateMutability":"nonpayable","type":"function"}]`

		// Hand-rolled replacement for the Solidity Logger fixture. The
		// original contract relied on LOGn/DUP/SWAP opcodes that shifted
		// when the VM widened to 512-bit words. Under the 64-byte ABI
		// slot layout, log1(uint256) packs to 4+64=68 bytes of calldata
		// and log2(uint256,uint256) packs to 4+64+64=132 bytes. This
		// minimal bytecode branches on calldata size:
		//
		//   size == 132: emit LOG2 with topics t1=CALLDATALOAD(4),
		//                                       t2=CALLDATALOAD(68)
		//   otherwise:  emit LOG1 with topic  t1=CALLDATALOAD(4)
		//
		// The test never invokes log0/log3/log4, so the fall-through is
		// fine.
		bytecode = common.FromHex("60043536610084146100125760006000c1005b604435b060006000c200")

		// Arbitrary 32-byte values passed to the contract as uint256
		// indexed args, so they surface on chain as right-aligned numeric
		// topics — not left-aligned hash topics, despite the Hash type.
		hash1 = common.BytesToHash([]byte("topic1"))
		hash2 = common.BytesToHash([]byte("topic2"))
		hash3 = common.BytesToHash([]byte("topic3"))
		hash4 = common.BytesToHash([]byte("topic4"))
		hash5 = common.BytesToHash([]byte("topic5"))

		gspec = &core.Genesis{
			Config: params.TestChainConfig,
			Alloc: core.GenesisAlloc{
				addr:      {Balance: big.NewInt(0).Mul(big.NewInt(100), big.NewInt(params.Quanta))},
				contract:  {Balance: big.NewInt(0), Code: bytecode},
				contract2: {Balance: big.NewInt(0), Code: bytecode},
			},
			BaseFee: big.NewInt(params.InitialBaseFee),
		}
	)

	contractABI, err := abi.JSON(strings.NewReader(abiStr))
	if err != nil {
		t.Fatal(err)
	}

	// Hack: GenerateChainWithGenesis creates a new db.
	// Commit the genesis manually and use GenerateChain.
	_, err = gspec.Commit(db, triedb.NewDatabase(db, nil))
	if err != nil {
		t.Fatal(err)
	}
	chain, _ := core.GenerateChain(gspec.Config, gspec.ToBlock(), beacon.NewFaker(), db, 1000, func(i int, gen *core.BlockGen) {
		switch i {
		case 1:
			data, err := contractABI.Pack("log1", hash1.Big())
			if err != nil {
				t.Fatal(err)
			}
			tx, _ := types.SignTx(types.NewTx(&types.DynamicFeeTx{
				Nonce:     0,
				GasFeeCap: gen.BaseFee(),
				Gas:       30000,
				To:        &contract,
				Data:      data,
			}), signer, wallet1)
			gen.AddTx(tx)
			tx2, _ := types.SignTx(types.NewTx(&types.DynamicFeeTx{
				Nonce:     1,
				GasFeeCap: gen.BaseFee(),
				Gas:       30000,
				To:        &contract2,
				Data:      data,
			}), signer, wallet1)
			gen.AddTx(tx2)
		case 2:
			data, err := contractABI.Pack("log2", hash2.Big(), hash1.Big())
			if err != nil {
				t.Fatal(err)
			}
			tx, _ := types.SignTx(types.NewTx(&types.DynamicFeeTx{
				Nonce:     2,
				GasFeeCap: gen.BaseFee(),
				Gas:       30000,
				To:        &contract,
				Data:      data,
			}), signer, wallet1)
			gen.AddTx(tx)
		case 998:
			data, err := contractABI.Pack("log1", hash3.Big())
			if err != nil {
				t.Fatal(err)
			}
			tx, _ := types.SignTx(types.NewTx(&types.DynamicFeeTx{
				Nonce:     3,
				GasFeeCap: gen.BaseFee(),
				Gas:       30000,
				To:        &contract2,
				Data:      data,
			}), signer, wallet1)
			gen.AddTx(tx)
		case 999:
			data, err := contractABI.Pack("log1", hash4.Big())
			if err != nil {
				t.Fatal(err)
			}
			tx, _ := types.SignTx(types.NewTx(&types.DynamicFeeTx{
				Nonce:     4,
				GasFeeCap: gen.BaseFee(),
				Gas:       30000,
				To:        &contract,
				Data:      data,
			}), signer, wallet1)
			gen.AddTx(tx)
		}
	})
	var l uint64
	bc, err := core.NewBlockChain(db, nil, gspec, beacon.NewFaker(), vm.Config{}, &l)
	if err != nil {
		t.Fatal(err)
	}
	_, err = bc.InsertChain(chain)
	if err != nil {
		t.Fatal(err)
	}

	// Set block 998 as Finalized (-3)
	bc.SetFinalized(chain[998].Header())

	// Generate pending block
	pchain, preceipts := core.GenerateChain(gspec.Config, chain[len(chain)-1], beacon.NewFaker(), db, 1, func(i int, gen *core.BlockGen) {
		data, err := contractABI.Pack("log1", hash5.Big())
		if err != nil {
			t.Fatal(err)
		}
		tx, err := types.SignTx(types.NewTx(&types.DynamicFeeTx{
			Nonce:     5,
			GasFeeCap: gen.BaseFee(),
			Gas:       30000,
			To:        &contract,
			Data:      data,
		}), signer, wallet1)
		if err != nil {
			t.Fatal(err)
		}
		gen.AddTx(tx)
	})
	backend.setPending(pchain[0], preceipts[0])

	// Expected logs are rebuilt from the actual chain/tx hashes produced
	// above so the test stays insulated from contract-bytecode changes.
	mkLog := func(blockIdx, txIdx, logIdx int, addr common.Address, topicBytes ...[]byte) *types.Log {
		block := chain[blockIdx]
		tx := block.Transactions()[txIdx]
		topics := make([]common.LogTopic, len(topicBytes))
		for i, tb := range topicBytes {
			topics[i] = common.BytesToRightAlignedLogTopic(tb)
		}
		return &types.Log{
			Address:     addr,
			Topics:      topics,
			Data:        []byte{},
			BlockNumber: block.NumberU64(),
			TxHash:      tx.Hash(),
			TxIndex:     uint(txIdx),
			BlockHash:   block.Hash(),
			Index:       uint(logIdx),
		}
	}
	mustJSON := func(logs ...*types.Log) string {
		b, err := json.Marshal(logs)
		if err != nil {
			t.Fatalf("marshal logs: %v", err)
		}
		return string(b)
	}
	for i, tc := range []struct {
		f    *Filter
		want string
		err  string
	}{
		{
			f:    sys.NewBlockFilter(chain[2].Hash(), []common.Address{contract}, nil),
			want: mustJSON(mkLog(2, 0, 0, contract, hash2.Bytes(), hash1.Bytes())),
		},
		{
			f: sys.NewRangeFilter(0, int64(rpc.LatestBlockNumber), []common.Address{contract}, [][]common.LogTopic{{common.BytesToRightAlignedLogTopic(hash1.Bytes()), common.BytesToRightAlignedLogTopic(hash2.Bytes()), common.BytesToRightAlignedLogTopic(hash3.Bytes()), common.BytesToRightAlignedLogTopic(hash4.Bytes())}}, 0),
			want: mustJSON(
				mkLog(1, 0, 0, contract, hash1.Bytes()),
				mkLog(2, 0, 0, contract, hash2.Bytes(), hash1.Bytes()),
				mkLog(999, 0, 0, contract, hash4.Bytes()),
			),
		},
		{
			f: sys.NewRangeFilter(900, 999, []common.Address{contract}, [][]common.LogTopic{{common.BytesToRightAlignedLogTopic(hash3.Bytes())}}, 0),
		},
		{
			f:    sys.NewRangeFilter(990, int64(rpc.LatestBlockNumber), []common.Address{contract2}, [][]common.LogTopic{{common.BytesToRightAlignedLogTopic(hash3.Bytes())}}, 0),
			want: mustJSON(mkLog(998, 0, 0, contract2, hash3.Bytes())),
		},
		{
			f: sys.NewRangeFilter(1, 10, nil, [][]common.LogTopic{{common.BytesToRightAlignedLogTopic(hash1.Bytes()), common.BytesToRightAlignedLogTopic(hash2.Bytes())}}, 0),
			want: mustJSON(
				mkLog(1, 0, 0, contract, hash1.Bytes()),
				mkLog(1, 1, 1, contract2, hash1.Bytes()),
				mkLog(2, 0, 0, contract, hash2.Bytes(), hash1.Bytes()),
			),
		},
		{
			f: sys.NewRangeFilter(0, int64(rpc.LatestBlockNumber), nil, [][]common.LogTopic{{common.BytesToRightAlignedLogTopic([]byte("fail"))}}, 0),
		},
		{
			f: sys.NewRangeFilter(0, int64(rpc.LatestBlockNumber), []common.Address{common.BytesToAddress([]byte("failmenow"))}, nil, 0),
		},
		{
			f: sys.NewRangeFilter(0, int64(rpc.LatestBlockNumber), nil, [][]common.LogTopic{{common.BytesToRightAlignedLogTopic([]byte("fail"))}, {common.BytesToRightAlignedLogTopic(hash1.Bytes())}}, 0),
		},
		{
			f:    sys.NewRangeFilter(int64(rpc.LatestBlockNumber), int64(rpc.LatestBlockNumber), nil, nil, 0),
			want: mustJSON(mkLog(999, 0, 0, contract, hash4.Bytes())),
		},
		{
			f: sys.NewRangeFilter(int64(rpc.FinalizedBlockNumber), int64(rpc.LatestBlockNumber), nil, nil, 0),
			want: mustJSON(
				mkLog(998, 0, 0, contract2, hash3.Bytes()),
				mkLog(999, 0, 0, contract, hash4.Bytes()),
			),
		},
		{
			f:    sys.NewRangeFilter(int64(rpc.FinalizedBlockNumber), int64(rpc.FinalizedBlockNumber), nil, nil, 0),
			want: mustJSON(mkLog(998, 0, 0, contract2, hash3.Bytes())),
		},
		{
			f:   sys.NewRangeFilter(int64(rpc.LatestBlockNumber), int64(rpc.FinalizedBlockNumber), nil, nil, 0),
			err: errInvalidBlockRange.Error(),
		},
		{
			f:   sys.NewRangeFilter(int64(rpc.SafeBlockNumber), int64(rpc.LatestBlockNumber), nil, nil, 0),
			err: "safe header not found",
		},
		{
			f:   sys.NewRangeFilter(int64(rpc.SafeBlockNumber), int64(rpc.SafeBlockNumber), nil, nil, 0),
			err: "safe header not found",
		},
		{
			f:   sys.NewRangeFilter(int64(rpc.LatestBlockNumber), int64(rpc.SafeBlockNumber), nil, nil, 0),
			err: "safe header not found",
		},
		{
			f:   sys.NewRangeFilter(int64(rpc.PendingBlockNumber), int64(rpc.PendingBlockNumber), nil, nil, 0),
			err: errPendingLogsUnsupported.Error(),
		},
		{
			f:   sys.NewRangeFilter(int64(rpc.LatestBlockNumber), int64(rpc.PendingBlockNumber), nil, nil, 0),
			err: errPendingLogsUnsupported.Error(),
		},
		{
			f:   sys.NewRangeFilter(int64(rpc.PendingBlockNumber), int64(rpc.LatestBlockNumber), nil, nil, 0),
			err: errPendingLogsUnsupported.Error(),
		},
	} {
		logs, err := tc.f.Logs(t.Context())
		if err == nil && tc.err != "" {
			t.Fatalf("test %d, expected error %q, got nil", i, tc.err)
		} else if err != nil && err.Error() != tc.err {
			t.Fatalf("test %d, expected error %q, got %q", i, tc.err, err.Error())
		}
		if tc.want == "" && len(logs) == 0 {
			continue
		}
		have, err := json.Marshal(logs)
		if err != nil {
			t.Fatal(err)
		}
		if string(have) != tc.want {
			t.Fatalf("test %d, have:\n%s\nwant:\n%s", i, have, tc.want)
		}
	}

	t.Run("timeout", func(t *testing.T) {
		f := sys.NewRangeFilter(0, rpc.LatestBlockNumber.Int64(), nil, nil, 0)
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Hour))
		defer cancel()
		_, err := f.Logs(ctx)
		if err == nil {
			t.Fatal("expected error")
		}
		if err != context.DeadlineExceeded {
			t.Fatalf("expected context.DeadlineExceeded, got %v", err)
		}
	})
}

func TestRangeLimit(t *testing.T) {
	db := rawdb.NewMemoryDatabase()
	_, sys := newTestFilterSystem(t, db, Config{})
	defer db.Close()

	gspec := &core.Genesis{
		Config:  params.TestChainConfig,
		Alloc:   core.GenesisAlloc{},
		BaseFee: big.NewInt(params.InitialBaseFee),
	}
	_, err := gspec.Commit(db, triedb.NewDatabase(db, nil))
	if err != nil {
		t.Fatal(err)
	}
	chain, _ := core.GenerateChain(gspec.Config, gspec.ToBlock(), beacon.NewFaker(), db, 10, func(i int, gen *core.BlockGen) {})
	var limit uint64
	bc, err := core.NewBlockChain(db, nil, gspec, beacon.NewFaker(), vm.Config{}, &limit)
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Stop()

	_, err = bc.InsertChain(chain)
	if err != nil {
		t.Fatal(err)
	}

	// Set rangeLimit to 5, but request a range of 9 (end - begin = 9, from 0 to 9)
	filter := sys.NewRangeFilter(0, 9, nil, nil, 5)
	_, err = filter.Logs(context.Background())
	if err == nil {
		t.Fatal("expected range limit error, got nil")
	}

	var re rpc.Error
	if errors.As(err, &re) {
		if re.ErrorCode() != -32602 {
			t.Fatalf("expected error code -32602, got %d", re.ErrorCode())
		}
		if re.Error() != "exceed maximum block range 5" {
			t.Fatalf("expected error message 'exceed maximum block range 5', got %q", re.Error())
		}
	} else {
		t.Fatalf("expected rpc error, got %v", err)
	}
}

type countingLogBackend struct {
	*testBackend
	getLogsCalls atomic.Int64
	activeCalls  atomic.Int64
	maxActive    atomic.Int64
	blockGate    chan struct{}
	onEnter      chan struct{}
	logsPerBlock int
	logDataBytes int
}

func (b *countingLogBackend) GetLogs(ctx context.Context, hash common.Hash512, number uint64) ([][]*types.Log, error) {
	b.getLogsCalls.Add(1)
	cur := b.activeCalls.Add(1)
	for {
		prev := b.maxActive.Load()
		if cur <= prev || b.maxActive.CompareAndSwap(prev, cur) {
			break
		}
	}
	defer b.activeCalls.Add(-1)

	if b.onEnter != nil {
		b.onEnter <- struct{}{}
	}
	if b.blockGate != nil {
		select {
		case <-b.blockGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	addr := common.BytesToAddress([]byte("contract"))
	logs := make([]*types.Log, b.logsPerBlock)
	for i := range logs {
		data := make([]byte, b.logDataBytes)
		logs[i] = &types.Log{
			Address: addr,
			Topics:  []common.LogTopic{common.BytesToRightAlignedLogTopic([]byte("topic0"))},
			Data:    data,
			TxHash:  common.HexToHash512("0x01"),
		}
	}
	return [][]*types.Log{logs}, nil
}

func setupLogLimitChain(t *testing.T, blocks int) (qrldb.Database, *testBackend, []common.Hash512) {
	t.Helper()
	db := rawdb.NewMemoryDatabase()
	t.Cleanup(func() { db.Close() })

	gspec := &core.Genesis{
		Config:  params.TestChainConfig,
		Alloc:   core.GenesisAlloc{},
		BaseFee: big.NewInt(params.InitialBaseFee),
	}
	if _, err := gspec.Commit(db, triedb.NewDatabase(db, nil)); err != nil {
		t.Fatal(err)
	}
	addr := common.BytesToAddress([]byte("contract"))
	topic := common.BytesToRightAlignedLogTopic([]byte("topic0"))
	receipt := &types.Receipt{
		Type:   types.DynamicFeeTxType,
		Status: types.ReceiptStatusSuccessful,
		Logs: []*types.Log{{
			Address: addr,
			Topics:  []common.LogTopic{topic},
		}},
	}
	bloom := types.CreateBloom(types.Receipts{receipt})

	chain, _ := core.GenerateChain(gspec.Config, gspec.ToBlock(), beacon.NewFaker(), db, blocks, func(i int, gen *core.BlockGen) {})
	hashes := make([]common.Hash512, len(chain))
	for i, blk := range chain {
		hdr := blk.Header()
		hdr.Bloom = bloom
		h := hdr.Hash()
		hashes[i] = h
		rawdb.WriteHeader(db, hdr)
		rawdb.WriteCanonicalHash(db, h, hdr.Number.Uint64())
		rawdb.WriteHeadHeaderHash(db, h)
		rawdb.WriteHeadBlockHash(db, h)
	}
	tb := &testBackend{db: db}
	return db, tb, hashes
}

func TestLogMaxResultsAndEarlyAbort(t *testing.T) {
	_, tb, hashes := setupLogLimitChain(t, 20)
	cb := &countingLogBackend{
		testBackend:  tb,
		logsPerBlock: 5,
		logDataBytes: 32,
	}

	// Cap at 12 logs across 20 blocks (100 logs total): must abort on block 3, not scan all 20.
	sys := NewFilterSystem(cb, Config{LogMaxResults: 12})
	f := sys.NewRangeFilter(1, 20, nil, nil, 0)
	_, err := f.Logs(context.Background())
	if err == nil {
		t.Fatal("expected limit exceeded error, got nil")
	}
	var re rpc.Error
	if !errors.As(err, &re) || re.ErrorCode() != -32005 {
		t.Fatalf("expected rpc error code -32005, got %v", err)
	}
	if calls := cb.getLogsCalls.Load(); calls > 4 {
		t.Fatalf("expected early abort after <= 4 block reads, got %d", calls)
	}

	// Singleton block filter with 5 logs vs cap of 4 must also reject.
	sysBlock := NewFilterSystem(cb, Config{LogMaxResults: 4})
	bf := sysBlock.NewBlockFilter(hashes[0], nil, nil)
	_, err = bf.Logs(context.Background())
	if err == nil || !errors.As(err, &re) || re.ErrorCode() != -32005 {
		t.Fatalf("expected block filter -32005 error, got %v", err)
	}

	// Zero disables the limit.
	cb.getLogsCalls.Store(0)
	sysUnlimited := NewFilterSystem(cb, Config{LogMaxResults: 0})
	logs, err := sysUnlimited.NewRangeFilter(1, 5, nil, nil, 0).Logs(context.Background())
	if err != nil {
		t.Fatalf("unexpected error with unlimited results: %v", err)
	}
	if len(logs) != 25 {
		t.Fatalf("expected 25 logs, got %d", len(logs))
	}
}

func TestLogMaxBytesAndEarlyAbort(t *testing.T) {
	_, tb, hashes := setupLogLimitChain(t, 10)
	cb := &countingLogBackend{
		testBackend:  tb,
		logsPerBlock: 2,
		logDataBytes: 4096, // ~8.9 KB JSON per log, ~17.8 KB per block
	}

	// Cap at 30 KB across 10 blocks (~178 KB total): must abort early on block 2.
	sys := NewFilterSystem(cb, Config{LogMaxBytes: 30000})
	_, err := sys.NewRangeFilter(1, 10, nil, nil, 0).Logs(context.Background())
	if err == nil {
		t.Fatal("expected byte limit exceeded error, got nil")
	}
	var re rpc.Error
	if !errors.As(err, &re) || re.ErrorCode() != -32005 {
		t.Fatalf("expected rpc error code -32005, got %v", err)
	}
	if calls := cb.getLogsCalls.Load(); calls > 3 {
		t.Fatalf("expected early abort after <= 3 block reads, got %d", calls)
	}

	// Singleton block filter (~17.8 KB) vs 10 KB cap must reject.
	sysBlock := NewFilterSystem(cb, Config{LogMaxBytes: 10000})
	_, err = sysBlock.NewBlockFilter(hashes[0], nil, nil).Logs(context.Background())
	if err == nil || !errors.As(err, &re) || re.ErrorCode() != -32005 {
		t.Fatalf("expected block filter byte limit error -32005, got %v", err)
	}
}

func TestLogMaxConcurrent(t *testing.T) {
	_, tb, _ := setupLogLimitChain(t, 2)
	gate := make(chan struct{})
	entered := make(chan struct{}, 10)
	cb := &countingLogBackend{
		testBackend:  tb,
		blockGate:    gate,
		onEnter:      entered,
		logsPerBlock: 1,
		logDataBytes: 16,
	}

	sys := NewFilterSystem(cb, Config{LogMaxConcurrent: 2})

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := sys.NewRangeFilter(1, 1, nil, nil, 0).Logs(context.Background())
			errs <- err
		}()
	}

	// Wait for 2 queries to enter the backend; the other 2 must block on querySem.
	for i := 0; i < 2; i++ {
		<-entered
	}
	time.Sleep(30 * time.Millisecond)
	if got := cb.maxActive.Load(); got != 2 {
		t.Fatalf("expected max 2 active queries, got %d", got)
	}

	// A 5th query with a short timeout must abort cleanly while waiting for a slot.
	waitCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := sys.NewRangeFilter(1, 1, nil, nil, 0).Logs(waitCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded waiting for semaphore, got %v", err)
	}

	close(gate)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("unexpected error from queued query: %v", err)
		}
	}
	if got := cb.maxActive.Load(); got > 2 {
		t.Fatalf("concurrency exceeded cap: maxActive=%d", got)
	}
}

type sparseLogBackend struct {
	*testBackend
	maxBlock atomic.Int64
}

func (b *sparseLogBackend) HeaderByNumber(ctx context.Context, number rpc.BlockNumber) (*types.Header, error) {
	b.maxBlock.Store(int64(number))
	if number == 2 {
		// Let the next database read finish after the limit cancels the scan.
		// Like the real backend, the read itself does not return a context error.
		<-ctx.Done()
	}
	return b.testBackend.HeaderByNumber(ctx, number)
}

func (b *sparseLogBackend) GetLogs(ctx context.Context, hash common.Hash512, number uint64) ([][]*types.Log, error) {
	if number != 1 {
		return [][]*types.Log{}, nil
	}
	return [][]*types.Log{{
		{TxHash: common.HexToHash512("0x01"), Data: make([]byte, 256)},
		{TxHash: common.HexToHash512("0x01"), Data: make([]byte, 256)},
	}}, nil
}

func TestLogLimitCancelsSparseTail(t *testing.T) {
	for _, tt := range []struct {
		name   string
		config Config
	}{
		{name: "results", config: Config{LogMaxResults: 1, LogMaxConcurrent: 1}},
		{name: "bytes", config: Config{LogMaxBytes: 1500, LogMaxConcurrent: 1}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, backend, _ := setupLogLimitChain(t, 100)
			backendWithGap := &sparseLogBackend{testBackend: backend}
			sys := NewFilterSystem(backendWithGap, tt.config)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			logs, err := sys.NewRangeFilter(1, 100, nil, nil, 0).Logs(ctx)
			var rpcErr rpc.Error
			if !errors.As(err, &rpcErr) || rpcErr.ErrorCode() != -32005 {
				t.Fatalf("expected limit error, got %v", err)
			}
			if logs != nil {
				t.Fatal("limit error returned partial results")
			}
			if got := backendWithGap.maxBlock.Load(); got > 2 {
				t.Fatalf("scan continued to block %d after exceeding the limit in block 1", got)
			}
			// The aborted scan must also release its concurrency slot.
			if _, err := sys.NewRangeFilter(100, 100, nil, nil, 0).Logs(ctx); err != nil {
				t.Fatalf("query after limit error failed: %v", err)
			}
		})
	}
}

type reproLogBackend struct {
	*testBackend
	getLogsCalls atomic.Int64
	maxBlock     atomic.Uint64
}

// GetLogs mirrors the 504-block stress dataset that OOM-killed a 3 GiB node:
// blocks 4..16: 77 x 8 KiB logs each (~1,001 logs, ~17 MB JSON)
// blocks 18..42: 1,600 x 1 KiB logs each (40,000 logs, ~115 MB JSON)
// blocks 468..477: 8,000 x 3-topic logs each (80,000 logs, ~88 MB JSON)
func (b *reproLogBackend) GetLogs(ctx context.Context, hash common.Hash512, number uint64) ([][]*types.Log, error) {
	b.getLogsCalls.Add(1)
	for {
		prev := b.maxBlock.Load()
		if number <= prev || b.maxBlock.CompareAndSwap(prev, number) {
			break
		}
	}
	addr := common.BytesToAddress([]byte("contract"))
	t0 := common.BytesToRightAlignedLogTopic([]byte("topic0"))
	t1 := common.BytesToRightAlignedLogTopic([]byte("topic1"))
	t2 := common.BytesToRightAlignedLogTopic([]byte("topic2"))

	var count, dataSize, topicCount int
	switch {
	case number >= 4 && number <= 16:
		count, dataSize, topicCount = 77, 8192, 2
	case number >= 18 && number <= 42:
		count, dataSize, topicCount = 1600, 1024, 2
	case number >= 468 && number <= 477:
		count, dataSize, topicCount = 8000, 0, 3
	default:
		return [][]*types.Log{}, nil
	}

	topics := []common.LogTopic{t0, t1, t2}[:topicCount]
	payload := make([]byte, dataSize)
	logs := make([]*types.Log, count)
	for i := range logs {
		logs[i] = &types.Log{
			Address: addr,
			Topics:  topics,
			Data:    payload,
			TxHash:  common.HexToHash512("0x01"),
		}
	}
	return [][]*types.Log{logs}, nil
}

func TestGetLogsReproducerConcurrentBounded(t *testing.T) {
	_, tb, _ := setupLogLimitChain(t, 504)
	rb := &reproLogBackend{testBackend: tb}

	// 1. Default limits (10,000 results, 25 MB, 4 concurrent) under 4 concurrent full-range calls.
	sys := NewFilterSystem(rb, Config{
		LogMaxResults:    10000,
		LogMaxBytes:      25_000_000,
		LogMaxConcurrent: 4,
	})
	api := NewFilterAPI(sys)
	crit := FilterCriteria{
		FromBlock: big.NewInt(0),
		ToBlock:   big.NewInt(504),
	}

	var wg sync.WaitGroup
	errs := make(chan error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := api.GetLogs(context.Background(), crit)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		var re rpc.Error
		if err == nil || !errors.As(err, &re) || re.ErrorCode() != -32005 {
			t.Fatalf("expected -32005 limit error, got %v", err)
		}
	}
	// Each query aborts around block 20-23 (well before block 504), independent of cache timing.
	if got := rb.maxBlock.Load(); got > 30 {
		t.Fatalf("expected early abort well before scanning 504 blocks, reached block %d", got)
	}

	// 2. Byte cap alone (LogMaxResults=0, LogMaxBytes=25 MB) must also abort early.
	rb.getLogsCalls.Store(0)
	rb.maxBlock.Store(0)
	sysBytesOnly := NewFilterSystem(rb, Config{
		LogMaxResults:    0,
		LogMaxBytes:      25_000_000,
		LogMaxConcurrent: 4,
	})
	apiBytesOnly := NewFilterAPI(sysBytesOnly)
	_, err := apiBytesOnly.GetLogs(context.Background(), crit)
	var re rpc.Error
	if err == nil || !errors.As(err, &re) || re.ErrorCode() != -32005 {
		t.Fatalf("expected byte-limit -32005 error, got %v", err)
	}
	if got := rb.maxBlock.Load(); got > 30 {
		t.Fatalf("expected byte-cap early abort by block <= 30, reached block %d", got)
	}
}
