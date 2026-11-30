// Copyright 2026 The go-qrl Authors
// This file is part of the go-qrl library.

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/theQRL/go-qrl/internal/reexec"
)

// signedTxsFixtures are the transaction inputs that are the signed form of a
// transactions file with seeds, which is in the testdata as well.
var signedTxsFixtures = []struct {
	unsigned string   // the transactions, with the seeds to sign them
	signed   []string // the files that hold their signed form
}{
	{
		unsigned: "./testdata/13/txs.json",
		signed:   []string{"./testdata/13/signed_txs.rlp", "./testdata/15/signed_txs.rlp"},
	},
	{
		unsigned: "./testdata/16/unsigned_txs.json",
		signed:   []string{"./testdata/16/signed_txs.rlp"},
	},
}

// TestRegenerateT8nFixtures rewrites the testdata of TestT8n, TestT9n and
// TestB11r that is derived from other testdata. Run it with
//
//	WRITE_FIXTURES=1 go test -run TestRegenerateT8nFixtures ./cmd/qrvm
//
// and review the diff. It runs the tool as the tests do, so the transactions
// are signed deterministically and a second run changes nothing.
//
// First it signs the transactions of signedTxsFixtures. Then it runs every
// case of the three tests that has an expected output, and writes what the
// tool printed as that expected output. It goes over the cases of the tests
// themselves, so a new case needs nothing here.
//
// The inputs that are derived from nothing in the testdata stay as they are:
// the alloc, env, header and withdrawals files, the transactions with seeds,
// and the signed transactions of testdata/17, 20 and 27, which have no
// unsigned form here.
func TestRegenerateT8nFixtures(t *testing.T) {
	if os.Getenv("WRITE_FIXTURES") == "" {
		t.Skip("set WRITE_FIXTURES=1 to regenerate t8n fixtures")
	}
	// The signed transactions come first: expected outputs are derived from
	// them. t8n signs the transactions and writes all of them as the body,
	// also the ones it rejects, so the alloc and env it runs with only have to
	// be valid. Those of testdata/13 serve for every file.
	for _, fixture := range signedTxsFixtures {
		dir := t.TempDir()
		runQrvm(t, "t8n",
			"--input.alloc", "./testdata/13/alloc.json",
			"--input.env", "./testdata/13/env.json",
			"--input.txs", fixture.unsigned,
			"--state.fork", "Zond",
			"--output.basedir", dir,
			"--output.alloc", "",
			"--output.result", "",
			"--output.body", "signed_txs.rlp",
		)
		body, err := os.ReadFile(filepath.Join(dir, "signed_txs.rlp"))
		if err != nil {
			t.Fatalf("%v: could not read the signed transactions: %v", fixture.unsigned, err)
		}
		for _, file := range fixture.signed {
			writeFixture(t, file, body)
		}
	}
	// The expected outputs.
	type expectedOutput struct {
		file string
		args []string
	}
	var outputs []expectedOutput
	add := func(base, expOut string, args []string) {
		if expOut != "" {
			outputs = append(outputs, expectedOutput{fmt.Sprintf("%v/%v", base, expOut), args})
		}
	}
	for _, tc := range t8nTestCases {
		add(tc.base, tc.expOut, tc.args())
	}
	for _, tc := range t9nTestCases {
		add(tc.base, tc.expOut, tc.args())
	}
	for _, tc := range b11rTestCases {
		add(tc.base, tc.expOut, tc.args())
	}
	for _, output := range outputs {
		writeFixture(t, output.file, runQrvm(t, output.args...))
	}
}

// runQrvm runs the tool as the tests do, in a re-exec of the test binary, and
// returns what it printed. It fails the test if the tool fails.
func runQrvm(t *testing.T, args ...string) []byte {
	t.Helper()
	cmd := exec.Cmd{
		Path: reexec.Self(),
		Args: append([]string{"qrvm-test"}, args...),
	}
	out, err := cmd.Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			t.Fatalf("qrvm %v: %v\n%s", args, err, exitErr.Stderr)
		}
		t.Fatalf("qrvm %v: %v", args, err)
	}
	return out
}

func writeFixture(t *testing.T, file string, data []byte) {
	t.Helper()
	if err := os.WriteFile(file, data, 0644); err != nil {
		t.Fatalf("could not write %v: %v", file, err)
	}
	t.Logf("wrote %v", file)
}
