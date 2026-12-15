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
	"errors"
	"fmt"
	"math/big"
	"reflect"
	"strings"
	"sync"

	"github.com/graph-gophers/graphql-go/introspection"
	"github.com/graph-gophers/graphql-go/trace"
	gqlTypes "github.com/graph-gophers/graphql-go/types"
	"github.com/theQRL/go-qrl/common/hexutil"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/qrl/filters"
	"github.com/theQRL/go-qrl/rpc"
)

type requestBudgetKey struct{}
type selectionScopeKey struct{}
type introspectionBudgetKey struct{}

type requestBudget struct {
	mu                          sync.Mutex
	cancel                      context.CancelCauseFunc
	err                         error
	maxLogs, maxBytes, maxWork  int
	maxRetainedBytes            int
	plans                       map[string]*selectionScope
	logs, logBytes, bytes, work int
	metadata                    sync.Map
	retained                    uint64
	retainedObjects             map[any]struct{}
}

func budgetFromContext(ctx context.Context) *requestBudget {
	b, _ := ctx.Value(requestBudgetKey{}).(*requestBudget)
	return b
}

func logBudget(ctx context.Context) func(*types.Log) error {
	if b := budgetFromContext(ctx); b != nil {
		return func(log *types.Log) error { return b.addLogs([]*types.Log{log}, selectionCost(ctx)) }
	}
	return nil
}

func logScanBudget(ctx context.Context) func(uint64) error {
	if b := budgetFromContext(ctx); b != nil {
		return b.addScanWork
	}
	return nil
}

func selectionCost(ctx context.Context) int {
	scope, _ := ctx.Value(selectionScopeKey{}).(*selectionScope)
	if scope == nil {
		return 1
	}
	return 1 + scope.width
}

func (b *requestBudget) failure() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

// fail is called with b.mu held. Cancelling the operation stops sibling resolvers
// and log scans. The handler reports this cause instead of partial results.
func (b *requestBudget) fail(message string) error {
	if b.err == nil {
		b.err = fmt.Errorf("GraphQL request limit exceeded: %s", message)
		b.cancel(b.err)
	}
	return b.err
}

func (b *requestBudget) reject(message string) error {
	if b == nil {
		return fmt.Errorf("GraphQL request limit exceeded: %s", message)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.fail(message)
}

func logQueryError(ctx context.Context, err error) error {
	var limit rpc.Error
	if b := budgetFromContext(ctx); b != nil && errors.As(err, &limit) && limit.ErrorCode() == -32005 {
		return b.reject("log query: " + err.Error())
	}
	return err
}

func (b *requestBudget) addBytes(n int) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	if b.maxBytes > 0 {
		if n < 0 || n > b.maxBytes-b.bytes {
			return b.fail("response byte budget")
		}
		b.bytes += n
	}
	return nil
}

// addItems reserves list storage and immediate field fan-out before the executor
// allocates buffers or starts child resolvers. Executed fields also cost one unit.
// There is no independent item ceiling: the explicit GraphQL work setting controls
// this budget, and log results retain their own configurable count limit.
func (b *requestBudget) addItems(n uint64, cost int) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	if b.maxWork > 0 {
		if n > uint64((b.maxWork-b.work)/cost) {
			return b.fail("work budget")
		}
		b.work += int(n) * cost
	}
	// Commas and object delimiters; scalar list payloads are charged separately.
	if b.maxBytes > 0 {
		if n > uint64((b.maxBytes-b.bytes)/3) {
			return b.fail("response byte budget")
		}
		b.bytes += int(n) * 3
	}
	return nil
}

func (b *requestBudget) addWork(n int) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	if b.maxWork > 0 {
		if n < 0 || n > b.maxWork-b.work {
			return b.fail("work budget")
		}
		b.work += n
	}
	return nil
}

// Scan work is independent of matching-result work and response bytes. Accept
// uint64 counts so even the largest inclusive block ranges cannot overflow int.
func (b *requestBudget) addScanWork(blocks uint64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	if b.maxWork > 0 {
		if blocks > uint64(b.maxWork-b.work) {
			return b.fail("work budget")
		}
		b.work += int(blocks)
	}
	return nil
}

func (b *requestBudget) addLogs(logs []*types.Log, cost int) error {
	if b == nil {
		return nil
	}
	if err := b.addItems(uint64(len(logs)), cost); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.err != nil {
		return b.err
	}
	if b.maxLogs > 0 {
		if len(logs) > b.maxLogs-b.logs {
			return b.fail("log result budget")
		}
		b.logs += len(logs)
	}
	if b.maxBytes > 0 {
		for _, log := range logs {
			n := filters.EstimateLogJSONBytes(log)
			if n < 0 || n > b.maxBytes-b.logBytes {
				return b.fail("log byte budget")
			}
			b.logBytes += n
		}
	}
	if b.maxRetainedBytes > 0 {
		for _, log := range logs {
			if err := b.retainLogLocked(log); err != nil {
				return err
			}
		}
	}
	return nil
}

// responseBytes charges each selected occurrence, so data aliases cannot multiply
// a log or transaction's payload without consuming the operation's byte budget.
func responseBytes(ctx context.Context, data []byte) (hexutil.Bytes, error) {
	if err := budgetFromContext(ctx).addBytes(2 * len(data)); err != nil {
		return nil, err
	}
	return data, nil
}

// BigInt has no schema width limit. Charge its actual hexadecimal width before
// encoding, beyond the five-byte zero value already reserved by the tracer.
func responseBig(ctx context.Context, value *big.Int) (hexutil.Big, error) {
	if value == nil {
		return hexutil.Big{}, nil
	}
	size := max(1, (value.BitLen()+3)/4) + 4
	if value.Sign() < 0 {
		size++
	}
	if err := budgetFromContext(ctx).addBytes(size - 5); err != nil {
		return hexutil.Big{}, err
	}
	return hexutil.Big(*value), nil
}

func responseBigPtr(ctx context.Context, value *big.Int) (*hexutil.Big, error) {
	if value == nil {
		return nil, nil
	}
	result, err := responseBig(ctx, value)
	if err != nil {
		return nil, err
	}
	return &result, nil
}

type budgetTracer struct {
	trace.OpenTracingTracer
	schema     *gqlTypes.Schema
	fieldBytes map[string]map[string]int
}

func (t *budgetTracer) TraceQuery(ctx context.Context, query, operation string, vars map[string]interface{}, varTypes map[string]*introspection.Type) (context.Context, trace.TraceQueryFinishFunc) {
	if b := budgetFromContext(ctx); b != nil {
		scope := b.plans[operation]
		if scope != nil && scope.mutation {
			b.preflightMutation(scope)
		}
		ctx = context.WithValue(ctx, selectionScopeKey{}, scope)
	}
	return t.OpenTracingTracer.TraceQuery(ctx, query, operation, vars, varTypes)
}

// Mutations currently return only fixed-size transaction hashes or __typename.
// Reserve the selected operation's complete successful response and work before
// any side effect. Skipped selections are included conservatively, as elsewhere
// in the selection plan. Runtime resolver errors are not transactional.
func (b *requestBudget) preflightMutation(scope *selectionScope) {
	// For each field below, alias+4 includes its key punctuation and a comma.
	// Ten more bytes cover the data object and the outer {"data":...} envelope,
	// subtracting the unused final comma.
	if b.addBytes(10) != nil {
		return
	}
	for _, field := range scope.variants[0].children {
		var size int
		switch field.name {
		case "sendRawTransaction":
			size = 132 // quoted 0x-prefixed 64-byte hash
		case "__typename":
			size = len("Mutation") + 2
		default:
			b.reject("unsupported mutation field accounting")
			return
		}
		if b.addWork(1) != nil || b.addBytes(len(field.alias)+4+size) != nil {
			return
		}
	}
}

func (t *budgetTracer) TraceField(ctx context.Context, label, typeName, fieldName string, trivial bool, args map[string]any) (context.Context, trace.TraceFieldFinishFunc) {
	if b := budgetFromContext(ctx); b != nil && ctx.Value(introspectionBudgetKey{}) == nil {
		parent, _ := ctx.Value(selectionScopeKey{}).(*selectionScope)
		var scope *selectionScope
		if parent != nil {
			scope = parent.fields[fieldName]
		}
		if scope == nil {
			b.reject("missing field accounting")
			return t.OpenTracingTracer.TraceField(ctx, label, typeName, fieldName, trivial, args)
		}
		ctx = context.WithValue(ctx, selectionScopeKey{}, scope)
		if parent.mutation {
			// Every root mutation field was charged before execution began.
			return t.OpenTracingTracer.TraceField(ctx, label, typeName, fieldName, trivial, args)
		}
		// Reserve immediate child fields before object resolution can fan out.
		// Lists reserve this width again for each returned item in addItems.
		b.addWork(1 + scope.width)
		b.addBytes(scope.keyBytes)
		switch fieldName {
		case "__schema", "__type":
			var value any
			cacheName := "schema"
			if fieldName == "__schema" {
				value = introspection.WrapSchema(t.schema)
			} else {
				name, _ := args["name"].(string)
				cacheName = "type:" + name
				if typ := t.schema.Types[name]; typ != nil {
					value = introspection.WrapType(typ)
				}
			}
			count, err := b.introspectionSize(ctx, scope, cacheName, value)
			if err != nil {
				b.reject(err.Error())
			} else {
				b.addWork(count.work)
				b.addBytes(count.bytes)
			}
			// The complete metadata subtree has already been measured and reserved.
			ctx = context.WithValue(ctx, introspectionBudgetKey{}, true)
		case "__typename":
			b.addBytes(len(typeName) + 2)
		default:
			b.addBytes(t.fieldBytes[typeName][fieldName])
		}
	}
	return t.OpenTracingTracer.TraceField(ctx, label, typeName, fieldName, trivial, args)
}

func (t *budgetTracer) inspect(schema *gqlTypes.Schema) {
	t.schema = schema
	t.fieldBytes = make(map[string]map[string]int)
	for name, typ := range schema.Types {
		object, ok := typ.(*gqlTypes.ObjectTypeDefinition)
		if !ok {
			continue
		}
		fields := make(map[string]int)
		for _, field := range object.Fields {
			value := field.Type
			if nn, ok := value.(*gqlTypes.NonNull); ok {
				value = nn.OfType
			}
			size := 4 // null or object/list delimiters; payloads are reserved by resolvers
			switch value.String() {
			case "Boolean":
				size = 5
			case "Int":
				size = 11
			case "Long":
				size = 20
			case "BigInt":
				size = 5
			case "Address":
				size = 131
			case "Bytes32":
				size = 68
			case "Bytes64":
				size = 132
			case "Bytes":
				size = 4
			}
			fields[field.Name] = size
		}
		t.fieldBytes[name] = fields
	}
}

// Introspection has fixed, trusted resolver data. Measure its selected JSON
// without assembling the response, instead of charging a schema-wide maximum
// description for every (often null) description field.
type metadataSize struct{ bytes, work int }
type metadataKey struct {
	scope *selectionScope
	name  string
}
type metadataEntry struct {
	once  sync.Once
	count metadataSize
	err   error
}

func (b *requestBudget) introspectionSize(ctx context.Context, scope *selectionScope, name string, value any) (metadataSize, error) {
	entry, _ := b.metadata.LoadOrStore(metadataKey{scope, name}, new(metadataEntry))
	cached := entry.(*metadataEntry)
	cached.once.Do(func() {
		for _, field := range scope.variants {
			count, err := measureMetadata(ctx, reflect.ValueOf(value), field.children, b.maxBytes, b.maxWork)
			if err != nil {
				cached.err = err
				return
			}
			cached.count.bytes = max(cached.count.bytes, count.bytes)
			cached.count.work = max(cached.count.work, count.work)
		}
	})
	return cached.count, cached.err
}

func measureMetadata(ctx context.Context, value reflect.Value, fields []*plannedField, maxBytes, maxWork int) (metadataSize, error) {
	var count metadataSize
	add := func(bytes, work int) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if maxBytes > 0 && bytes > maxBytes-count.bytes {
			return fmt.Errorf("response byte budget")
		}
		if maxWork > 0 && work > maxWork-count.work {
			return fmt.Errorf("work budget")
		}
		count.bytes += bytes
		count.work += work
		return nil
	}
	var visit func(reflect.Value, []*plannedField) error
	visit = func(value reflect.Value, fields []*plannedField) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		for value.IsValid() && (value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface) {
			if value.IsNil() {
				return add(4, 0)
			}
			if value.Kind() == reflect.Pointer && value.Elem().Kind() == reflect.Struct {
				break
			}
			value = value.Elem()
		}
		if !value.IsValid() {
			return add(4, 0)
		}
		if value.Kind() == reflect.Slice {
			if err := add(2, 0); err != nil {
				return err
			}
			for i := 0; i < value.Len(); i++ {
				if err := add(1, 1+len(fields)); err != nil {
					return err
				}
				if err := visit(value.Index(i), fields); err != nil {
					return err
				}
			}
			return nil
		}
		if value.Kind() != reflect.Pointer {
			encoded, err := json.Marshal(value.Interface())
			if err != nil {
				return err
			}
			return add(len(encoded), 0)
		}
		if err := add(2, 0); err != nil {
			return err
		}
		for _, field := range fields {
			if err := add(len(field.alias)+4, 1); err != nil {
				return err
			}
			if field.name == "__typename" {
				if err := add(len(value.Type().Elem().Name())+4, 0); err != nil {
					return err
				}
				continue
			}
			method := value.MethodByName(strings.ToUpper(field.name[:1]) + field.name[1:])
			if !method.IsValid() {
				return fmt.Errorf("unknown introspection field")
			}
			var args []reflect.Value
			if method.Type().NumIn() != 0 {
				// Include deprecated entries conservatively even when a directive/argument
				// excludes them. This is the only argument on nested introspection fields.
				arg := reflect.New(method.Type().In(0).Elem())
				arg.Elem().FieldByName("IncludeDeprecated").SetBool(true)
				args = append(args, arg)
			}
			if err := visit(method.Call(args)[0], field.children); err != nil {
				return err
			}
		}
		return nil
	}
	err := visit(value, fields)
	return count, err
}
