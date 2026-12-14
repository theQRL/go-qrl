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

import "sync"

type weightedEntry[V any] struct {
	value  V
	weight uint64
}

// WeightedCache is a thread-safe LRU cache bounded by both item count and total
// byte weight. It keeps up to maxItems small entries while evicting oldest
// entries whenever adding a large value would exceed maxWeight.
type WeightedCache[K comparable, V any] struct {
	lru       BasicLRU[K, weightedEntry[V]]
	weight    uint64
	maxWeight uint64
	weightFn  func(V) uint64
	mu        sync.Mutex
}

// NewWeightedCache creates an LRU cache constrained by both maxItems and maxWeight.
// A zero maxWeight disables the weight bound (behaving like a count-only LRU).
func NewWeightedCache[K comparable, V any](maxItems int, maxWeight uint64, weightFn func(V) uint64) *WeightedCache[K, V] {
	return &WeightedCache[K, V]{
		lru:       NewBasicLRU[K, weightedEntry[V]](maxItems),
		maxWeight: maxWeight,
		weightFn:  weightFn,
	}
}

// Add inserts or updates key in the cache, evicting the oldest entries as needed
// to stay within maxItems and maxWeight. Entries whose weight exceeds maxWeight
// are not cached. Returns true if any existing entry was evicted.
func (c *WeightedCache[K, V]) Add(key K, value V) (evicted bool) {
	var w uint64
	if c.weightFn != nil {
		w = c.weightFn(value)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if prev, ok := c.lru.Peek(key); ok {
		c.lru.Remove(key)
		c.weight -= prev.weight
	}
	if c.maxWeight > 0 && w > c.maxWeight {
		return false
	}
	for c.maxWeight > 0 && c.weight+w > c.maxWeight {
		_, old, ok := c.lru.RemoveOldest()
		if !ok {
			break
		}
		c.weight -= old.weight
		evicted = true
	}
	_, old, capEvicted := c.lru.Add3(key, weightedEntry[V]{value: value, weight: w})
	if capEvicted {
		c.weight -= old.weight
		evicted = true
	}
	c.weight += w
	return evicted
}

// Get retrieves a value from the cache and marks it as recently used.
func (c *WeightedCache[K, V]) Get(key K) (value V, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.lru.Get(key)
	if !ok {
		return value, false
	}
	return entry.value, true
}

// Peek retrieves a value from the cache without updating its recency.
func (c *WeightedCache[K, V]) Peek(key K) (value V, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	entry, ok := c.lru.Peek(key)
	if !ok {
		return value, false
	}
	return entry.value, true
}

// Contains reports whether key is present in the cache.
func (c *WeightedCache[K, V]) Contains(key K) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.lru.Contains(key)
}

// Remove deletes key from the cache and returns true if it was present.
func (c *WeightedCache[K, V]) Remove(key K) bool {
	c.mu.Lock()
	defer c.mu.Unlock()

	prev, ok := c.lru.Peek(key)
	if !ok {
		return false
	}
	c.lru.Remove(key)
	c.weight -= prev.weight
	return true
}

// Purge clears all items from the cache.
func (c *WeightedCache[K, V]) Purge() {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.lru.Purge()
	c.weight = 0
}

// Len returns the number of items currently cached.
func (c *WeightedCache[K, V]) Len() int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.lru.Len()
}

// Weight returns the total weight of all items currently cached.
func (c *WeightedCache[K, V]) Weight() uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.weight
}
