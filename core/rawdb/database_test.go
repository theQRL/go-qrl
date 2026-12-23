// Copyright 2017 The go-ethereum Authors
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

package rawdb

import (
	"math/big"
	"strings"
	"testing"

	"github.com/theQRL/go-qrl/core/types"
)

// Tests that a key-value store whose head header has no number mapping is
// rejected with an error when the block after the freezer limit is missing.
func TestNewDatabaseWithFreezerMissingHeadNumber(t *testing.T) {
	// Create a freezer that holds the genesis block.
	frdir := t.TempDir()
	db, err := NewDatabaseWithFreezer(NewMemoryDatabase(), frdir, "", false)
	if err != nil {
		t.Fatalf("failed to create database with ancient backend: %v", err)
	}
	genesis := types.NewBlockWithHeader(&types.Header{
		Number:      big.NewInt(0),
		Extra:       []byte("test block"),
		TxHash:      types.EmptyTxsHash,
		ReceiptHash: types.EmptyReceiptsHash,
	})
	if _, err := WriteAncientBlocks(db, []*types.Block{genesis}, []types.Receipts{nil}); err != nil {
		t.Fatalf("failed to write ancient block: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("failed to close database: %v", err)
	}
	// Open the freezer with a key-value store that has the same genesis, but
	// neither the block after the frozen one nor a head header.
	kv := NewMemoryDatabase()
	WriteCanonicalHash(kv, genesis.Hash(), 0)
	_, err = NewDatabaseWithFreezer(kv, frdir, "", false)
	if err == nil {
		t.Fatal("database without head header number was opened")
	}
	if !strings.Contains(err.Error(), "could not read header number") {
		t.Fatalf("unexpected error: %v", err)
	}
}
