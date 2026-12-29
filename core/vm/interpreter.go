// Copyright 2014 The go-ethereum Authors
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

package vm

import (
	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/common/math"
	"github.com/theQRL/go-qrl/crypto"
	"github.com/theQRL/go-qrl/log"
)

// Config are the configuration options for the Interpreter
type Config struct {
	Tracer                  QRVMLogger // Opcode logger
	NoBaseFee               bool       // Forces the EIP-1559 baseFee to 0 (needed for 0 price calls)
	EnablePreimageRecording bool       // Enables recording of SHA3/keccak preimages
	ExtraQips               []int      // Additional QIPS that are to be enabled
}

// ScopeContext contains the things that are per-call, such as stack and memory,
// but not transients like pc and gas
type ScopeContext struct {
	Memory   *Memory
	Stack    *Stack
	Contract *Contract
}

// ContractCode returns the code of the contract being executed.
func (ctx *ScopeContext) ContractCode() []byte {
	return ctx.Contract.Code
}

// QRVMInterpreter represents a QRVM interpreter
type QRVMInterpreter struct {
	qrvm  *QRVM
	table *JumpTable

	hasher       crypto.KeccakState // Keccak256 hasher instance shared across opcodes
	hasherBuf    common.Hash        // Keccak256 hasher result array shared across opcodes
	hasher512    crypto.KeccakState // Keccak512 hasher for full-width storage slot derivation
	hasherBuf512 common.Hash512

	readOnly   bool   // Whether to throw on stateful modifications
	returnData []byte // Last CALL's return data for subsequent reuse

	refund uint64 // Refund counter before metering the current opcode, tracked for the tracer
}

// NewQRVMInterpreter returns a new instance of the Interpreter.
func NewQRVMInterpreter(qrvm *QRVM) *QRVMInterpreter {
	// If jump table was not initialised we set the default one.
	table := &zondInstructionSet
	var extraQips []int
	if len(qrvm.Config.ExtraQips) > 0 {
		// Deep-copy jumptable to prevent modification of opcodes in other tables
		table = copyJumpTable(table)
	}
	for _, qip := range qrvm.Config.ExtraQips {
		if err := EnableQIP(qip, table); err != nil {
			// Disable it, so caller can check if it's activated or not
			log.Error("QIP activation failed", "qip", qip, "error", err)
		} else {
			extraQips = append(extraQips, qip)
		}
	}
	qrvm.Config.ExtraQips = extraQips
	return &QRVMInterpreter{qrvm: qrvm, table: table}
}

// RefundBeforeOpcode returns the transaction refund counter before metering
// the opcode that is reported to the tracer.
func (in *QRVMInterpreter) RefundBeforeOpcode() uint64 {
	return in.refund
}

// Run loops and evaluates the contract's code with the given input data and returns
// the return byte-slice and an error if one occurred.
//
// It's important to note that any errors returned by the interpreter should be
// considered a revert-and-consume-all-gas operation except for
// ErrExecutionReverted which means revert-and-keep-gas-left.
func (in *QRVMInterpreter) Run(contract *Contract, input []byte, readOnly bool) (ret []byte, err error) {
	// Increment the call depth which is restricted to 1024
	in.qrvm.depth++
	defer func() { in.qrvm.depth-- }()

	// Make sure the readOnly is only set if we aren't in readOnly yet.
	// This also makes sure that the readOnly flag isn't removed for child calls.
	if readOnly && !in.readOnly {
		in.readOnly = true
		defer func() { in.readOnly = false }()
	}

	// Reset the previous call's return data. It's unimportant to preserve the old buffer
	// as every returning call will return new data anyway.
	in.returnData = nil

	// Don't bother with the execution if there's no code.
	if len(contract.Code) == 0 {
		return nil, nil
	}

	var (
		op          OpCode     // current opcode
		jumpTable   *JumpTable = in.table
		mem                    = NewMemory() // bound memory
		stack                  = newstack()  // local stack
		callContext            = &ScopeContext{
			Memory:   mem,
			Stack:    stack,
			Contract: contract,
		}
		// For optimisation reason we're using uint64 as the program counter.
		// It's theoretically possible to go above 2^64. The YP defines the PC
		// to be uint256. Practically much less so feasible.
		pc   = uint64(0) // program counter
		cost uint64
		// copies used by tracer
		pcCopy  uint64 // needed for the deferred QRVMLogger
		gasCopy uint64 // for QRVMLogger to log gas remaining before execution
		logged  bool   // deferred QRVMLogger should ignore already logged steps
		res     []byte // result of the opcode execution function
		debug   = in.qrvm.Config.Tracer != nil
	)
	// Don't move this deferred function, it's placed before the capturestate-deferred method,
	// so that it gets executed _after_: the capturestate needs the stacks before
	// they are returned to the pools
	defer func() {
		returnStack(stack)
		mem.Free()
	}()
	contract.Input = input

	if debug {
		defer func() {
			if err != nil {
				if !logged {
					in.qrvm.Config.Tracer.CaptureState(pcCopy, op, gasCopy, cost, callContext, in.returnData, in.qrvm.depth, err)
				} else {
					in.qrvm.Config.Tracer.CaptureFault(pcCopy, op, gasCopy, cost, callContext, in.qrvm.depth, err)
				}
			}
		}()
	}
	// The Interpreter main run loop (contextual). This loop runs until either an
	// explicit STOP or RETURN is executed, an error occurred during the execution
	// of one of the operations or until the done flag is set by the parent context.
	_ = jumpTable[0] // nil-check the jumpTable out of the loop
	for {
		if debug {
			// Capture pre-execution values for tracing.
			logged, pcCopy, gasCopy = false, pc, contract.Gas
			in.refund = in.qrvm.StateDB.GetRefund()
		}
		// Get the operation from the jump table and validate the stack to ensure there are
		// enough stack items available to perform the operation.
		op = contract.GetOp(pc)
		operation := jumpTable[op]
		cost = operation.constantGas // For tracing
		// Validate stack
		if sLen := stack.len(); sLen < operation.minStack {
			return nil, &ErrStackUnderflow{stackLen: sLen, required: operation.minStack}
		} else if sLen > operation.maxStack {
			return nil, &ErrStackOverflow{stackLen: sLen, limit: operation.maxStack}
		}
		if !contract.UseGas(cost) {
			return nil, ErrOutOfGas
		}
		// All ops with a dynamic memory usage also has a dynamic gas cost.
		var memorySize uint64
		if operation.dynamicGas != nil {
			// calculate the new memory size and expand the memory to fit
			// the operation
			// Memory check needs to be done prior to evaluating the dynamic gas portion,
			// to detect calculation overflows
			if operation.memorySize != nil {
				memSize, overflow := operation.memorySize(stack)
				if overflow {
					return nil, ErrGasUintOverflow
				}
				// memory is expanded in VM words. Gas
				// is also calculated in words.
				if memorySize, overflow = math.SafeMul(toWordSize(memSize), uint64(WordBytes)); overflow {
					return nil, ErrGasUintOverflow
				}
			}
			// Consume the gas and return an error if not enough gas is available.
			// cost is explicitly set so that the capture state defer method can get the proper cost
			var dynamicCost uint64
			dynamicCost, err = operation.dynamicGas(in.qrvm, contract, stack, mem, memorySize)
			cost += dynamicCost // for tracing
			if err != nil || !contract.UseGas(dynamicCost) {
				return nil, ErrOutOfGas
			}
		}
		// Do tracing before potential memory expansion
		if debug {
			in.qrvm.Config.Tracer.CaptureState(pc, op, gasCopy, cost, callContext, in.returnData, in.qrvm.depth, err)
			logged = true
		}
		if memorySize > 0 {
			mem.Resize(memorySize)
		}
		// execute the operation
		res, err = operation.execute(&pc, in, callContext)
		if err != nil {
			break
		}
		pc++
	}

	if err == errStopToken {
		err = nil // clear stop token error
	}

	return res, err
}
