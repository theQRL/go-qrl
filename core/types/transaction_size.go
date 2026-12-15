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

package types

import (
	"math/big"
	"unsafe"

	"github.com/theQRL/go-qrl/common"
)

// MemorySize estimates decoded transaction storage, including slice capacities,
// big integers and caches. Unlike Size, it does not encode the transaction. It
// excludes allocator overhead and may count shared backing storage more than once.
func (tx *Transaction) MemorySize() uint64 {
	return uint64(unsafe.Sizeof(*tx)+unsafe.Sizeof(sigCache{})+unsafe.Sizeof(common.Hash512{})+unsafe.Sizeof(uint64(0))) + tx.inner.memorySize()
}

func (tx *DynamicFeeTx) memorySize() uint64 {
	size := uint64(unsafe.Sizeof(*tx))
	for _, value := range []*big.Int{tx.ChainID, tx.GasTipCap, tx.GasFeeCap, tx.Value} {
		if value != nil {
			size += uint64(unsafe.Sizeof(*value)) + uint64(cap(value.Bits()))*uint64(unsafe.Sizeof(big.Word(0)))
		}
	}
	if tx.To != nil {
		size += uint64(unsafe.Sizeof(*tx.To))
	}
	for _, data := range [][]byte{tx.Data, tx.ExtraParams, tx.Signature, tx.PublicKey} {
		size += uint64(cap(data))
	}
	size += uint64(cap(tx.AccessList)) * uint64(unsafe.Sizeof(AccessTuple{}))
	// Pointer-bearing backing arrays retain elements beyond the slice length too.
	for _, tuple := range tx.AccessList[:cap(tx.AccessList)] {
		size += uint64(cap(tuple.StorageKeys)) * uint64(unsafe.Sizeof(common.Hash512{}))
	}
	return size
}
