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

package rpc

import (
	"context"
	"sync"
)

// RequestLimiter bounds requests using a resource through response encoding and
// writing. It is shared by all transports serving that resource.
type RequestLimiter struct {
	slots chan struct{}
}

// NewRequestLimiter creates a limiter. A non-positive limit disables it.
func NewRequestLimiter(limit int) *RequestLimiter {
	l := new(RequestLimiter)
	if limit > 0 {
		l.slots = make(chan struct{}, limit)
	}
	return l
}

// Acquire reserves a slot until the request scope ends. Multiple calls within a
// batch or concurrent GraphQL fields share one slot. Excess requests are rejected
// immediately instead of accumulating waiters. Calls without a request scope are
// not limited here; callers must separately limit concurrent resource use.
func (l *RequestLimiter) Acquire(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if l.slots == nil {
		return nil
	}
	scope, _ := ctx.Value(requestScopeKey{}).(*requestScope)
	if scope == nil {
		return nil
	}
	scope.mu.Lock()
	defer scope.mu.Unlock()
	if scope.closed {
		return context.Canceled
	}
	if _, ok := scope.limiters[l]; ok {
		return nil
	}
	select {
	case l.slots <- struct{}{}:
		if scope.limiters == nil {
			scope.limiters = make(map[*RequestLimiter]struct{})
		}
		scope.limiters[l] = struct{}{}
		return nil
	default:
		return &internalServerError{errcodeLimitExceeded, "too many concurrent requests"}
	}
}

type requestScopeKey struct{}

type requestScope struct {
	mu       sync.Mutex
	limiters map[*RequestLimiter]struct{}
	closed   bool
}

// WithRequestScope tracks request admission until the returned function is called.
// The owner must defer this function until processing AND response writing finish,
// including any timeout response or buffered middleware output. Cancellation alone
// must not release slots while processing is still running. Nested scopes reuse
// their parent's lifetime.
func WithRequestScope(ctx context.Context) (context.Context, func()) {
	if _, ok := ctx.Value(requestScopeKey{}).(*requestScope); ok {
		return ctx, func() {}
	}
	scope := new(requestScope)
	return context.WithValue(ctx, requestScopeKey{}, scope), func() {
		scope.mu.Lock()
		defer scope.mu.Unlock()
		for limiter := range scope.limiters {
			<-limiter.slots
		}
		scope.limiters = nil
		scope.closed = true
	}
}
