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
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	gql "github.com/graph-gophers/graphql-go"
	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/common/hexutil"
	"github.com/theQRL/go-qrl/core/bloombits"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/internal/testutil"
	"github.com/theQRL/go-qrl/params"
	"github.com/theQRL/go-qrl/qrl/filters"
)

type scanBudgetBackend struct {
	*budgetBackend
	indexed      bool
	indexedCalls atomic.Int64
}

func (b *scanBudgetBackend) BloomStatus() (uint64, uint64) {
	if b.indexed {
		return 8, uint64(b.blocks) / 8
	}
	return 8, 0
}

func (b *scanBudgetBackend) ServiceFilter(context.Context, *bloombits.MatcherSession) {
	// These tests have no bloom criteria, so the matcher needs no bitset reads.
	b.indexedCalls.Add(1)
}

func TestGraphQLLogScanWork(t *testing.T) {
	for _, indexed := range []bool{false, true} {
		t.Run(fmt.Sprint(indexed), func(t *testing.T) {
			backend := &scanBudgetBackend{budgetBackend: &budgetBackend{blocks: 100}, indexed: indexed}
			h := budgetTestHandler(t, backend, filters.Config{})
			h.maxWork = 10
			query := `{logs(filter:{fromBlock:1,toBlock:100}){index}}`
			executeBudgetQuery(t, h, query, "work budget")
			if backend.headerCalls.Load() != 0 || backend.indexedCalls.Load() != 0 {
				t.Fatal("oversized empty scan started backend work")
			}
			// Two root-field units plus the inclusive range; no matching results.
			h.maxWork = 102
			executeBudgetQuery(t, h, query, "")
			if backend.headerCalls.Load() != 100 || (indexed && backend.indexedCalls.Load() == 0) {
				t.Fatal("empty-scan control did not traverse the requested range")
			}
			backend.headerCalls.Store(0)
			h.maxWork = 0
			executeBudgetQuery(t, h, query, "")
			if backend.headerCalls.Load() != 100 {
				t.Fatal("zero work limit did not disable scan accounting")
			}
			// The same filter remains unrestricted for ordinary RPC callers.
			backend.headerCalls.Store(0)
			h.maxWork = 1
			logs, err := h.filterSystem.NewRangeFilter(1, 100, nil, nil, 0).Logs(t.Context())
			if err != nil || len(logs) != 0 || backend.headerCalls.Load() != 100 {
				t.Fatalf("RPC scan behavior changed: %v", err)
			}
		})
	}
}

func TestGraphQLLogFilterLimits(t *testing.T) {
	addresses := fmt.Sprintf("[%q,%q]", common.Address{1}.Hex(), common.Address{2}.Hex())
	topics := fmt.Sprintf("[[%q,%q]]", common.LogTopic{1}.Hex(), common.LogTopic{2}.Hex())
	limits := filters.Config{RangeLimit: 2, LogQueryLimit: 1}
	for _, tt := range []struct {
		name, query, wantErr string
	}{
		{"range", `{logs(filter:{fromBlock:1,toBlock:4}){index}}`, "exceed maximum block range 2"},
		{"latest", `{logs(filter:{fromBlock:1}){index}}`, "exceed maximum block range 2"},
		{"addresses", `{block(number:1){logs(filter:{addresses:` + addresses + `}){index}}}`, "exceed max addresses or topics"},
		{"alternatives", `{logs(filter:{topics:` + topics + `}){index}}`, "exceed max addresses or topics"},
		{"positions", `{logs(filter:{topics:[[],[],[],[],[]]}){index}}`, "exceed max topics"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &budgetBackend{blocks: 4}
			h := budgetTestHandler(t, backend, limits)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, budgetTestRequest(tt.query))
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), tt.wantErr) {
				t.Fatalf("want HTTP 400 with %q, got %d: %s", tt.wantErr, w.Code, w.Body)
			}
			if backend.logCalls.Load() != 0 {
				t.Fatal("invalid filter fetched logs")
			}
		})
	}

	// RangeLimit measures end minus begin. GraphQL work counts both endpoints.
	h := budgetTestHandler(t, &budgetBackend{blocks: 4}, limits)
	executeBudgetQuery(t, h, `{logs(filter:{fromBlock:2,toBlock:4}){index}}`, "")
	h = budgetTestHandler(t, &budgetBackend{blocks: 4}, filters.Config{})
	executeBudgetQuery(t, h, `{logs(filter:{fromBlock:1,toBlock:4,addresses:`+addresses+`,topics:`+topics+`}){index}}`, "")
}

func TestGraphQLLogScanReservations(t *testing.T) {
	for _, tt := range []struct {
		name, query string
		work        int
		maxReads    int64
	}{
		{"latest", `{logs(filter:{fromBlock:1,toBlock:-2}){index}}`, 10, 1},
		{"inclusive overflow", `{logs(filter:{fromBlock:0,toBlock:"9223372036854775807"}){index}}`, 10, 0},
		{"aliases", `{a:logs(filter:{fromBlock:1,toBlock:6}){index} b:logs(filter:{fromBlock:7,toBlock:12}){index}}`, 15, 6},
		{"block", `{block(number:1){logs(filter:{}){index}}}`, 4, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &budgetBackend{blocks: 100}
			h := budgetTestHandler(t, backend, filters.Config{})
			h.maxWork = tt.work
			executeBudgetQuery(t, h, tt.query, "work budget")
			if n := backend.headerCalls.Load(); n > tt.maxReads {
				t.Fatalf("budget failure allowed %d header reads, want at most %d", n, tt.maxReads)
			}
		})
	}
	backend := &budgetBackend{blocks: 1, txs: 1}
	h := budgetTestHandler(t, backend, filters.Config{})
	h.maxWork = 3 // root and scan fit; the matching result must still be charged.
	executeBudgetQuery(t, h, `{logs(filter:{fromBlock:1,toBlock:1}){index}}`, "work budget")
}

type mutationBudgetBackend struct {
	*budgetBackend
	submitted atomic.Int64
}

func (b *mutationBudgetBackend) ChainConfig() *params.ChainConfig {
	return params.AllBeaconProtocolChanges
}
func (b *mutationBudgetBackend) RPCTxFeeCap() float64 { return 0 }
func (b *mutationBudgetBackend) SendTx(ctx context.Context, tx *types.Transaction) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := types.Sender(types.NewZondSigner(b.ChainConfig().ChainID), tx); err != nil {
		return err
	}
	b.submitted.Add(1)
	return nil
}

func TestGraphQLMutationPreflight(t *testing.T) {
	wallet := testutil.LoadAccount(t, "dave").Wallet(t)
	to := common.Address(wallet.GetAddress())
	var fields [2]string
	hashes := make(map[string]common.Hash512)
	for i, alias := range []string{"a", "b"} {
		tx, err := types.SignNewTx(wallet, types.NewZondSigner(params.AllBeaconProtocolChanges.ChainID), &types.DynamicFeeTx{
			Nonce: uint64(i), To: &to, Value: big.NewInt(1), Gas: params.TxGas, GasFeeCap: big.NewInt(1),
		})
		if err != nil {
			t.Fatal(err)
		}
		data, err := tx.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		fields[i] = fmt.Sprintf(`%s:sendRawTransaction(data:%q)`, alias, hexutil.Encode(data))
		hashes[alias] = tx.Hash()
	}
	single := "mutation{" + fields[0] + "}"
	double := "mutation{" + strings.Join(fields[:], " ") + "}"
	encodedSingle, _ := json.Marshal(map[string]any{"data": map[string]common.Hash512{"a": hashes["a"]}})
	encodedDouble, _ := json.Marshal(map[string]any{"data": hashes})
	for _, tt := range []struct {
		name, query, operation, wantErr string
		work, bytes                     int
		wantSubmitted                   int64
	}{
		{"exact budgets", double, "", "", 2, len(encodedDouble), 2},
		{"work before submission", double, "", "work budget", 1, 25000000, 0},
		{"bytes before submission", double, "", "response byte budget", 2, len(encodedDouble) - 1, 0},
		{"envelope before submission", single, "", "response byte budget", 1, len(encodedSingle) - 1, 0},
		{"single exact response", single, "", "", 1, len(encodedSingle), 1},
		{"disabled", double, "", "", 0, 0, 2},
		{"merged field", "mutation{" + fields[0] + " " + fields[0] + "}", "", "", 1, len(encodedSingle), 1},
		{"merged fragment", "mutation{...M ...M} fragment M on Mutation{" + fields[0] + "}", "", "", 1, len(encodedSingle), 1},
		{"fragment budget", "mutation{...M} fragment M on Mutation{" + strings.Join(fields[:], " ") + "}", "", "work budget", 1, 0, 0},
		{"selected operation", "query Q{__typename} mutation M{" + fields[0] + "} mutation N{" + strings.Join(fields[:], " ") + "}", "M", "", 1, len(encodedSingle), 1},
		{"selected query", "query Q{__typename} " + strings.Replace(double, "mutation{", "mutation M{", 1), "Q", "", 1, 100, 0},
		{"skipped field reservation", "mutation{" + fields[0] + " " + fields[1] + " @skip(if:true)}", "", "work budget", 1, 0, 0},
		{"typename", "mutation{kind:__typename " + fields[0] + "}", "", "", 2, 0, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			backend := &mutationBudgetBackend{budgetBackend: &budgetBackend{}}
			h := budgetTestHandler(t, backend, filters.Config{LogMaxBytes: tt.bytes})
			h.maxWork = tt.work
			body, _ := json.Marshal(map[string]string{"query": tt.query, "operationName": tt.operation})
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(string(body))))
			var response gql.Response
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			if tt.wantErr == "" {
				if w.Code != http.StatusOK || len(response.Errors) != 0 {
					t.Fatalf("unexpected rejection: %s", w.Body)
				}
			} else if w.Code != http.StatusBadRequest || len(response.Data) != 0 || !strings.Contains(w.Body.String(), tt.wantErr) {
				t.Fatalf("expected %q without partial data, got %s", tt.wantErr, w.Body)
			}
			if n := backend.submitted.Load(); n != tt.wantSubmitted {
				t.Fatalf("submitted %d transactions, want %d", n, tt.wantSubmitted)
			}
		})
	}
}
