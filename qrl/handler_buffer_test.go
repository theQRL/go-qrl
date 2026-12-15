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

package qrl

import (
	"math/big"
	"testing"

	"github.com/theQRL/go-qrl/consensus/beacon"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/vm"
	"github.com/theQRL/go-qrl/params"
	"github.com/theQRL/go-qrl/trie/triedb/pathdb"
)

func TestEnableSyncedFeaturesPreservesLowerPathDBBufferSize(t *testing.T) {
	tests := []struct {
		name      string
		dirtyMB   int
		wantBytes int
	}{
		{
			name:      "archive zero buffer preserved",
			dirtyMB:   0,
			wantBytes: 0,
		},
		{
			name:      "small custom buffer preserved",
			dirtyMB:   16,
			wantBytes: 16 * 1024 * 1024,
		},
		{
			name:      "large initial-sync buffer capped down to default",
			dirtyMB:   256,
			wantBytes: pathdb.DefaultBufferSize,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			db := rawdb.NewMemoryDatabase()
			defer db.Close()

			gspec := &core.Genesis{
				Config:  params.TestChainConfig,
				Alloc:   core.GenesisAlloc{},
				BaseFee: big.NewInt(params.InitialBaseFee),
			}
			cacheCfg := &core.CacheConfig{
				TrieCleanLimit: 16,
				TrieDirtyLimit: tt.dirtyMB,
				StateScheme:    rawdb.PathScheme,
			}
			bc, err := core.NewBlockChain(db, cacheCfg, gspec, beacon.NewFaker(), vm.Config{}, nil)
			if err != nil {
				t.Fatalf("failed to create blockchain: %v", err)
			}
			defer bc.Stop()

			h := &handler{chain: bc}
			h.enableSyncedFeatures()

			if got := bc.TrieDB().BufferSize(); got != tt.wantBytes {
				t.Fatalf("BufferSize() = %d, want %d", got, tt.wantBytes)
			}
		})
	}
}
