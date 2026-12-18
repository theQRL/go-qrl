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

package graphql

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core/txpool/legacypool"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/node"
	"github.com/theQRL/go-qrl/params"
	"github.com/theQRL/go-qrl/qrl/filters"
	"github.com/theQRL/go-qrl/rpc"
)

// Use decoded transfers with normal key/signature lengths to exercise realistic
// retained sizes without depending on signature validation or heap measurements.
type retainedCapacityBackend struct {
	*budgetBackend
	count int
}

func (b *retainedCapacityBackend) GetPoolTransactions() (types.Transactions, error) {
	txs := make(types.Transactions, b.count)
	to := common.Address{1}
	for i := range txs {
		tx := types.NewTx(&types.DynamicFeeTx{ChainID: big.NewInt(1), Nonce: uint64(i), GasTipCap: big.NewInt(1), GasFeeCap: big.NewInt(1), Gas: params.TxGas, To: &to, Value: big.NewInt(1)})
		encoded, err := tx.MarshalBinary()
		if err != nil {
			return nil, err
		}
		txs[i] = new(types.Transaction)
		if err := txs[i].UnmarshalBinary(encoded); err != nil {
			return nil, err
		}
	}
	return txs, nil
}

func (b *retainedCapacityBackend) BlockByNumberOrHash(ctx context.Context, number rpc.BlockNumberOrHash) (*types.Block, error) {
	header, err := b.HeaderByNumberOrHash(ctx, number)
	if err != nil || header == nil {
		return nil, err
	}
	txs, err := b.GetPoolTransactions()
	if err != nil {
		return nil, err
	}
	return types.NewBlockWithHeader(header).WithBody(types.Body{Transactions: txs}), nil
}

func TestGraphQLRetainedDefaultCapacity(t *testing.T) {
	for _, tt := range []struct {
		name, query string
		count       int
	}{
		{"two full blocks", `{blocks(from:1,to:2){transactionCount}}`, int(params.MaxGasLimit / params.TxGas)},
		{"transaction page", `{blocks(from:1,to:16){transactions{hash}}}`, 100},
		{"pending pool", `{pending{transactions{hash}}}`, int(legacypool.DefaultConfig.GlobalSlots)},
		{"header page", `{blocks(from:1,to:15000){number}}`, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &retainedCapacityBackend{budgetBackend: &budgetBackend{blocks: 15000}, count: tt.count}
			h := budgetTestHandler(t, backend, filters.Config{LogMaxBytes: 25000000})
			if h.maxRetainedBytes != 128*1024*1024 {
				t.Fatalf("unexpected default retained-data allowance: %d", h.maxRetainedBytes)
			}
			executeBudgetQuery(t, h, tt.query, "")
			// These fit comfortably within the response limit but not the old,
			// coupled 25 MB retained-data allowance. Keep that distinction tested.
			h.maxRetainedBytes = 25000000
			executeBudgetQuery(t, h, tt.query, "retained data byte budget")
		})
	}
}

func TestGraphQLIndependentByteLimits(t *testing.T) {
	for _, tt := range []struct {
		name, query, wantErr string
		response, retained   int
	}{
		{"small response limit", `{block(number:1){transactionCount}}`, "", 100, 1000000},
		{"response disabled", `{block(number:1){transactionCount}}`, "retained data byte budget", 0, 1000},
		{"log response disabled", `{logs(filter:{fromBlock:1,toBlock:1}){index}}`, "retained data byte budget", 0, 1000},
		{"retained disabled", `{block(number:1){transactions{inputData}}}`, "response byte budget", 1000, 0},
		{"both disabled", `{block(number:1){transactions{inputData}}}`, "", 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &budgetBackend{blocks: 1, txs: 1, dataBytes: 1024}
			h := budgetTestHandler(t, backend, filters.Config{LogMaxBytes: tt.response})
			h.maxRetainedBytes = tt.retained
			executeBudgetQuery(t, h, tt.query, tt.wantErr)
		})
	}
}

func TestGraphQLRetainedNodeConfig(t *testing.T) {
	for _, limit := range []int{-1, 0, 1000, node.DefaultConfig.GraphQLMaxRetainedBytes} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			stack, err := node.New(&node.Config{GraphQLMaxRetainedBytes: limit})
			if err != nil {
				t.Fatal(err)
			}
			defer stack.Close()
			h, err := newHandler(stack, &budgetBackend{blocks: 1}, nil, nil, nil)
			if limit < 0 {
				if err == nil || !strings.Contains(err.Error(), "non-negative") {
					t.Fatalf("negative limit was not rejected: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			wantErr := ""
			if limit == 1000 {
				wantErr = "retained data byte budget"
			}
			executeBudgetQuery(t, h, `{block(number:1){number}}`, wantErr)
		})
	}
}

type retentionBackend struct {
	*budgetBackend
	blockCalls, receiptCalls, transactionCalls atomic.Int64
	receipts                                   types.Receipts
	tx, poolTx                                 *types.Transaction
}

func (b *retentionBackend) BlockByNumberOrHash(ctx context.Context, number rpc.BlockNumberOrHash) (*types.Block, error) {
	if b.blockCalls.Add(1) > 100 {
		// Keep a regression from allocating gigabytes inside the test itself.
		return nil, errors.New("test backend block-read guard reached")
	}
	return b.budgetBackend.BlockByNumberOrHash(ctx, number)
}

func (b *retentionBackend) HeaderByNumberOrHash(ctx context.Context, number rpc.BlockNumberOrHash) (*types.Header, error) {
	if b.headerCalls.Load() >= 20000 {
		return nil, errors.New("test backend header-read guard reached")
	}
	return b.budgetBackend.HeaderByNumberOrHash(ctx, number)
}

func (b *retentionBackend) GetReceipts(context.Context, common.Hash512) (types.Receipts, error) {
	b.receiptCalls.Add(1)
	return b.receipts, nil
}

func (b *retentionBackend) GetTransaction(context.Context, common.Hash512) (bool, *types.Transaction, common.Hash512, uint64, uint64, error) {
	b.transactionCalls.Add(1)
	return b.tx != nil, b.tx, common.Hash512{}, 1, 0, nil
}

func (b *retentionBackend) GetPoolTransaction(common.Hash512) *types.Transaction { return b.poolTx }

func (b *retentionBackend) GetPoolTransactions() (types.Transactions, error) {
	return types.Transactions{b.poolTx}, nil
}

func retainedTestContext(t *testing.T, limit int) (context.Context, *requestBudget) {
	t.Helper()
	ctx, cancel := context.WithCancelCause(t.Context())
	t.Cleanup(func() { cancel(nil) })
	b := &requestBudget{maxRetainedBytes: limit, cancel: cancel}
	return context.WithValue(ctx, requestBudgetKey{}, b), b
}

func TestGraphQLRetainedBlockBudget(t *testing.T) {
	for _, tt := range []struct {
		name, query string
		blocks      int64
		txs         int
	}{
		{"bodies with small response", `{blocks(from:1,to:6000){transactionCount}}`, 6000, 20},
		{"headers with small response", `{blocks(from:1,to:300000){number}}`, 300000, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &retentionBackend{budgetBackend: &budgetBackend{blocks: tt.blocks, txs: tt.txs, dataBytes: 4096}}
			h := budgetTestHandler(t, backend, filters.Config{LogMaxBytes: 25000000})
			// Exercise a custom ceiling without allocating hundreds of megabytes
			// if accounting regresses. Default-capacity cases are covered below.
			h.maxRetainedBytes = 25000000
			executeBudgetQuery(t, h, tt.query, "retained data byte budget")
			t.Logf("stopped after %d header reads and %d full block reads", backend.headerCalls.Load(), backend.blockCalls.Load())
			if tt.txs != 0 && backend.blockCalls.Load() == 0 {
				t.Fatal("fixture did not reach full block loading")
			}
			// A later operation has a fresh retained-data allowance.
			executeBudgetQuery(t, h, `{block(number:1){number}}`, "")
		})
	}
}

func TestGraphQLRejectsBeforeCaching(t *testing.T) {
	for _, kind := range []string{"header", "block", "receipts", "transaction", "pool transaction", "pending"} {
		t.Run(kind, func(t *testing.T) {
			ctx, budget := retainedTestContext(t, 1000)
			backend := &retentionBackend{
				budgetBackend: &budgetBackend{blocks: 1, txs: 1, dataBytes: 4096},
				receipts:      types.Receipts{{Logs: []*types.Log{{Data: make([]byte, 4096)}}}},
				tx:            types.NewTx(&types.DynamicFeeTx{}), poolTx: types.NewTx(&types.DynamicFeeTx{}),
			}
			r := &Resolver{backend: backend}
			number := rpc.BlockNumberOrHashWithNumber(1)
			block := &Block{r: r, numberOrHash: &number}
			tx := &Transaction{r: r}
			load := func() {
				switch kind {
				case "header":
					block.resolveHeader(ctx)
				case "block":
					block.resolve(ctx)
				case "receipts":
					block.resolveReceipts(ctx)
				case "pool transaction":
					backend.tx = nil
					tx.resolve(ctx)
				case "transaction":
					tx.resolve(ctx)
				case "pending":
					if result, _ := (&Pending{r: r}).Transactions(ctx); result != nil {
						t.Fatal("pending transaction wrappers returned after rejection")
					}
				}
			}
			load()
			if budget.failure() == nil || !strings.Contains(budget.failure().Error(), "retained data byte budget") || ctx.Err() == nil {
				t.Fatalf("missing retained-data cancellation: %v", budget.failure())
			}
			if block.block != nil || block.header != nil || block.receipts != nil || tx.tx != nil || tx.block != nil || len(budget.retainedObjects) != 0 {
				t.Fatal("rejected backend data was cached")
			}
			calls := backend.headerCalls.Load() + backend.blockCalls.Load() + backend.receiptCalls.Load() + backend.transactionCalls.Load()
			load()
			if next := backend.headerCalls.Load() + backend.blockCalls.Load() + backend.receiptCalls.Load() + backend.transactionCalls.Load(); next != calls {
				t.Fatal("canceled resolver fetched backend data again")
			}
		})
	}
}

func TestGraphQLRetainedPayloads(t *testing.T) {
	// Selecting a scalar must still account for unselected retained payloads.
	hash := (common.Hash512{1}).Hex()
	for _, tt := range []struct{ name, query string }{
		{"receipt logs", `{transaction(hash:"` + hash + `"){status}}`},
		{"transaction input", `{transaction(hash:"` + hash + `"){gas}}`},
		{"pending input", `{pending{transactions{gas}}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &retentionBackend{budgetBackend: &budgetBackend{blocks: 1}}
			backend.tx = types.NewTx(&types.DynamicFeeTx{})
			backend.poolTx = types.NewTx(&types.DynamicFeeTx{Data: make([]byte, 65536)})
			if tt.name == "transaction input" {
				backend.tx = backend.poolTx
			}
			backend.receipts = types.Receipts{{Logs: []*types.Log{{Data: make([]byte, 65536)}}}}
			for _, limit := range []int{100000, 0} {
				wantErr := "retained data byte budget"
				if limit == 0 {
					wantErr = ""
				}
				h := budgetTestHandler(t, backend, filters.Config{})
				h.maxRetainedBytes = limit
				executeBudgetQuery(t, h, tt.query, wantErr)
			}
		})
	}
}

func TestGraphQLRetainedIdentity(t *testing.T) {
	_, budget := retainedTestContext(t, 25000000)
	tx := types.NewTx(&types.DynamicFeeTx{Data: make([]byte, 4096)})
	block := types.NewBlockWithHeader(&types.Header{Number: big.NewInt(1)}).WithBody(types.Body{Transactions: []*types.Transaction{tx}})
	header := block.Header()
	if err := budget.retainBlock(block, header); err != nil {
		t.Fatal(err)
	}
	initial := budget.retained
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Go(func() {
			if err := budget.retainBlock(block, header); err != nil {
				t.Error(err)
			}
			if err := budget.retainTransaction(tx); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if budget.retained != initial {
		t.Fatal("shared block or transaction was charged repeatedly")
	}
	// Identical hashes do not mean identical retained objects.
	copyTx := types.NewTx(&types.DynamicFeeTx{Data: make([]byte, 4096)})
	if tx.Hash() != copyTx.Hash() {
		t.Fatal("fixture transactions differ")
	}
	if err := budget.retainTransaction(copyTx); err != nil || budget.retained <= initial {
		t.Fatalf("independently allocated transaction was not charged: %v", err)
	}
}

func TestGraphQLRetainedCapacities(t *testing.T) {
	for _, kind := range []string{"header", "log", "receipt", "transaction slice"} {
		t.Run(kind, func(t *testing.T) {
			_, budget := retainedTestContext(t, 10000)
			var err error
			switch kind {
			case "header":
				err = budget.retainHeader(&types.Header{Extra: make([]byte, 1, 65536)})
			case "log":
				err = budget.addLogs([]*types.Log{{Data: make([]byte, 1, 65536)}}, 0)
			case "receipt":
				logs := []*types.Log{nil, {Data: make([]byte, 1, 65536)}}
				err = budget.retainReceipts(types.Receipts{{Logs: logs[:1]}})
			case "transaction slice":
				txs := []*types.Transaction{nil, types.NewTx(&types.DynamicFeeTx{Data: make([]byte, 65536)})}
				err = budget.retainTransactions(txs[:1])
			}
			if err == nil || !strings.Contains(err.Error(), "retained data byte budget") {
				t.Fatalf("backing capacity escaped accounting: %v", err)
			}
		})
	}
}
