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
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/theQRL/go-qrl/internal/testutil"
	"github.com/theQRL/go-qrl/qrl/filters"
)

func TestQueryShape(t *testing.T) {
	for _, query := range []string{
		`{__typename}`,
		`query fragment {__typename}`,
		`query Q($from:Long=1){blocks(from:$from,to:2){...B}} fragment B on Block {number}`,
		"{a:block(number:1){...B} b:block(number:2){...B}} # fragment Fake { ...Fake }\nfragment B on Block {number}",
		`query Q($s:String="fragment F { ...F }"){__typename}`,
		`{block(number:1){... on Block{number}}}`,
		`{block(number:1){...{number} ... @include(if:true){hash}}}`,
		`query Q($v:FilterCriteria={fromBlock:1,topics:[["abc"]]}){logs(filter:$v){data}}`,
	} {
		if cost, _, err := queryShape(query, make(map[string]*selectionScope)); err != nil || cost < 1 || cost > maxQueryTokens {
			t.Fatalf("valid query %q: cost=%d, err=%v", query, cost, err)
		}
	}
	plain, _, _ := queryShape(`{block(number:1){number}}`, nil)
	commented, _, _ := queryShape("{block(number:1),{number}} # ignored ...F\n", nil)
	if plain != commented {
		t.Fatalf("commas/comments affect token cost: %d != %d", plain, commented)
	}
	for _, query := range []string{
		`{...A} fragment A on Query {...A}`,
		`{...A} fragment A on Query {...B} fragment B on Query {...A}`,
		`{__typename} fragment A on Query {__typename} fragment A on Query {__typename}`,
		`{` + strings.Repeat("x", maxQueryName+1) + `:__typename}`,
		strings.Repeat("{", maxSyntaxDepth+1),
		`{` + strings.Repeat("__typename ", maxQueryTokens) + `}`,
	} {
		if _, _, err := queryShape(query, make(map[string]*selectionScope)); err == nil {
			t.Fatalf("accepted excessive query: %.100s", query)
		}
	}
}

func TestGraphQLFragmentExpansionRejectedBeforeExecution(t *testing.T) {
	var query strings.Builder
	query.WriteString(`{...F0}`)
	for i := 0; i < 16; i++ {
		fmt.Fprintf(&query, " fragment F%d on Query {...F%d ...F%d}", i, i+1, i+1)
	}
	query.WriteString(` fragment F16 on Query {block(number:1){number}}`)
	backend := &budgetBackend{blocks: 1, txs: 1}
	h := budgetTestHandler(t, backend, filters.Config{LogMaxConcurrent: 1})
	executeBudgetQuery(t, h, query.String(), "expanded GraphQL query")
	if backend.headerCalls.Load() != 0 {
		t.Fatal("fragment expansion reached the backend")
	}
	executeBudgetQuery(t, h, `{block(number:1){number}}`, "")
}

func TestGraphQLInputExpansion(t *testing.T) {
	backend := &budgetBackend{blocks: 1, txs: 1}
	h := budgetTestHandler(t, backend, filters.Config{LogMaxConcurrent: 1})
	addresses := make([]string, 1000)
	address := testutil.LoadAccount(t, "dave").Address
	for i := range addresses {
		addresses[i] = address
	}
	for _, aliases := range []int{1, 50} {
		query := `query Q($filter:FilterCriteria!){`
		for i := 0; i < aliases; i++ {
			query += fmt.Sprintf("a%d:logs(filter:$filter){data} ", i)
		}
		query += `}`
		body, _ := json.Marshal(map[string]any{
			"query": query,
			"variables": map[string]any{"filter": map[string]any{
				"fromBlock": 1, "toBlock": 1, "addresses": addresses,
			}},
		})
		backend.headerCalls.Store(0)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/graphql", strings.NewReader(string(body))))
		if aliases == 1 {
			if w.Code != http.StatusOK || backend.headerCalls.Load() == 0 {
				t.Fatalf("valid control did not reach the backend: %s", w.Body)
			}
		} else {
			if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "input expansion budget") {
				t.Fatalf("amplified arguments accepted: %s", w.Body)
			}
			if backend.headerCalls.Load() != 0 {
				t.Fatal("argument expansion reached the backend")
			}
		}
	}
}

func FuzzQueryShape(f *testing.F) {
	for _, seed := range []string{"", "fragment", "fragment A", "fragment A on Query", "fragment A on Query {}", "fragment A on Query @x(v:{a:1}){...B}", `{x(a:"..."){y}}`, "}fragment\x00"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input string) {
		if len(input) > maxRequestBodySize {
			t.Skip()
		}
		cost, name, err := queryShape(input, make(map[string]*selectionScope))
		if err == nil && (cost < 1 || cost > maxQueryTokens || name > maxQueryName) {
			t.Fatalf("invalid bounds: cost %d, name %d", cost, name)
		}
	})
}
