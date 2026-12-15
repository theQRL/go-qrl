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
	"context"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"

	gql "github.com/graph-gophers/graphql-go"
	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/qrl/filters"
	"github.com/theQRL/go-qrl/rpc"
)

type logRequestBackend struct{ transactionLogsBackend }

func (b *logRequestBackend) HeaderByNumber(context.Context, rpc.BlockNumber) (*types.Header, error) {
	return &types.Header{Number: big.NewInt(1)}, nil
}

func (b *logRequestBackend) BloomStatus() (uint64, uint64) { return 4096, 0 }

type logRequestService struct{ sys *filters.FilterSystem }

func (s *logRequestService) Logs(ctx context.Context) ([]*types.Log, error) {
	header := &types.Header{Number: big.NewInt(1)}
	return s.sys.NewBlockFilter(header.Hash(), nil, nil).Logs(ctx)
}

type logResponseWriter struct {
	*httptest.ResponseRecorder
	gate chan struct{}
	err  error
}

func (w *logResponseWriter) Write(p []byte) (int, error) {
	<-w.gate
	if w.err != nil {
		return 0, w.err
	}
	return w.ResponseRecorder.Write(p)
}

// This uses real filter queries to check that RPC and GraphQL share admission,
// while concurrent GraphQL aliases reuse the request's slot at a limit of one.
func TestLogRequestLimitThroughWrite(t *testing.T) {
	const query = `{"query":"{a:logs(filter:{fromBlock:1,toBlock:1}){data} b:logs(filter:{fromBlock:1,toBlock:1}){data} c:logs(filter:{fromBlock:1,toBlock:1}){data}}"}`
	for _, limit := range []int{0, 1} {
		for _, writeErr := range []error{nil, io.ErrClosedPipe} {
			t.Run(fmt.Sprintf("limit=%d/writeErr=%v", limit, writeErr), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					backend := &logRequestBackend{transactionLogsBackend{logs: [][]*types.Log{{{TxHash: common.Hash512{1}, Data: []byte{1}}}}}}
					sys := filters.NewFilterSystem(backend, filters.Config{LogMaxConcurrent: limit})
					service := &logRequestService{sys}
					// Populate the shared cache before concurrent readers access the test logs.
					if _, err := service.Logs(t.Context()); err != nil {
						t.Fatal(err)
					}
					schema, err := gql.ParseSchema(schema, &Resolver{filterSystem: sys})
					if err != nil {
						t.Fatal(err)
					}
					h := handler{Schema: schema}
					srv := rpc.NewServer()
					defer srv.Stop()
					if err := srv.RegisterName("test", service); err != nil {
						t.Fatal(err)
					}
					request := func() *http.Request {
						return httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(query))
					}
					check := func(wantBusy bool) {
						t.Helper()
						w := httptest.NewRecorder()
						h.ServeHTTP(w, request())
						if busy := strings.Contains(w.Body.String(), "too many concurrent requests"); busy != wantBusy {
							t.Fatalf("GraphQL busy=%t, got %s", wantBusy, w.Body)
						}
						if !wantBusy && strings.Count(w.Body.String(), `"data":"0x01"`) != 3 {
							t.Fatalf("expected all three aliases to succeed: %s", w.Body)
						}
						w = httptest.NewRecorder()
						req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"test_logs"}`))
						req.Header.Set("Content-Type", "application/json")
						srv.ServeHTTP(w, req)
						if busy := strings.Contains(w.Body.String(), `"code":-32005`); busy != wantBusy {
							t.Fatalf("RPC busy=%t, got %s", wantBusy, w.Body)
						}
						if !wantBusy && !strings.Contains(w.Body.String(), `"data":"0x01"`) {
							t.Fatalf("expected RPC logs: %s", w.Body)
						}
					}
					w := &logResponseWriter{ResponseRecorder: httptest.NewRecorder(), gate: make(chan struct{}), err: writeErr}
					go h.ServeHTTP(w, request())
					synctest.Wait()
					check(limit > 0)
					// Requests without log fields don't use log-query capacity.
					plain := httptest.NewRecorder()
					h.ServeHTTP(plain, httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(`{"query":"{__typename}"}`)))
					if plain.Code != http.StatusOK {
						t.Fatalf("unrelated query rejected: %s", plain.Body)
					}
					close(w.gate)
					synctest.Wait()
					if writeErr == nil && strings.Count(w.Body.String(), `"data":"0x01"`) != 3 {
						t.Fatalf("admitted aliases failed: %s", w.Body)
					}
					check(false)
				})
			})
		}
	}
}
