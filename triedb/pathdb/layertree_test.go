// Copyright 2024 The go-ethereum Authors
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

package pathdb

import (
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/trie/trienode"
)

// TestDuplicateRootInsertion checks that adding a layer whose state root is
// already tracked leaves the existing layer and its descendants untouched.
func TestDuplicateRootInsertion(t *testing.T) {
	// Chain:
	//   C1->C2->C3 (HEAD)
	var (
		db   = New(rawdb.NewMemoryDatabase(), nil)
		base = newDiskLayer(common.Hash512{0x1}, 0, db, nil, newNodeBuffer(DefaultBufferSize, nil, 0))
		tr   = newLayerTree(base)
	)
	if err := tr.add(common.Hash512{0x2}, common.Hash512{0x1}, 1, trienode.NewMergedNodeSet(), nil); err != nil {
		t.Fatalf("failed to add layer: %v", err)
	}
	if err := tr.add(common.Hash512{0x3}, common.Hash512{0x2}, 2, trienode.NewMergedNodeSet(), nil); err != nil {
		t.Fatalf("failed to add layer: %v", err)
	}
	c2 := tr.get(common.Hash512{0x2})

	// A fork block with the same state root as C2; inserting it must not
	// replace the layer the canonical descendant C3 is built on.
	if err := tr.add(common.Hash512{0x2}, common.Hash512{0x1}, 1, trienode.NewMergedNodeSet(), nil); err != nil {
		t.Fatalf("failed to add layer with duplicate root: %v", err)
	}
	if n := tr.len(); n != 3 {
		t.Fatalf("duplicate root insert changed layer count, got %d, want 3", n)
	}
	if tr.get(common.Hash512{0x2}) != c2 {
		t.Error("duplicate root insert replaced the existing layer")
	}
	if parent := tr.get(common.Hash512{0x3}).parentLayer(); parent != c2 {
		t.Error("descendant is no longer linked to the tracked layer")
	}
}
