// Copyright 2021 The go-ethereum Authors
// This file is part of go-ethereum.
//
// go-ethereum is free software: you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// go-ethereum is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
// GNU General Public License for more details.
//
// You should have received a copy of the GNU General Public License
// along with go-ethereum. If not, see <http://www.gnu.org/licenses/>.

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/theQRL/go-qrl/cmd/qrvm/internal/t8ntool"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/crypto/pqcrypto/wallet"
	"github.com/theQRL/go-qrl/internal/cmdtest"
	"github.com/theQRL/go-qrl/internal/reexec"
)

// deterministicWallet signs in the deterministic mode of ML-DSA-87 instead of
// the hedged default, so that signing a transaction twice gives the same
// signature, and with it the same transaction hash.
type deterministicWallet struct {
	wallet.Wallet
}

func (w deterministicWallet) Sign(message []uint8) ([]byte, error) {
	mldsa87, ok := w.Wallet.(*wallet.MLDSA87Wallet)
	if !ok {
		return nil, wallet.ErrBadWalletType
	}
	sig, err := mldsa87.SignDeterministic(message)
	if err != nil {
		return nil, err
	}
	return sig[:], nil
}

func signTxDeterministic(tx *types.Transaction, s types.Signer, w wallet.Wallet) (*types.Transaction, error) {
	return types.SignTx(tx, s, deterministicWallet{w})
}

func TestMain(m *testing.M) {
	// Sign the input transactions deterministically, so that the expected
	// outputs can pin their hashes. The tool runs in the re-exec'd child, so
	// this has to be set before reexec.Init.
	t8ntool.SignTx = signTxDeterministic
	// Run the app if we've been exec'd as "qrlkey-test" in runQRLkey.
	reexec.Register("qrvm-test", func() {
		if err := app.Run(os.Args); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	})
	// check if we have been reexec'd
	if reexec.Init() {
		return
	}
	os.Exit(m.Run())
}

type testT8n struct {
	*cmdtest.TestCmd
}

type t8nInput struct {
	inAlloc string
	inTxs   string
	inEnv   string
	stFork  string
}

func (args *t8nInput) get(base string) []string {
	var out []string
	if opt := args.inAlloc; opt != "" {
		out = append(out, "--input.alloc")
		out = append(out, fmt.Sprintf("%v/%v", base, opt))
	}
	if opt := args.inTxs; opt != "" {
		out = append(out, "--input.txs")
		out = append(out, fmt.Sprintf("%v/%v", base, opt))
	}
	if opt := args.inEnv; opt != "" {
		out = append(out, "--input.env")
		out = append(out, fmt.Sprintf("%v/%v", base, opt))
	}
	if opt := args.stFork; opt != "" {
		out = append(out, "--state.fork", opt)
	}
	return out
}

type t8nOutput struct {
	alloc  bool
	result bool
	body   bool
}

func (args *t8nOutput) get() (out []string) {
	if args.body {
		out = append(out, "--output.body", "stdout")
	} else {
		out = append(out, "--output.body", "") // empty means ignore
	}
	if args.result {
		out = append(out, "--output.result", "stdout")
	} else {
		out = append(out, "--output.result", "")
	}
	if args.alloc {
		out = append(out, "--output.alloc", "stdout")
	} else {
		out = append(out, "--output.alloc", "")
	}
	return out
}

type t8nTestCase struct {
	base        string
	input       t8nInput
	output      t8nOutput
	expExitCode int
	expOut      string
}

// args returns the arguments the tool runs with in the case.
func (tc t8nTestCase) args() []string {
	args := []string{"t8n"}
	args = append(args, tc.output.get()...)
	args = append(args, tc.input.get(tc.base)...)
	return args
}

// t8nTestCases are the cases of TestT8n. TestRegenerateT8nFixtures goes over them as
// well, to write their expected outputs.
var t8nTestCases = []t8nTestCase{
	{ // Exit 3 on bad config — bad fork name
		base: "./testdata/1",
		input: t8nInput{
			"alloc.json", "txs.json", "env.json", "Zond+1346",
		},
		output:      t8nOutput{alloc: true, result: true},
		expExitCode: 3,
	},
	{
		base: "./testdata/1",
		input: t8nInput{
			"alloc.json", "txs.json", "env.json", "Zond",
		},
		output: t8nOutput{alloc: true, result: true},
		expOut: "exp.json",
	},
	{ // The signed form of the transactions gives the same result
		base: "./testdata/1",
		input: t8nInput{
			"alloc.json", "signed_txs.json", "env.json", "Zond",
		},
		output: t8nOutput{alloc: true, result: true},
		expOut: "exp.json",
	},
	{
		base: "./testdata/3",
		input: t8nInput{
			"alloc.json", "txs.json", "env.json", "Zond",
		},
		output: t8nOutput{alloc: true, result: true},
		expOut: "exp.json",
	},
	{ // The signed form of the transactions gives the same result
		base: "./testdata/3",
		input: t8nInput{
			"alloc.json", "signed_txs.json", "env.json", "Zond",
		},
		output: t8nOutput{alloc: true, result: true},
		expOut: "exp.json",
	},
	{
		base: "./testdata/13",
		input: t8nInput{
			"alloc.json", "txs.json", "env.json", "Zond",
		},
		output: t8nOutput{body: true},
	},
	{
		base: "./testdata/13",
		input: t8nInput{
			"alloc.json", "signed_txs.rlp", "env.json", "Zond",
		},
		output: t8nOutput{result: true},
		expOut: "exp2.json",
	},
	{
		base: "./testdata/24",
		input: t8nInput{
			"alloc.json", "txs.json", "env.json", "Zond",
		},
		output: t8nOutput{alloc: true, result: true},
		expOut: "exp.json",
	},
	{ // The signed form of the transactions gives the same result
		base: "./testdata/24",
		input: t8nInput{
			"alloc.json", "signed_txs.json", "env.json", "Zond",
		},
		output: t8nOutput{alloc: true, result: true},
		expOut: "exp.json",
	},
	{ // Post-merge/Zond env must include currentRandom
		base: "./testdata/24",
		input: t8nInput{
			"alloc.json", "txs.json", "env-missingrandom.json", "Zond",
		},
		output:      t8nOutput{alloc: false, result: false},
		expExitCode: t8ntool.ErrorConfig,
	},
	{
		base: "./testdata/25",
		input: t8nInput{
			"alloc.json", "txs.json", "env.json", "Zond",
		},
		output: t8nOutput{alloc: true, result: true},
		expOut: "exp.json",
	},
	{ // The signed form of the transactions gives the same result
		base: "./testdata/25",
		input: t8nInput{
			"alloc.json", "signed_txs.json", "env.json", "Zond",
		},
		output: t8nOutput{alloc: true, result: true},
		expOut: "exp.json",
	},
	{ // A parent that used gas must have a gas limit, to compute the base fee from
		base: "./testdata/25",
		input: t8nInput{
			"alloc.json", "txs.json", "env-missingparentgaslimit.json", "Zond",
		},
		output:      t8nOutput{alloc: false, result: false},
		expExitCode: t8ntool.ErrorConfig,
	},
	{
		base: "./testdata/26",
		input: t8nInput{
			"alloc.json", "txs.json", "env.json", "Zond",
		},
		output: t8nOutput{alloc: true, result: true},
		expOut: "exp.json",
	},
}

func TestT8n(t *testing.T) {
	t.Parallel()
	tt := new(testT8n)
	tt.TestCmd = cmdtest.NewTestCmd(t, tt)
	for i, tc := range t8nTestCases {
		args := tc.args()
		var qArgs []string // quoted args for debugging purposes
		for _, arg := range args {
			if len(arg) == 0 {
				qArgs = append(qArgs, `""`)
			} else {
				qArgs = append(qArgs, arg)
			}
		}
		tt.Logf("args: %v\n", strings.Join(qArgs, " "))
		tt.Run("qrvm-test", args...)
		// Compare the expected output, if provided
		if tc.expOut != "" {
			file := fmt.Sprintf("%v/%v", tc.base, tc.expOut)
			want, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("test %d: could not read expected output: %v", i, err)
			}
			have := tt.Output()
			ok, err := cmpJson(have, want)
			switch {
			case err != nil:
				t.Fatalf("test %d, file %v: json parsing failed: %v", i, file, err)
			case !ok:
				t.Fatalf("test %d, file %v: output wrong, have \n%v\nwant\n%v\n", i, file, string(have), string(want))
			}
		}
		tt.WaitExit()
		if have, want := tt.ExitStatus(), tc.expExitCode; have != want {
			t.Fatalf("test %d: wrong exit code, have %d, want %d", i, have, want)
		}
	}
}

type t9nInput struct {
	inTxs  string
	stFork string
}

func (args *t9nInput) get(base string) []string {
	var out []string
	if opt := args.inTxs; opt != "" {
		out = append(out, "--input.txs")
		out = append(out, fmt.Sprintf("%v/%v", base, opt))
	}
	if opt := args.stFork; opt != "" {
		out = append(out, "--state.fork", opt)
	}
	return out
}

type t9nTestCase struct {
	base        string
	input       t9nInput
	expExitCode int
	expOut      string
}

// args returns the arguments the tool runs with in the case.
func (tc t9nTestCase) args() []string {
	args := []string{"t9n"}
	args = append(args, tc.input.get(tc.base)...)
	return args
}

// t9nTestCases are the cases of TestT9n. TestRegenerateT8nFixtures goes over them as
// well, to write their expected outputs.
var t9nTestCases = []t9nTestCase{
	{
		base: "./testdata/15",
		input: t9nInput{
			inTxs: "signed_txs.rlp",
		},
		expOut: "exp2.json",
	},
	{
		base: "./testdata/16",
		input: t9nInput{
			inTxs: "signed_txs.rlp",
		},
		expOut: "exp.json",
	},
	{
		base: "./testdata/17",
		input: t9nInput{
			inTxs: "signed_txs.rlp",
		},
		expOut: "exp.json",
	},
	{ // Invalid RLP
		base: "./testdata/18",
		input: t9nInput{
			inTxs: "invalid.rlp",
		},
		expExitCode: t8ntool.ErrorIO,
	},
}

func TestT9n(t *testing.T) {
	t.Parallel()
	tt := new(testT8n)
	tt.TestCmd = cmdtest.NewTestCmd(t, tt)
	for i, tc := range t9nTestCases {
		args := tc.args()

		tt.Run("qrvm-test", args...)
		tt.Logf("args:\n go run . %v\n", strings.Join(args, " "))
		// Compare the expected output, if provided
		if tc.expOut != "" {
			want, err := os.ReadFile(fmt.Sprintf("%v/%v", tc.base, tc.expOut))
			if err != nil {
				t.Fatalf("test %d: could not read expected output: %v", i, err)
			}
			have := tt.Output()
			ok, err := cmpJson(have, want)
			switch {
			case err != nil:
				t.Log(string(have))
				t.Fatalf("test %d, json parsing failed: %v", i, err)
			case !ok:
				t.Fatalf("test %d: output wrong, have \n%v\nwant\n%v\n", i, string(have), string(want))
			}
		}
		tt.WaitExit()
		if have, want := tt.ExitStatus(), tc.expExitCode; have != want {
			t.Fatalf("test %d: wrong exit code, have %d, want %d", i, have, want)
		}
	}
}

type b11rInput struct {
	inEnv         string
	inWithdrawals string
	inTxsRlp      string
}

func (args *b11rInput) get(base string) []string {
	var out []string
	if opt := args.inEnv; opt != "" {
		out = append(out, "--input.header")
		out = append(out, fmt.Sprintf("%v/%v", base, opt))
	}
	if opt := args.inWithdrawals; opt != "" {
		out = append(out, "--input.withdrawals")
		out = append(out, fmt.Sprintf("%v/%v", base, opt))
	}
	if opt := args.inTxsRlp; opt != "" {
		out = append(out, "--input.txs")
		out = append(out, fmt.Sprintf("%v/%v", base, opt))
	}
	out = append(out, "--output.block")
	out = append(out, "stdout")
	return out
}

type b11rTestCase struct {
	base        string
	input       b11rInput
	expExitCode int
	expOut      string
}

// args returns the arguments the tool runs with in the case.
func (tc b11rTestCase) args() []string {
	args := []string{"b11r"}
	args = append(args, tc.input.get(tc.base)...)
	return args
}

// b11rTestCases are the cases of TestB11r. TestRegenerateT8nFixtures goes over them as
// well, to write their expected outputs.
var b11rTestCases = []b11rTestCase{
	{ // unsealed block, one tx
		base: "./testdata/20",
		input: b11rInput{
			inEnv:    "header.json",
			inTxsRlp: "txs.rlp",
		},
		expOut: "exp.json",
	},
	{ // unsealed block, one tx, one withdrawal
		base: "./testdata/27",
		input: b11rInput{
			inEnv:         "header.json",
			inWithdrawals: "withdrawals.json",
			inTxsRlp:      "txs.rlp",
		},
		expOut: "exp.json",
	},
}

func TestB11r(t *testing.T) {
	t.Parallel()
	tt := new(testT8n)
	tt.TestCmd = cmdtest.NewTestCmd(t, tt)
	for i, tc := range b11rTestCases {
		args := tc.args()

		tt.Run("qrvm-test", args...)
		tt.Logf("args:\n go run . %v\n", strings.Join(args, " "))
		// Compare the expected output, if provided
		if tc.expOut != "" {
			want, err := os.ReadFile(fmt.Sprintf("%v/%v", tc.base, tc.expOut))
			if err != nil {
				t.Fatalf("test %d: could not read expected output: %v", i, err)
			}
			have := tt.Output()
			ok, err := cmpJson(have, want)
			switch {
			case err != nil:
				t.Log(string(have))
				t.Fatalf("test %d, json parsing failed: %v", i, err)
			case !ok:
				t.Fatalf("test %d: output wrong, have \n%v\nwant\n%v\n", i, string(have), string(want))
			}
		}
		tt.WaitExit()
		if have, want := tt.ExitStatus(), tc.expExitCode; have != want {
			t.Fatalf("test %d: wrong exit code, have %d, want %d", i, have, want)
		}
	}
}

// cmpJson compares the JSON in two byte slices.
func cmpJson(a, b []byte) (bool, error) {
	var j, j2 any
	if err := json.Unmarshal(a, &j); err != nil {
		return false, err
	}
	if err := json.Unmarshal(b, &j2); err != nil {
		return false, err
	}
	return reflect.DeepEqual(j2, j), nil
}
