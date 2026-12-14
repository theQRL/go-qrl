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

package core

import (
	"math/big"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/common/lru"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/rlp"
)

func TestBlockCachesBoundedByBytes(t *testing.T) {
	// Verify that large ML-DSA-sized blocks/bodies/RLPs are evicted by byte
	// weight instead of accumulating 256 multi-megabyte entries in RAM.
	const maxBytes = 16 * 1024 * 1024 // 16 MiB test budget
	blockCache := lru.NewWeightedCache[common.Hash512, *types.Block](blockCacheLimit, maxBytes, blockCacheWeight)
	bodyCache := lru.NewWeightedCache[common.Hash512, *types.Body](bodyCacheLimit, maxBytes, bodyCacheWeight)
	bodyRLPCache := lru.NewWeightedCache[common.Hash512, rlp.RawValue](bodyCacheLimit, maxBytes, rawRLPWeight)

	// Build 10 blocks, each ~4 MiB (well above the 16 MiB budget if all 10 were retained).
	to := common.BytesToAddress([]byte{1})
	bigData := make([]byte, 4*1024*1024)
	for i := uint64(1); i <= 10; i++ {
		tx := types.NewTx(&types.DynamicFeeTx{
			Nonce:     i,
			To:        &to,
			Gas:       21000,
			GasFeeCap: big.NewInt(1),
			Data:      bigData,
		})
		hdr := &types.Header{Number: big.NewInt(int64(i))}
		blk := types.NewBlockWithHeader(hdr).WithBody(types.Body{Transactions: []*types.Transaction{tx}})
		body := blk.Body()
		raw, err := rlp.EncodeToBytes(body)
		if err != nil {
			t.Fatalf("encode body %d: %v", i, err)
		}

		blockCache.Add(blk.Hash(), blk)
		bodyCache.Add(blk.Hash(), body)
		bodyRLPCache.Add(blk.Hash(), raw)
	}

	if got := blockCache.Weight(); got > maxBytes {
		t.Fatalf("blockCache weight %d exceeded budget %d", got, maxBytes)
	}
	if got := bodyCache.Weight(); got > maxBytes {
		t.Fatalf("bodyCache weight %d exceeded budget %d", got, maxBytes)
	}
	if got := bodyRLPCache.Weight(); got > maxBytes {
		t.Fatalf("bodyRLPCache weight %d exceeded budget %d", got, maxBytes)
	}
	if blockCache.Len() >= 10 || bodyCache.Len() >= 10 || bodyRLPCache.Len() >= 10 {
		t.Fatalf("expected byte-based eviction before 10 x 4 MiB blocks: lens=(%d, %d, %d)",
			blockCache.Len(), bodyCache.Len(), bodyRLPCache.Len())
	}
}
