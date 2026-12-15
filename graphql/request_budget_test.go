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
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"

	gql "github.com/graph-gophers/graphql-go"
	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/internal/qrlapi"
	"github.com/theQRL/go-qrl/node"
	"github.com/theQRL/go-qrl/qrl/filters"
	"github.com/theQRL/go-qrl/rpc"
)

const standardIntrospectionQuery = `query IntrospectionQuery {
  __schema { queryType { name } mutationType { name } subscriptionType { name }
    types { ...FullType }
    directives { name description locations args { ...InputValue } }
  }
}
fragment FullType on __Type {
  kind name description
  fields(includeDeprecated: true) {
    name description args { ...InputValue } type { ...TypeRef }
    isDeprecated deprecationReason
  }
  inputFields { ...InputValue } interfaces { ...TypeRef }
  enumValues(includeDeprecated: true) { name description isDeprecated deprecationReason }
  possibleTypes { ...TypeRef }
}
fragment InputValue on __InputValue { name description type { ...TypeRef } defaultValue }
fragment TypeRef on __Type {
  kind name ofType { kind name ofType { kind name ofType { kind name
    ofType { kind name ofType { kind name ofType { kind name ofType { kind name } } } }
  } } }
}`

type budgetBackend struct {
	qrlapi.Backend
	blocks                 int64
	txs, dataBytes, topics int
	headerCalls            atomic.Int64
	logCalls               atomic.Int64
	headerGate             chan struct{}
	waiting                chan struct{}
	canceled               atomic.Bool
}

func (b *budgetBackend) HeaderByNumber(ctx context.Context, number rpc.BlockNumber) (*types.Header, error) {
	b.headerCalls.Add(1)
	if b.waiting != nil && number == 2 {
		close(b.waiting)
		<-ctx.Done()
		b.canceled.Store(true)
		return nil, ctx.Err()
	}
	if b.headerGate != nil {
		select {
		case <-b.headerGate:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if number == rpc.LatestBlockNumber {
		number = rpc.BlockNumber(b.blocks)
	}
	if number < 1 || int64(number) > b.blocks {
		return nil, nil
	}
	return &types.Header{Number: big.NewInt(int64(number))}, nil
}

func (b *budgetBackend) HeaderByHash(ctx context.Context, hash common.Hash512) (*types.Header, error) {
	for n := int64(1); n <= b.blocks; n++ {
		header := &types.Header{Number: big.NewInt(n)}
		if header.Hash() == hash {
			return b.HeaderByNumber(ctx, rpc.BlockNumber(n))
		}
	}
	return nil, nil
}

func (b *budgetBackend) HeaderByNumberOrHash(ctx context.Context, number rpc.BlockNumberOrHash) (*types.Header, error) {
	if n, ok := number.Number(); ok {
		return b.HeaderByNumber(ctx, n)
	}
	hash, _ := number.Hash()
	return b.HeaderByHash(ctx, hash)
}

func (b *budgetBackend) BlockByNumberOrHash(ctx context.Context, number rpc.BlockNumberOrHash) (*types.Block, error) {
	header, err := b.HeaderByNumberOrHash(ctx, number)
	if err != nil || header == nil {
		return nil, err
	}
	txs := make([]*types.Transaction, b.txs)
	for i := range txs {
		txs[i] = types.NewTx(&types.DynamicFeeTx{Nonce: uint64(i), Data: make([]byte, b.dataBytes)})
	}
	return types.NewBlockWithHeader(header).WithBody(types.Body{Transactions: txs}), nil
}

func (b *budgetBackend) BloomStatus() (uint64, uint64) { return 4096, 0 }

func (b *budgetBackend) GetLogs(ctx context.Context, _ common.Hash512, _ uint64) ([][]*types.Log, error) {
	if b.waiting != nil {
		select {
		case <-b.waiting:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	b.logCalls.Add(1)
	logs := make([][]*types.Log, b.txs)
	for i := range logs {
		logs[i] = []*types.Log{{Topics: make([]common.LogTopic, b.topics), TxHash: common.Hash512{byte(i + 1)}, Data: make([]byte, b.dataBytes)}}
	}
	return logs, nil
}

func budgetTestHandler(t *testing.T, backend interface {
	qrlapi.Backend
	filters.Backend
}, config filters.Config) *handler {
	t.Helper()
	sys := filters.NewFilterSystem(backend, config)
	s, err := parseSchema(&Resolver{backend: backend, filterSystem: sys})
	if err != nil {
		t.Fatal(err)
	}
	return &handler{Schema: s, filterSystem: sys, limiter: rpc.NewRequestLimiter(node.DefaultConfig.GraphQLMaxConcurrent),
		maxWork: node.DefaultConfig.GraphQLMaxWork, maxRetainedBytes: node.DefaultConfig.GraphQLMaxRetainedBytes}
}

func budgetTestRequest(query string) *http.Request {
	body, _ := json.Marshal(map[string]any{"query": query})
	return httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(string(body)))
}

func executeBudgetQuery(t *testing.T, h *handler, query string, wantErr string) *gql.Response {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, budgetTestRequest(query))
	var response gql.Response
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatalf("invalid response %s: %v", w.Body, err)
	}
	if wantErr == "" {
		if w.Code != http.StatusOK || len(response.Errors) != 0 {
			t.Fatalf("unexpected rejection: %s", w.Body)
		}
	} else if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), wantErr) {
		t.Fatalf("expected %q, got HTTP %d: %.1000s", wantErr, w.Code, w.Body)
	} else if len(response.Data) != 0 {
		t.Fatalf("limit failure returned partial data: %s", w.Body)
	}
	return &response
}

func TestGraphQLAggregateLogBudgets(t *testing.T) {
	for _, tt := range []struct {
		name, query, wantErr string
		config               filters.Config
		txs, dataBytes       int
	}{
		{
			name: "single oversized field", txs: 2, config: filters.Config{LogMaxResults: 1}, wantErr: "log query",
			query: `{block(number:1){logs(filter:{}){index}}}`,
		},
		{
			name: "aliases", txs: 1, config: filters.Config{LogMaxResults: 1}, wantErr: "log result budget",
			query: `{a:logs(filter:{fromBlock:1,toBlock:1}){index} b:logs(filter:{fromBlock:1,toBlock:1}){index}}`,
		},
		{
			name: "blocks", txs: 1, config: filters.Config{LogMaxResults: 1}, wantErr: "log result budget",
			query: `{blocks(from:1,to:2){logs(filter:{}){index}}}`,
		},
		{
			name: "transactions", txs: 2, config: filters.Config{LogMaxResults: 1}, wantErr: "log result budget",
			query: `{block(number:1){transactions{logs{index}}}}`,
		},
		{
			name: "fragments", txs: 1, config: filters.Config{LogMaxResults: 1}, wantErr: "log result budget",
			query: `{a:block(number:1){...L} b:block(number:1){...L}} fragment L on Block {logs(filter:{}){index}}`,
		},
		{
			name: "aggregate bytes", txs: 1, dataBytes: 1024, config: filters.Config{LogMaxBytes: 4000}, wantErr: "log byte budget",
			query: `{a:logs(filter:{fromBlock:1,toBlock:1}){data} b:logs(filter:{fromBlock:2,toBlock:2}){data}}`,
		},
		{
			name: "data aliases", txs: 1, dataBytes: 1024, config: filters.Config{LogMaxBytes: 4000}, wantErr: "response byte budget",
			query: `{logs(filter:{fromBlock:1,toBlock:1}){a:data b:data}}`,
		},
		{
			name: "transaction data aliases", txs: 1, dataBytes: 16384, config: filters.Config{LogMaxBytes: 60000}, wantErr: "response byte budget",
			query: `{block(number:1){transactions{a:inputData b:inputData}}}`,
		},
		{
			name: "exact count", txs: 1, config: filters.Config{LogMaxResults: 2},
			query: `{blocks(from:1,to:2){logs(filter:{}){index}}}`,
		},
		{
			name: "zero limits", txs: 2, dataBytes: 1024,
			query: `{blocks(from:1,to:2){transactions{logs{a:data b:data}}}}`,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &budgetBackend{blocks: 2, txs: tt.txs, dataBytes: tt.dataBytes}
			tt.config.LogMaxConcurrent = 1
			h := budgetTestHandler(t, backend, tt.config)
			executeBudgetQuery(t, h, tt.query, tt.wantErr)
			// Every new operation gets a fresh budget and admission slot.
			executeBudgetQuery(t, h, `{__typename}`, "")
		})
	}
}

func TestGraphQLAggregateScanStops(t *testing.T) {
	backend := &budgetBackend{blocks: 100, txs: 1}
	h := budgetTestHandler(t, backend, filters.Config{LogMaxResults: 2, LogMaxConcurrent: 1})
	// Either the shared budget or the long field's own cap can win the race.
	executeBudgetQuery(t, h, `{a:logs(filter:{fromBlock:1,toBlock:1}){index} b:logs(filter:{fromBlock:2,toBlock:100}){index}}`, "GraphQL request limit exceeded")
	if n := backend.logCalls.Load(); n > 5 {
		t.Fatalf("scan continued after shared budget exhaustion: %d block reads", n)
	}
	executeBudgetQuery(t, h, `{logs(filter:{fromBlock:1,toBlock:1}){index}}`, "")
}

func TestGraphQLListExpansionBudgets(t *testing.T) {
	backend := &budgetBackend{blocks: 10001, txs: 1}
	h := budgetTestHandler(t, backend, filters.Config{})
	// Isolate work accounting from the independent retained-data ceiling.
	h.maxRetainedBytes = 0
	h.maxWork = 10000
	executeBudgetQuery(t, h, `{blocks(from:1,to:10001){number}}`, "work budget")
	executeBudgetQuery(t, h, `{blocks(from:"-9223372036854775808",to:"9223372036854775807"){number}}`, "block range is too large")
	if n := backend.headerCalls.Load(); n != 0 {
		t.Fatalf("oversized range read %d headers before rejection", n)
	}
	backend.blocks, backend.txs = 1, 10001
	executeBudgetQuery(t, h, `{block(number:1){transactions{hash}}}`, "work budget")
	// A moderate list with a wide selection must reserve its expanded work first.
	backend.blocks, backend.txs = 1000, 1
	h.maxWork = 300000
	var fields strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&fields, "a%d:number ", i)
	}
	backend.headerCalls.Store(0)
	executeBudgetQuery(t, h, `{blocks(from:1,to:1000){`+fields.String()+`}}`, "work budget")
	if n := backend.headerCalls.Load(); n != 0 {
		t.Fatalf("expanded work was not reserved before reading headers: %d", n)
	}
	// Fragments, directives, and merged selections must not hide list cost.
	executeBudgetQuery(t, h, `{blocks(from:1,to:1000) @include(if:true){...Wide}} fragment Wide on Block{`+fields.String()+`}`, "work budget")
	executeBudgetQuery(t, h, `{blocks(from:1,to:1000){...{number} `+fields.String()+`}}`, "work budget")
	executeBudgetQuery(t, h, `{blocks(from:1,to:1000){... @include(if:true){number} `+fields.String()+`}}`, "work budget")
	executeBudgetQuery(t, h, `query fragment {blocks(from:1,to:1000){`+fields.String()+`}}`, "work budget")
	var halves [2]strings.Builder
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&halves[i/200], "a%d:number ", i)
	}
	executeBudgetQuery(t, h, `{blocks(from:1,to:1000){`+halves[0].String()+`} blocks(from:1,to:1000){`+halves[1].String()+`}}`, "work budget")
	if n := backend.headerCalls.Load(); n != 0 {
		t.Fatalf("combined selections bypassed reservation: %d headers", n)
	}
	backend.blocks = math.MaxInt64
	executeBudgetQuery(t, h, `{blocks(from:"9223372036854775807",to:"9223372036854775807"){number}}`, "")
}

func TestGraphQLBudgetCancelsSiblings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		backend := &budgetBackend{blocks: 2, txs: 1, dataBytes: 1024, waiting: make(chan struct{})}
		h := budgetTestHandler(t, backend, filters.Config{LogMaxBytes: 4000, LogMaxConcurrent: 1})
		ctx, cancel := context.WithCancel(t.Context())
		// Always release the blocked backend, including when cancellation regresses.
		defer func() {
			cancel()
			synctest.Wait()
		}()
		w := httptest.NewRecorder()
		done := make(chan struct{})
		go func() {
			h.ServeHTTP(w, budgetTestRequest(`{logs(filter:{fromBlock:1,toBlock:1}){a:data b:data} block(number:2){number}}`).WithContext(ctx))
			close(done)
		}()
		synctest.Wait()
		select {
		case <-done:
		default:
			t.Fatal("budget failure did not cancel the sibling backend call")
		}
		var response gql.Response
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if !backend.canceled.Load() || w.Code != http.StatusBadRequest || len(response.Data) != 0 || !strings.Contains(w.Body.String(), "response byte budget") {
			t.Fatalf("expected cancellation and an error without partial data: HTTP %d, %s", w.Code, w.Body)
		}
	})
}

func TestGraphQLEarlyAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		gate := make(chan struct{})
		unblock := sync.OnceFunc(func() { close(gate) })
		defer unblock()
		backend := &budgetBackend{blocks: 1, txs: 1, headerGate: gate}
		h := budgetTestHandler(t, backend, filters.Config{LogMaxConcurrent: 1})
		h.limiter = rpc.NewRequestLimiter(1)
		w := httptest.NewRecorder()
		go h.ServeHTTP(w, budgetTestRequest(`{block(number:1){number}}`))
		synctest.Wait()
		second := httptest.NewRecorder()
		// An empty body would fail decoding if admission moved after parsing.
		h.ServeHTTP(second, httptest.NewRequest(http.MethodPost, "/graphql", http.NoBody))
		if second.Code != http.StatusTooManyRequests || backend.headerCalls.Load() != 1 {
			t.Fatalf("second request entered traversal: HTTP %d, header reads %d", second.Code, backend.headerCalls.Load())
		}
		unblock()
		synctest.Wait()
		executeBudgetQuery(t, h, `{block(number:1){number}}`, "")
	})
}

func TestGraphQLIntrospectionBudget(t *testing.T) {
	h := budgetTestHandler(t, &budgetBackend{}, filters.Config{LogMaxBytes: 25000000, LogMaxResults: 10000})
	executeBudgetQuery(t, h, `{__schema{queryType{name} types{kind name description fields{ name description args{name description type{kind name}} type{kind name ofType{kind name}} } inputFields{name description} enumValues{name description}}}}`, "")
	// The full query used by GraphQL IDEs must remain usable at default limits.
	executeBudgetQuery(t, h, standardIntrospectionQuery, "")
	h.maxWork = 10000
	// Nested introspection lists are subject to the same work limits as chain data.
	var query strings.Builder
	query.WriteString("{")
	for i := 0; i < 350; i++ {
		fmt.Fprintf(&query, "a%d:__schema{types{name}} ", i)
	}
	query.WriteString("}")
	executeBudgetQuery(t, h, query.String(), "work budget")
}

func TestGraphQLLogLimitCompatibility(t *testing.T) {
	for _, limit := range []int{0, 50000} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			backend := &budgetBackend{blocks: 1, txs: 12000}
			h := budgetTestHandler(t, backend, filters.Config{LogMaxResults: limit})
			response := executeBudgetQuery(t, h, `{logs(filter:{fromBlock:1,toBlock:1}){index}}`, "")
			var data struct{ Logs []json.RawMessage }
			if err := json.Unmarshal(response.Data, &data); err != nil || len(data.Logs) != 12000 {
				t.Fatalf("GraphQL logs=%d, error=%v", len(data.Logs), err)
			}
			logs, err := h.filterSystem.NewRangeFilter(1, 1, nil, nil, 0).Logs(t.Context())
			if err != nil || len(logs) != len(data.Logs) {
				t.Fatalf("RPC filter logs=%d, error=%v", len(logs), err)
			}
		})
	}
	for _, count := range []int{2600, 10000} {
		t.Run(fmt.Sprintf("topics/%d", count), func(t *testing.T) {
			backend := &budgetBackend{blocks: 1, txs: count, topics: 3}
			h := budgetTestHandler(t, backend, filters.Config{LogMaxResults: 10000, LogMaxBytes: 25000000})
			executeBudgetQuery(t, h, `{logs(filter:{fromBlock:1,toBlock:1}){topics}}`, "")
		})
	}
}

// Measure the production tracer's accounting as well as the actual response.
func measureBudgetQuery(t *testing.T, h *handler, query string) (int, int, int) {
	t.Helper()
	plans := make(map[string]*selectionScope)
	if _, _, err := queryShape(query, plans); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	b := &requestBudget{cancel: cancel, plans: plans, maxWork: h.maxWork, maxRetainedBytes: h.maxRetainedBytes}
	b.maxLogs, b.maxBytes = h.filterSystem.LogQueryLimits()
	response := h.Schema.Exec(context.WithValue(ctx, requestBudgetKey{}, b), query, "", nil)
	if len(response.Errors) != 0 || b.failure() != nil {
		t.Fatalf("query failed: %v, budget: %v", response.Errors, b.failure())
	}
	// The estimate covers data; the handler separately checks the full envelope.
	return b.bytes, len(response.Data), b.work
}

func TestGraphQLByteEstimateCompatibility(t *testing.T) {
	backend := &budgetBackend{blocks: 100}
	h := budgetTestHandler(t, backend, filters.Config{LogMaxBytes: 25000000})
	var fields strings.Builder
	names := []string{"hash", "number", "gasUsed", "gasLimit", "timestamp", "stateRoot", "transactionsRoot", "receiptsRoot"}
	for i := 0; i < 300; i++ {
		fmt.Fprintf(&fields, "a%d:%s ", i, names[i%len(names)])
	}
	query := `{blocks(from:1,to:100){` + fields.String() + `}}`
	for name, query := range map[string]string{"blocks": query, "introspection": standardIntrospectionQuery} {
		t.Run(name, func(t *testing.T) {
			estimated, actual, _ := measureBudgetQuery(t, h, query)
			t.Logf("estimated=%d actual=%d", estimated, actual)
			if estimated < actual {
				t.Fatalf("byte estimate undercounts response data: %d for %d actual bytes", estimated, actual)
			}
			if estimated > actual*3/2 {
				t.Fatalf("excessive byte estimate: %d for %d actual bytes", estimated, actual)
			}
			limited := budgetTestHandler(t, backend, filters.Config{LogMaxBytes: actual * 3 / 2})
			executeBudgetQuery(t, limited, query, "")
		})
	}
	// This previously rejected a roughly 51 KB schema response with a 2 MB cap.
	h = budgetTestHandler(t, backend, filters.Config{LogMaxBytes: 100000})
	executeBudgetQuery(t, h, standardIntrospectionQuery, "")
	// A real byte overflow still fails before a partial result can be returned.
	h = budgetTestHandler(t, backend, filters.Config{LogMaxBytes: 10000})
	executeBudgetQuery(t, h, standardIntrospectionQuery, "response byte budget")
}

type unmeteredResolver struct{ payload string }

func (r *unmeteredResolver) Payload() string { return r.payload }

func TestGraphQLFinalResponseSize(t *testing.T) {
	// Deliberately omit the budget tracer: the handler must still enforce its
	// final checks when a resolver misses accounting, including error envelopes.
	payload := strings.Repeat("x", 200)
	data, err := json.Marshal(map[string]string{"payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(&gql.Response{Data: data})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, query string
		limit       int
		wantErr     string
	}{
		{"data exceeds cap", `{payload}`, 128, "response byte budget"},
		{"envelope exceeds cap", `{payload}`, len(data), "response byte budget"},
		{"error exceeds cap", `{` + strings.Repeat("z", 140) + `}`, 128, "response byte budget"},
		{"exact envelope cap", `{payload}`, len(encoded), ""},
		{"disabled", `{payload}`, 0, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s, err := gql.ParseSchema(`type Query { payload: String! }`, &unmeteredResolver{payload: payload})
			if err != nil {
				t.Fatal(err)
			}
			sys := filters.NewFilterSystem(&budgetBackend{}, filters.Config{LogMaxBytes: tt.limit})
			h := &handler{Schema: s, filterSystem: sys}
			executeBudgetQuery(t, h, tt.query, tt.wantErr)
		})
	}
}

func TestGraphQLAliasWorkCompatibility(t *testing.T) {
	backend := &budgetBackend{blocks: 60, txs: 20}
	h := budgetTestHandler(t, backend, filters.Config{LogMaxResults: 10000, LogMaxBytes: 25000000})
	selection := `transactions{a:hash b:hash c:hash d:hash e:hash f:hash}`
	var aliases strings.Builder
	aliases.WriteString("{")
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&aliases, "a%d:block(number:%d){%s} ", i, i, selection)
	}
	aliases.WriteString("}")
	rangeQuery := `{blocks(from:1,to:60){` + selection + `}}`
	_, _, aliasWork := measureBudgetQuery(t, h, aliases.String())
	_, _, rangeWork := measureBudgetQuery(t, h, rangeQuery)
	if aliasWork > rangeWork*11/10 || rangeWork > aliasWork*11/10 {
		t.Fatalf("query shape multiplied work: aliases=%d range=%d", aliasWork, rangeWork)
	}
	for _, query := range []string{aliases.String(), rangeQuery} {
		executeBudgetQuery(t, h, query, "")
	}
	h.maxWork = 1000
	executeBudgetQuery(t, h, rangeQuery, "work budget")
	h.maxWork = 0
	executeBudgetQuery(t, h, rangeQuery, "")
}

func TestGraphQLAdmissionIndependentOfRPCLogs(t *testing.T) {
	backend := &budgetBackend{blocks: 1, txs: 1}
	h := budgetTestHandler(t, backend, filters.Config{LogMaxConcurrent: 4})
	for i := 0; i < 4; i++ {
		ctx, release := rpc.WithRequestScope(t.Context())
		defer release()
		if _, err := h.filterSystem.NewRangeFilter(1, 1, nil, nil, 0).Logs(ctx); err != nil {
			t.Fatal(err)
		}
	}
	executeBudgetQuery(t, h, `{__typename}`, "")
	executeBudgetQuery(t, h, `{block(number:1){number}}`, "")
	executeBudgetQuery(t, h, `{logs(filter:{fromBlock:1,toBlock:1}){index}}`, "too many concurrent requests")
}

type gzipFinalizationWriter struct {
	*httptest.ResponseRecorder
	returned, blocked atomic.Bool
	gate              chan struct{}
}

func (w *gzipFinalizationWriter) Write(p []byte) (int, error) {
	if w.returned.Load() {
		w.blocked.Store(true)
		<-w.gate
	}
	return w.ResponseRecorder.Write(p)
}

func TestGraphQLAdmissionThroughWrite(t *testing.T) {
	for _, limit := range []int{0, 4} {
		t.Run(fmt.Sprint(limit), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				backend := &budgetBackend{blocks: 1, txs: 1}
				h := budgetTestHandler(t, backend, filters.Config{LogMaxConcurrent: 4})
				h.limiter = rpc.NewRequestLimiter(limit)
				gate := make(chan struct{})
				unblock := sync.OnceFunc(func() { close(gate) })
				defer unblock()
				var writers []*gzipFinalizationWriter
				for i := 0; i < 4; i++ {
					w := &gzipFinalizationWriter{ResponseRecorder: httptest.NewRecorder(), gate: gate}
					writers = append(writers, w)
					inner := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
						h.ServeHTTP(rw, r)
						w.returned.Store(true)
					})
					stack := node.NewHTTPHandlerStack(inner, nil, []string{"*"}, nil)
					req := budgetTestRequest(`{__typename}`)
					req.Header.Set("Accept-Encoding", "gzip")
					go stack.ServeHTTP(w, req)
				}
				synctest.Wait()
				for _, w := range writers {
					if !w.returned.Load() || !w.blocked.Load() {
						t.Fatal("writer did not block during gzip finalisation after the handler returned")
					}
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, budgetTestRequest(`{__typename}`))
				want := http.StatusOK
				if limit > 0 {
					want = http.StatusTooManyRequests
				}
				if w.Code != want {
					t.Fatalf("GraphQL admission got HTTP %d, want %d", w.Code, want)
				}
				ctx, release := rpc.WithRequestScope(t.Context())
				defer release()
				if _, err := h.filterSystem.NewRangeFilter(1, 1, nil, nil, 0).Logs(ctx); err != nil {
					t.Fatalf("non-log GraphQL operations consumed RPC log capacity: %v", err)
				}
				unblock()
				synctest.Wait()
				executeBudgetQuery(t, h, `{__typename}`, "")
			})
		})
	}
}
