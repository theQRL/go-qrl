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
	"math/big"
	"unsafe"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core/types"
)

// Retained backend data uses its own configured byte ceiling, independently of
// response sizes. Double decoded storage for allocator/resolver headroom,
// and reserve 64 bytes per identity for the accounting map. This is an estimate,
// not a heap quota: backend fetches and temporary encoding buffers precede it.
// All *Locked helpers below require b.mu. Parents enter the identity map only
// after their children fit, so rejecting one cannot pin unaccounted children.
func (b *requestBudget) reserveRetainedLocked(size uint64) error {
	if b.err != nil {
		return b.err
	}
	remaining := uint64(b.maxRetainedBytes) - b.retained
	if remaining < 64 || size > (remaining-64)/2 {
		return b.fail("retained data byte budget")
	}
	b.retained += 64 + 2*size
	return nil
}

func (b *requestBudget) rememberRetainedLocked(key any) {
	if b.retainedObjects == nil {
		b.retainedObjects = make(map[any]struct{})
	}
	b.retainedObjects[key] = struct{}{}
}

func bigMemorySize(value *big.Int) uint64 {
	if value == nil {
		return 0
	}
	return uint64(unsafe.Sizeof(*value)) + uint64(cap(value.Bits()))*uint64(unsafe.Sizeof(big.Word(0)))
}

func headerMemorySize(header *types.Header) uint64 {
	return uint64(unsafe.Sizeof(*header)) + uint64(cap(header.Extra)) + bigMemorySize(header.Number) + bigMemorySize(header.BaseFee)
}

func (b *requestBudget) retainHeader(header *types.Header) error {
	if b == nil || b.maxRetainedBytes <= 0 || header == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.retainedObjects[header]; ok {
		return b.err
	}
	if err := b.reserveRetainedLocked(headerMemorySize(header)); err != nil {
		return err
	}
	b.rememberRetainedLocked(header)
	return nil
}

func (b *requestBudget) retainTransaction(tx *types.Transaction) error {
	if b == nil || b.maxRetainedBytes <= 0 || tx == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.retainTransactionLocked(tx)
}

func (b *requestBudget) retainTransactionLocked(tx *types.Transaction) error {
	if tx == nil {
		return nil
	}
	if _, ok := b.retainedObjects[tx]; ok {
		return b.err
	}
	if err := b.reserveRetainedLocked(tx.MemorySize()); err != nil {
		return err
	}
	b.rememberRetainedLocked(tx)
	return nil
}

func (b *requestBudget) retainTransactions(txs []*types.Transaction) error {
	if b == nil || b.maxRetainedBytes <= 0 || cap(txs) == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	key := &txs[:cap(txs)][0]
	if _, ok := b.retainedObjects[key]; ok {
		return b.err
	}
	if err := b.reserveRetainedLocked(uint64(cap(txs)) * uint64(unsafe.Sizeof(txs[0]))); err != nil {
		return err
	}
	for _, tx := range txs[:cap(txs)] {
		if err := b.retainTransactionLocked(tx); err != nil {
			return err
		}
	}
	b.rememberRetainedLocked(key)
	return nil
}

// header is a copy of the block's private header, also used by the resolver if it
// has no header yet. Its own retention is charged separately in that case.
func (b *requestBudget) retainBlock(block *types.Block, header *types.Header) error {
	if b == nil || b.maxRetainedBytes <= 0 || block == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.retainedObjects[block]; ok {
		return b.err
	}
	txs, withdrawals := block.Transactions(), block.Withdrawals()
	size := uint64(unsafe.Sizeof(*block)+unsafe.Sizeof(common.Hash512{})) + headerMemorySize(header)
	size += uint64(cap(txs)+cap(withdrawals)) * uint64(unsafe.Sizeof((*types.Transaction)(nil)))
	if err := b.reserveRetainedLocked(size); err != nil {
		return err
	}
	for _, tx := range txs[:cap(txs)] {
		if err := b.retainTransactionLocked(tx); err != nil {
			return err
		}
	}
	for _, withdrawal := range withdrawals[:cap(withdrawals)] {
		if withdrawal == nil {
			continue
		}
		if _, ok := b.retainedObjects[withdrawal]; !ok {
			if err := b.reserveRetainedLocked(uint64(unsafe.Sizeof(*withdrawal))); err != nil {
				return err
			}
			b.rememberRetainedLocked(withdrawal)
		}
	}
	b.rememberRetainedLocked(block)
	return nil
}

func (b *requestBudget) retainLogLocked(log *types.Log) error {
	if log == nil {
		return nil
	}
	if _, ok := b.retainedObjects[log]; ok {
		return b.err
	}
	size := uint64(unsafe.Sizeof(*log)) + uint64(cap(log.Data)) + uint64(cap(log.Topics))*uint64(unsafe.Sizeof(common.LogTopic{}))
	if err := b.reserveRetainedLocked(size); err != nil {
		return err
	}
	b.rememberRetainedLocked(log)
	return nil
}

func (b *requestBudget) retainReceipts(receipts []*types.Receipt) error {
	if b == nil || b.maxRetainedBytes <= 0 || cap(receipts) == 0 {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	key := &receipts[:cap(receipts)][0]
	if _, ok := b.retainedObjects[key]; ok {
		return b.err
	}
	if err := b.reserveRetainedLocked(uint64(cap(receipts)) * uint64(unsafe.Sizeof(receipts[0]))); err != nil {
		return err
	}
	for _, receipt := range receipts[:cap(receipts)] {
		if receipt == nil {
			continue
		}
		if _, ok := b.retainedObjects[receipt]; ok {
			continue
		}
		size := uint64(unsafe.Sizeof(*receipt)) + bigMemorySize(receipt.BlockNumber) + bigMemorySize(receipt.EffectiveGasPrice)
		size += uint64(cap(receipt.Logs)) * uint64(unsafe.Sizeof((*types.Log)(nil)))
		if err := b.reserveRetainedLocked(size); err != nil {
			return err
		}
		for _, log := range receipt.Logs[:cap(receipt.Logs)] {
			if err := b.retainLogLocked(log); err != nil {
				return err
			}
		}
		b.rememberRetainedLocked(receipt)
	}
	b.rememberRetainedLocked(key)
	return nil
}
