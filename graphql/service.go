// Copyright 2019 The go-ethereum Authors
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

package graphql

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/graph-gophers/graphql-go"
	gqlErrors "github.com/graph-gophers/graphql-go/errors"
	"github.com/theQRL/go-qrl/internal/qrlapi"
	"github.com/theQRL/go-qrl/node"
	"github.com/theQRL/go-qrl/qrl/filters"
	"github.com/theQRL/go-qrl/rpc"
)

// maxQueryDepth limits the maximum field nesting depth allowed in GraphQL queries.
const maxQueryDepth = 20

// maxRequestBodySize limits the size of incoming GraphQL request bodies.
const maxRequestBodySize = 5 * 1024 * 1024

type handler struct {
	Schema           *graphql.Schema
	filterSystem     *filters.FilterSystem
	limiter          *rpc.RequestLimiter
	maxWork          int
	maxRetainedBytes int
}

func (h handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, release := rpc.WithRequestScope(r.Context())
	defer release()
	// GraphQL has its own admission pool. Log fields also acquire the shared
	// RPC log slot later; inexpensive queries do not consume RPC log capacity.
	if h.limiter != nil {
		if err := h.limiter.Acquire(ctx); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			json.NewEncoder(w).Encode(&graphql.Response{Errors: []*gqlErrors.QueryError{{Message: err.Error()}}})
			return
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodySize)

	var params struct {
		Query         string         `json:"query"`
		OperationName string         `json:"operationName"`
		Variables     map[string]any `json:"variables"`
	}
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(&params); err != nil {
		writeRequestError(w, err)
		return
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		if err == nil {
			err = errors.New("unexpected content after JSON value")
		}
		writeRequestError(w, err)
		return
	}
	plans := make(map[string]*selectionScope)
	queryCost, _, err := queryShape(params.Query, plans)
	// Argument packing happens before resolver hooks. Bound amplification of
	// large variables or literals reused by aliases and fragments there too.
	if err == nil && dec.InputOffset() > int64(maxInputWork/queryCost) {
		err = errors.New("GraphQL query exceeds input expansion budget")
	}
	if err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		json.NewEncoder(w).Encode(&graphql.Response{Errors: []*gqlErrors.QueryError{{Message: err.Error()}}})
		return
	}

	var (
		responded sync.Once
		timer     *time.Timer
		cancel    context.CancelFunc
	)
	ctx, cancel = context.WithCancel(ctx)
	defer cancel()
	ctx, cancelBudget := context.WithCancelCause(ctx)
	defer cancelBudget(nil)
	budget := &requestBudget{cancel: cancelBudget, plans: plans, maxWork: h.maxWork, maxRetainedBytes: h.maxRetainedBytes}
	if h.filterSystem != nil {
		budget.maxLogs, budget.maxBytes = h.filterSystem.LogQueryLimits()
	}
	ctx = context.WithValue(ctx, requestBudgetKey{}, budget)

	if timeout, ok := rpc.ContextRequestTimeout(ctx); ok {
		timer = time.AfterFunc(timeout, func() {
			responded.Do(func() {
				// Cancel request handling.
				cancel()

				// Create the timeout response.
				response := &graphql.Response{
					Errors: []*gqlErrors.QueryError{{Message: "request timed out"}},
				}
				responseJSON, err := json.Marshal(response)
				if err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}

				// Setting this disables gzip compression in package node.
				w.Header().Set("Transfer-Encoding", "identity")

				// Flush the response. Since we are writing close to the response timeout,
				// chunked transfer encoding must be disabled by setting content-length.
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Length", strconv.Itoa(len(responseJSON)))
				w.Write(responseJSON)
				if flush, ok := w.(http.Flusher); ok {
					flush.Flush()
				}
			})
		})
	}

	response := h.Schema.Exec(ctx, params.Query, params.OperationName, params.Variables)
	if err := budget.failure(); err != nil {
		response = &graphql.Response{Errors: []*gqlErrors.QueryError{{Message: err.Error()}}}
	} else if budget.maxBytes > 0 && len(response.Data) > budget.maxBytes {
		response = responseLimitError()
	}
	if timer != nil {
		timer.Stop()
	}
	responded.Do(func() {
		responseJSON, err := json.Marshal(response)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// Resolver budgets prevent accumulation. This final check also covers the
		// response envelope and validation errors before anything is written.
		if budget.maxBytes > 0 && len(responseJSON) > budget.maxBytes {
			response = responseLimitError()
			responseJSON, _ = json.Marshal(response)
		}
		w.Header().Set("Content-Type", "application/json")
		if len(response.Errors) > 0 {
			w.WriteHeader(http.StatusBadRequest)
		}
		w.Write(responseJSON)
	})
}

func responseLimitError() *graphql.Response {
	return &graphql.Response{Errors: []*gqlErrors.QueryError{{Message: "GraphQL request limit exceeded: response byte budget"}}}
}

func writeRequestError(w http.ResponseWriter, err error) {
	var maxBytesErr *http.MaxBytesError
	if errors.As(err, &maxBytesErr) {
		http.Error(w, err.Error(), http.StatusRequestEntityTooLarge)
		return
	}
	http.Error(w, err.Error(), http.StatusBadRequest)
}

// New constructs a new GraphQL service instance.
func New(stack *node.Node, backend qrlapi.Backend, filterSystem *filters.FilterSystem, cors, vhosts []string) error {
	_, err := newHandler(stack, backend, filterSystem, cors, vhosts)
	return err
}

// newHandler returns a new `http.Handler` that will answer GraphQL queries.
// It additionally exports an interactive query browser on the / endpoint.
func newHandler(stack *node.Node, backend qrlapi.Backend, filterSystem *filters.FilterSystem, cors, vhosts []string) (*handler, error) {
	q := Resolver{backend, filterSystem}

	s, err := parseSchema(&q)
	if err != nil {
		return nil, err
	}
	cfg := stack.Config()
	if cfg.GraphQLMaxConcurrent < 0 || cfg.GraphQLMaxWork < 0 || cfg.GraphQLMaxRetainedBytes < 0 {
		return nil, errors.New("GraphQL limits must be non-negative")
	}
	h := handler{Schema: s, filterSystem: filterSystem,
		limiter: rpc.NewRequestLimiter(cfg.GraphQLMaxConcurrent), maxWork: cfg.GraphQLMaxWork,
		maxRetainedBytes: cfg.GraphQLMaxRetainedBytes}
	handler := node.NewHTTPHandlerStack(h, cors, vhosts, nil)

	stack.RegisterHandler("GraphQL UI", "/graphql/ui", GraphiQL{})
	stack.RegisterHandler("GraphQL UI", "/graphql/ui/", GraphiQL{})
	stack.RegisterHandler("GraphQL", "/graphql", handler)
	stack.RegisterHandler("GraphQL", "/graphql/", handler)

	return &h, nil
}

func parseSchema(resolver *Resolver) (*graphql.Schema, error) {
	tracer := new(budgetTracer)
	s, err := graphql.ParseSchema(schema, resolver, graphql.MaxDepth(maxQueryDepth), graphql.Tracer(tracer))
	if err != nil {
		return nil, err
	}
	tracer.inspect(s.ASTSchema())
	return s, nil
}
