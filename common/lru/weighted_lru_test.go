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

package lru

import (
	"sync"
	"testing"
)

func TestWeightedCacheBounds(t *testing.T) {
	c := NewWeightedCache[int, []byte](10, 100, func(b []byte) uint64 { return uint64(len(b)) })

	// Adding 3 entries of 40 bytes each must evict the oldest to stay <= 100 bytes.
	if c.Add(1, make([]byte, 40)) {
		t.Fatal("unexpected eviction on first insert")
	}
	if c.Add(2, make([]byte, 40)) {
		t.Fatal("unexpected eviction on second insert")
	}
	if !c.Add(3, make([]byte, 40)) {
		t.Fatal("expected weight eviction on third insert")
	}
	if c.Contains(1) {
		t.Fatal("expected oldest key 1 to be evicted")
	}
	if !c.Contains(2) || !c.Contains(3) {
		t.Fatal("expected keys 2 and 3 to remain")
	}
	if got := c.Weight(); got != 80 {
		t.Fatalf("expected weight 80, got %d", got)
	}

	// Updating key 2 to 70 bytes evicts key 3 (70 + 40 > 100).
	if !c.Add(2, make([]byte, 70)) {
		t.Fatal("expected eviction when growing key 2")
	}
	if c.Contains(3) || !c.Contains(2) || c.Weight() != 70 {
		t.Fatalf("unexpected state after update: len=%d weight=%d", c.Len(), c.Weight())
	}

	// Oversized item (> 100 bytes) is skipped without evicting cached entries.
	if c.Add(4, make([]byte, 120)) {
		t.Fatal("oversized item should not evict")
	}
	if c.Contains(4) || !c.Contains(2) || c.Weight() != 70 {
		t.Fatalf("oversized item corrupted cache: len=%d weight=%d", c.Len(), c.Weight())
	}

	// Updating an existing key to an oversized item removes the stale entry.
	c.Add(2, make([]byte, 120))
	if c.Contains(2) || c.Weight() != 0 || c.Len() != 0 {
		t.Fatalf("expected stale key 2 removed on oversized update: len=%d weight=%d", c.Len(), c.Weight())
	}
}

func TestWeightedCacheItemCountLimit(t *testing.T) {
	c := NewWeightedCache[int, []byte](4, 1000, func(b []byte) uint64 { return uint64(len(b)) })
	for i := 0; i < 10; i++ {
		c.Add(i, make([]byte, 10))
	}
	if c.Len() != 4 {
		t.Fatalf("expected 4 items, got %d", c.Len())
	}
	if c.Weight() != 40 {
		t.Fatalf("expected weight 40, got %d", c.Weight())
	}
	c.Purge()
	if c.Len() != 0 || c.Weight() != 0 {
		t.Fatalf("expected empty cache after Purge, got len=%d weight=%d", c.Len(), c.Weight())
	}
}

func TestWeightedCacheConcurrent(t *testing.T) {
	c := NewWeightedCache[int, []byte](32, 2048, func(b []byte) uint64 { return uint64(len(b)) })
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				k := (id*37 + i) % 64
				c.Add(k, make([]byte, 128+(i%256)))
				c.Get(k)
				c.Contains(k)
				if i%17 == 0 {
					c.Remove(k)
				}
			}
		}(g)
	}
	wg.Wait()
	if c.Weight() > 2048 {
		t.Fatalf("weight exceeded maxWeight: %d > 2048", c.Weight())
	}
	if c.Len() > 32 {
		t.Fatalf("len exceeded maxItems: %d > 32", c.Len())
	}
}
