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
	"testing"

	"github.com/theQRL/go-qrl/common"
)

func TestTransactionMemorySizeIncludesBackingStorage(t *testing.T) {
	for _, field := range []string{"input", "signature", "public key", "extra parameters", "access list", "big integer"} {
		t.Run(field, func(t *testing.T) {
			tx := NewTx(&DynamicFeeTx{})
			inner := tx.inner.(*DynamicFeeTx)
			// Each case retains at least 64 KiB even though little is encoded.
			switch field {
			case "input":
				inner.Data = make([]byte, 1, 65536)
			case "signature":
				inner.Signature = make([]byte, 1, 65536)
			case "public key":
				inner.PublicKey = make([]byte, 1, 65536)
			case "extra parameters":
				inner.ExtraParams = make([]byte, 1, 65536)
			case "access list":
				tuples := AccessList{{}, {StorageKeys: make([]common.Hash512, 1, 1024)}}
				inner.AccessList = tuples[:1]
			case "big integer":
				inner.Value.SetBits(make([]big.Word, 16384))
			}
			if size := tx.MemorySize(); size < 65536 {
				t.Fatalf("retained backing storage omitted: %d bytes", size)
			}
			if tx.size.Load() != nil {
				t.Fatal("estimating memory unexpectedly encoded the transaction")
			}
		})
	}
}
