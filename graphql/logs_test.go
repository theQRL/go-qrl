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
	"errors"
	"math/big"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/qrl/filters"
	"github.com/theQRL/go-qrl/rpc"
)

type transactionLogsBackend struct {
	filters.Backend
	logs [][]*types.Log
}

func (b *transactionLogsBackend) HeaderByHash(context.Context, common.Hash512) (*types.Header, error) {
	return &types.Header{Number: big.NewInt(1)}, nil
}

func (b *transactionLogsBackend) GetLogs(context.Context, common.Hash512, uint64) ([][]*types.Log, error) {
	return b.logs, nil
}

func TestTransactionLogLimits(t *testing.T) {
	for _, tt := range []struct {
		name    string
		config  filters.Config
		logs    [][]*types.Log
		index   uint64
		wantErr bool
	}{
		{
			name:   "unrelated results",
			config: filters.Config{LogMaxResults: 1},
			logs:   [][]*types.Log{{{}, {}}, {{}}},
			index:  1,
		},
		{
			name:   "unrelated bytes",
			config: filters.Config{LogMaxBytes: 1000},
			logs:   [][]*types.Log{{{Data: make([]byte, 1024)}}, {{}}},
			index:  1,
		},
		{
			name:   "first transaction",
			config: filters.Config{LogMaxResults: 1},
			logs:   [][]*types.Log{{{}}, {{}, {}}},
		},
		{
			name:   "empty transaction",
			config: filters.Config{LogMaxResults: 1},
			logs:   [][]*types.Log{{{}, {}}, nil, {{}}},
			index:  1,
		},
		{
			name:    "selected results",
			config:  filters.Config{LogMaxResults: 1},
			logs:    [][]*types.Log{{{}}, {{}, {}}},
			index:   1,
			wantErr: true,
		},
		{
			name:    "selected bytes",
			config:  filters.Config{LogMaxBytes: 1000},
			logs:    [][]*types.Log{{{}}, {{Data: make([]byte, 1024)}}},
			index:   1,
			wantErr: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for index, logs := range tt.logs {
				for _, log := range logs {
					log.TxHash = common.Hash512{byte(index + 1)}
				}
			}
			backend := &transactionLogsBackend{logs: tt.logs}
			sys := filters.NewFilterSystem(backend, tt.config)
			tx := &Transaction{r: &Resolver{filterSystem: sys}, index: tt.index}
			logs, err := tx.getLogs(t.Context(), common.Hash512{1})
			if tt.wantErr {
				var rpcErr rpc.Error
				if !errors.As(err, &rpcErr) || rpcErr.ErrorCode() != -32005 {
					t.Fatalf("expected limit error, got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if logs == nil || len(*logs) != len(tt.logs[tt.index]) {
				t.Fatalf("unexpected transaction logs: %v", logs)
			}
			for _, log := range *logs {
				if log.transaction != tx || uint64(log.log.TxIndex) != tt.index {
					t.Fatalf("log belongs to another transaction: %+v", log.log)
				}
			}
		})
	}
}
