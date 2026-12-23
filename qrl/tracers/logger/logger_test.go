// Copyright 2021 The go-ethereum Authors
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

package logger

import (
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/common/uint512"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/state"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/core/vm"
	"github.com/theQRL/go-qrl/core/vm/runtime"
	"github.com/theQRL/go-qrl/params"
)

type dummyContractRef struct {
	calledForEach bool
}

func (dummyContractRef) Address() common.Address        { return common.Address{} }
func (dummyContractRef) Value() *big.Int                { return new(big.Int) }
func (dummyContractRef) SetCode(common.Hash512, []byte) {}
func (d *dummyContractRef) ForEachStorage(callback func(key, value common.Hash512) bool) {
	d.calledForEach = true
}
func (d *dummyContractRef) SubBalance(amount *big.Int) {}
func (d *dummyContractRef) AddBalance(amount *big.Int) {}
func (d *dummyContractRef) SetBalance(*big.Int)        {}
func (d *dummyContractRef) SetNonce(uint64)            {}
func (d *dummyContractRef) Balance() *big.Int          { return new(big.Int) }

type dummyStatedb struct {
	state.StateDB
}

func (*dummyStatedb) GetRefund() uint64 { return 1337 }
func (*dummyStatedb) GetState(_ common.Address, _ common.Hash512) common.StorageValue64 {
	return common.StorageValue64{}
}
func (*dummyStatedb) SetState(_ common.Address, _ common.Hash512, _ common.StorageValue64) {}

func TestStoreCapture(t *testing.T) {
	var (
		logger     = NewStructLogger(nil)
		statedb, _ = state.New(types.EmptyRootHash, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
		env        = vm.NewQRVM(vm.BlockContext{}, vm.TxContext{}, &dummyStatedb{StateDB: *statedb}, params.TestChainConfig, vm.Config{Tracer: logger})
		contract   = vm.NewContract(&dummyContractRef{}, &dummyContractRef{}, new(big.Int), 100000)
	)
	statedb.AddAddressToAccessList(contract.Address())
	contract.Code = []byte{byte(vm.PUSH1), 0x1, byte(vm.PUSH1), 0x0, byte(vm.SSTORE)}
	var index common.Hash512
	logger.CaptureStart(env, common.Address{}, contract.Address(), false, nil, 0, nil)
	_, err := env.Interpreter().Run(contract, []byte{}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(logger.storage[contract.Address()]) == 0 {
		t.Fatalf("expected exactly 1 changed value on address %x, got %d", contract.Address(),
			len(logger.storage[contract.Address()]))
	}
	exp := common.BytesToStorageValue64(common.BigToHash512(big.NewInt(1)).Bytes())
	if logger.storage[contract.Address()][index] != exp {
		t.Errorf("expected %x, got %x", exp, logger.storage[contract.Address()][index])
	}
}

// Tests that a halted SSTORE records no storage on its step and that the
// attempted value does not enter the storage snapshot of the logger.
func TestHaltedStoreCapture(t *testing.T) {
	var (
		logger     = NewStructLogger(nil)
		statedb, _ = state.New(types.EmptyRootHash, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
		env        = vm.NewQRVM(vm.BlockContext{}, vm.TxContext{}, &dummyStatedb{StateDB: *statedb}, params.TestChainConfig, vm.Config{Tracer: logger})
		// The gas is below the reentrancy sentry, so the SSTORE halts before it runs.
		contract = vm.NewContract(&dummyContractRef{}, &dummyContractRef{}, new(big.Int), 100)
	)
	statedb.AddAddressToAccessList(contract.Address())
	contract.Code = []byte{byte(vm.PUSH1), 0x1, byte(vm.PUSH1), 0x0, byte(vm.SSTORE)}
	logger.CaptureStart(env, common.Address{}, contract.Address(), false, nil, 0, nil)
	if _, err := env.Interpreter().Run(contract, []byte{}, false); err == nil {
		t.Fatal("expected SSTORE to halt")
	}
	if len(logger.logs) == 0 {
		t.Fatal("no steps were logged")
	}
	last := logger.logs[len(logger.logs)-1]
	if last.Op != vm.SSTORE || last.Err == nil {
		t.Fatalf("expected last step to be a halted SSTORE, got %v (err %v)", last.Op, last.Err)
	}
	if last.Storage != nil {
		t.Errorf("halted SSTORE must not record storage, got %v", last.Storage)
	}
	if n := len(logger.storage[contract.Address()]); n != 0 {
		t.Errorf("halted SSTORE must not enter the storage snapshot, got %d entries", n)
	}
}

// Tests that the refund counter of a step is the one before the opcode is
// metered: an SSTORE changes the counter while its gas is computed.
func TestStructLoggerRefundBeforeOpcode(t *testing.T) {
	const clearRefund = params.SstoreClearsScheduleRefundEIP3529
	const restoreRefund = params.SstoreResetGasEIP2200 - params.ColdSloadCostEIP2929 - params.WarmStorageReadCostEIP2929

	for _, tt := range []struct {
		name  string
		code  []byte
		gas   uint64
		err   error
		wants []uint64
	}{
		{
			name: "clear and restore",
			code: []byte{
				byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.SSTORE),
				byte(vm.PUSH1), 1, byte(vm.PUSH1), 0, byte(vm.SSTORE),
				byte(vm.STOP),
			},
			gas:   100_000,
			wants: []uint64{0, 0, 0, clearRefund, clearRefund, clearRefund, restoreRefund},
		},
		{
			name: "out of gas on second clear",
			code: []byte{
				byte(vm.PUSH1), 0, byte(vm.PUSH1), 0, byte(vm.SSTORE),
				byte(vm.PUSH1), 0, byte(vm.PUSH1), 1, byte(vm.SSTORE),
			},
			// The second clear passes the gas sentry and tentatively credits a
			// refund, but cannot pay for the write to the second cold slot.
			gas:   8_000,
			err:   vm.ErrOutOfGas,
			wants: []uint64{0, 0, 0, clearRefund, clearRefund, clearRefund},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			addr := common.BytesToAddress([]byte{0xc0, 0xde})
			statedb, err := state.New(types.EmptyRootHash, state.NewDatabase(rawdb.NewMemoryDatabase()), nil)
			if err != nil {
				t.Fatal(err)
			}
			one := common.BytesToStorageValue64([]byte{1})
			statedb.SetCode(addr, tt.code)
			statedb.SetState(addr, common.Hash512{}, one)
			statedb.SetState(addr, common.BigToHash512(big.NewInt(1)), one)
			statedb.Finalise(false)

			logger := NewStructLogger(nil)
			_, _, err = runtime.Call(addr, nil, &runtime.Config{
				State:      statedb,
				GasLimit:   tt.gas,
				QRVMConfig: vm.Config{Tracer: logger},
			})
			if !errors.Is(err, tt.err) {
				t.Fatalf("execution error %v, want %v", err, tt.err)
			}
			logs := logger.StructLogs()
			if len(logs) != len(tt.wants) {
				t.Fatalf("got %d steps, want %d", len(logs), len(tt.wants))
			}
			for i, want := range tt.wants {
				if logs[i].RefundCounter != want {
					t.Errorf("step %d (%s): refund %d, want %d", i, logs[i].Op, logs[i].RefundCounter, want)
				}
			}
		})
	}
}

// Tests that storage slots and values in formatted struct logs are both written
// as 128 hex digits without a 0x prefix.
func TestFormatLogsStorage(t *testing.T) {
	logs := formatLogs([]StructLog{{
		Op: vm.SSTORE,
		Storage: map[common.Hash512]common.StorageValue64{
			common.BigToHash512(big.NewInt(1)): common.HexToStorageValue64("0x2a"),
		},
	}})
	blob, err := json.Marshal(logs)
	if err != nil {
		t.Fatal(err)
	}
	var (
		slot  = strings.Repeat("0", 127) + "1"
		value = strings.Repeat("0", 126) + "2a"
		want  = `[{"pc":0,"op":"SSTORE","gas":0,"gasCost":0,"depth":0,"storage":{"` + slot + `":"` + value + `"}}]`
	)
	if have := string(blob); have != want {
		t.Fatalf("mismatched results\n\thave: %v\n\twant: %v", have, want)
	}
}

// Tests that log topics are written as 128 hex digits without a 0x prefix.
func TestWriteLogsTopic(t *testing.T) {
	var topic common.LogTopic
	topic[common.LogTopicLength-1] = 0x2a

	var buf strings.Builder
	WriteLogs(&buf, []*types.Log{{Topics: []common.LogTopic{topic}}})

	want := "LOG1: " + strings.Repeat("0", 128) + " bn=0 txi=0\n" +
		"00000000  " + strings.Repeat("0", 126) + "2a\n\n"
	if have := buf.String(); have != want {
		t.Fatalf("mismatched results\n\thave: %q\n\twant: %q", have, want)
	}
}

// Tests that blank fields don't appear in logs when JSON marshalled, to reduce
// logs bloat and confusion. See https://github.com/theQRL/go-qrl/issues/24487
func TestStructLogMarshalingOmitEmpty(t *testing.T) {
	tests := []struct {
		name string
		log  *StructLog
		want string
	}{
		{"empty err and no fields", &StructLog{},
			`{"pc":0,"op":0,"gas":"0x0","gasCost":"0x0","memSize":0,"stack":null,"depth":0,"refund":0,"opName":"STOP"}`},
		{"with err", &StructLog{Err: errors.New("this failed")},
			`{"pc":0,"op":0,"gas":"0x0","gasCost":"0x0","memSize":0,"stack":null,"depth":0,"refund":0,"opName":"STOP","error":"this failed"}`},
		{"with mem", &StructLog{Memory: make([]byte, 2), MemorySize: 2},
			`{"pc":0,"op":0,"gas":"0x0","gasCost":"0x0","memory":"0x0000","memSize":2,"stack":null,"depth":0,"refund":0,"opName":"STOP"}`},
		{"with 0-size mem", &StructLog{Memory: make([]byte, 0)},
			`{"pc":0,"op":0,"gas":"0x0","gasCost":"0x0","memSize":0,"stack":null,"depth":0,"refund":0,"opName":"STOP"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			blob, err := json.Marshal(tt.log)
			if err != nil {
				t.Fatal(err)
			}
			if have, want := string(blob), tt.want; have != want {
				t.Fatalf("mismatched results\n\thave: %v\n\twant: %v", have, want)
			}
		})
	}
}

// Tests that the stack is written as hex strings in the JSON form of a log, and
// is read back from that form.
func TestStructLogMarshalingStack(t *testing.T) {
	max := new(uint512.Int).Not(new(uint512.Int))
	log := &StructLog{Stack: []uint512.Int{{}, *uint512.NewInt(3), *max}}
	want := `{"pc":0,"op":0,"gas":"0x0","gasCost":"0x0","memSize":0,"stack":["0x0","0x3","0x` + strings.Repeat("f", 128) + `"],"depth":0,"refund":0,"opName":"STOP"}`

	blob, err := json.Marshal(log)
	if err != nil {
		t.Fatal(err)
	}
	if have := string(blob); have != want {
		t.Fatalf("mismatched results\n\thave: %v\n\twant: %v", have, want)
	}
	var dec StructLog
	if err := json.Unmarshal(blob, &dec); err != nil {
		t.Fatal(err)
	}
	if len(dec.Stack) != len(log.Stack) {
		t.Fatalf("stack size mismatch: have %d, want %d", len(dec.Stack), len(log.Stack))
	}
	for i := range log.Stack {
		if !dec.Stack[i].Eq(&log.Stack[i]) {
			t.Errorf("stack item %d mismatch: have %s, want %s", i, dec.Stack[i].Hex(), log.Stack[i].Hex())
		}
	}
	if err := json.Unmarshal([]byte(`{"stack":[[3,0,0,0,0,0,0,0]]}`), &dec); err == nil {
		t.Error("expected an error for a stack item which is not a hex string")
	}
}
