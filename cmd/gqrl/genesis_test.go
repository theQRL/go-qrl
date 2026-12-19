// Copyright 2016 The go-ethereum Authors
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
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core"
)

var customGenesisTests = []struct {
	genesis string
	query   string
	result  string
}{
	// Genesis file with an empty chain configuration (ensure missing fields work)
	{
		genesis: `{
			"alloc"      : {},
			"coinbase"   : "Q00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000",
			"extraData"  : "0x0000000000001338",
			"gasLimit"   : "0x2fefd8",
			"mixhash"    : "0x00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000",
			"parentHash" : "0x00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000",
			"timestamp"  : "0x00",
			"config"     : {}
		}`,
		query:  "qrl.getBlock(0).extraData",
		result: "0x0000000000001338",
	},
	// Genesis file with specific chain configurations
	{
		genesis: `{
			"alloc"      : {},
			"coinbase"   : "Q00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000",
			"extraData"  : "0x0000000000001339",
			"gasLimit"   : "0x2fefd8",
			"mixhash"    : "0x00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000",
			"parentHash" : "0x00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000",
			"timestamp"  : "0x00",
			"config"     : {}
		}`,
		query:  "qrl.getBlock(0).extraData",
		result: "0x0000000000001339",
	},
}

func TestGenesisImportScratchDirectory(t *testing.T) {
	for _, scheme := range []string{"hash", "path"} {
		t.Run(scheme, func(t *testing.T) {
			datadir, scratch := t.TempDir(), t.TempDir()
			source := filepath.Join(t.TempDir(), "genesis.json")
			input := fmt.Sprintf(`{"config":{"chainId":9876},"gasLimit":30000000,"alloc":{%q:{"balance":"0x1234","code":"0x6000","nonce":1,"storage":{"0x01":"0x%s"}}}}`, common.Address{1}.Hex(), strings.Repeat("ab", 64))
			if err := os.WriteFile(source, []byte(input), 0600); err != nil {
				t.Fatal(err)
			}
			init := runGqrl(t, "--datadir", datadir, "init", "--state.scheme", scheme, "--work-dir", scratch, source)
			init.ExpectExit()
			if init.ExitStatus() != 0 {
				t.Fatal(init.StderrText())
			}
			dump := runGqrl(t, "--datadir", datadir, "dumpgenesis")
			output := dump.Output()
			dump.WaitExit()
			var want, got core.Genesis
			if err := json.Unmarshal([]byte(input), &want); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(output, &got); err != nil {
				t.Fatalf("invalid dump: %v\n%s", err, output)
			}
			if got.ToBlock().Hash() != want.ToBlock().Hash() {
				t.Fatal("CLI changed genesis")
			}
			if err := os.WriteFile(source, []byte(input[:len(input)-1]), 0600); err != nil {
				t.Fatal(err)
			}
			bad := runGqrl(t, "--datadir", datadir, "init", "--work-dir", scratch, source)
			bad.ExpectExit()
			if bad.ExitStatus() == 0 {
				t.Fatal("CLI accepted truncated genesis")
			}
			if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
				t.Fatalf("CLI left scratch files: %v", err)
			}
		})
	}
}

// Tests that initializing Gqrl with a custom genesis block and chain definitions
// work properly.
func TestCustomGenesis(t *testing.T) {
	t.Parallel()
	for i, tt := range customGenesisTests {
		// Create a temporary data directory to use and inspect later
		datadir := t.TempDir()

		// Initialize the data directory with the custom genesis block
		json := filepath.Join(datadir, "genesis.json")
		if err := os.WriteFile(json, []byte(tt.genesis), 0600); err != nil {
			t.Fatalf("test %d: failed to write genesis file: %v", i, err)
		}
		runGqrl(t, "--datadir", datadir, "init", json).WaitExit()

		// Query the custom genesis block
		gqrl := runGqrl(t, "--networkid", "1337", "--syncmode=full", "--cache", "16",
			"--datadir", datadir, "--maxpeers", "0", "--port", "0", "--authrpc.port", "0",
			"--nodiscover", "--nat", "none", "--ipcdisable",
			"--exec", tt.query, "console")
		gqrl.ExpectRegexp(tt.result)
		gqrl.ExpectExit()
	}
}

// Tests that an archive node uses the hash scheme for a new database and refuses
// to run on top of state in the path scheme, which keeps nothing but the recent
// states.
func TestArchiveStateScheme(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "genesis.json")
	input := fmt.Sprintf(`{"config":{"chainId":9876},"gasLimit":30000000,"alloc":{%q:{"balance":"0x1234"}}}`, common.Address{1}.Hex())
	if err := os.WriteFile(source, []byte(input), 0600); err != nil {
		t.Fatal(err)
	}
	// run starts a node on the given data directory, queries the head block
	// number and returns the exit status along with everything printed.
	run := func(datadir string, args ...string) (int, string) {
		args = append([]string{"--networkid", "9876", "--syncmode=full", "--cache", "16",
			"--datadir", datadir, "--maxpeers", "0", "--port", "0", "--authrpc.port", "0",
			"--nodiscover", "--nat", "none", "--ipcdisable"}, args...)
		gqrl := runGqrl(t, append(args, "--exec", "qrl.blockNumber", "console")...)
		output := string(gqrl.Output())
		gqrl.WaitExit()
		return gqrl.ExitStatus(), output
	}
	initGenesis := func(datadir string, args ...string) {
		init := runGqrl(t, append(append([]string{"--datadir", datadir, "init"}, args...), source)...)
		init.ExpectExit()
		if init.ExitStatus() != 0 {
			t.Fatal(init.StderrText())
		}
	}
	// State in the path scheme can't be turned into an archive.
	datadir := t.TempDir()
	initGenesis(datadir)
	status, output := run(datadir, "--gcmode", "archive")
	if want := "archive mode is not supported by the path state scheme"; status == 0 || !strings.Contains(output, want) {
		t.Fatalf("archive node on path state: exit status %d, output %q, want failure with %q", status, output, want)
	}
	if status, output := run(datadir); status != 0 {
		t.Fatalf("full node on path state: exit status %d, output %q", status, output)
	}
	// State in the hash scheme is fine.
	datadir = t.TempDir()
	initGenesis(datadir, "--state.scheme", "hash")
	if status, output := run(datadir, "--gcmode", "archive"); status != 0 {
		t.Fatalf("archive node on hash state: exit status %d, output %q", status, output)
	}
	// A new database is created in the hash scheme.
	datadir = t.TempDir()
	if status, output := run(datadir, "--gcmode", "archive"); status != 0 {
		t.Fatalf("archive node on new database: exit status %d, output %q", status, output)
	}
	status, output = run(datadir, "--state.scheme", "path")
	if want := "incompatible state scheme, stored: hash, provided: path"; status == 0 || !strings.Contains(output, want) {
		t.Fatalf("path scheme on new archive database: exit status %d, output %q, want failure with %q", status, output, want)
	}
}

// Tests that a node starts on a database whose freezer has to be repaired, as
// an unclean shutdown leaves it behind. Only a database which is opened for
// writing can be repaired.
func TestStartupFreezerRepair(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "genesis.json")
	if err := os.WriteFile(source, []byte(`{"config":{"chainId":9876},"gasLimit":30000000,"alloc":{}}`), 0600); err != nil {
		t.Fatal(err)
	}
	datadir := t.TempDir()
	init := runGqrl(t, "--datadir", datadir, "init", source)
	init.ExpectExit()
	if init.ExitStatus() != 0 {
		t.Fatal(init.StderrText())
	}
	// Leave an index entry behind which was never flushed.
	index := filepath.Join(datadir, "gqrl", "chaindata", "ancient", "chain", "headers.cidx")
	f, err := os.OpenFile(index, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 6)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	gqrl := runGqrl(t, "--networkid", "9876", "--syncmode=full", "--cache", "16",
		"--datadir", datadir, "--maxpeers", "0", "--port", "0", "--authrpc.port", "0",
		"--nodiscover", "--nat", "none", "--ipcdisable", "--exec", "qrl.blockNumber", "console")
	output := string(gqrl.Output())
	gqrl.WaitExit()
	if gqrl.ExitStatus() != 0 {
		t.Fatalf("exit status %d, output %q", gqrl.ExitStatus(), output)
	}
}

// TestDumpDefaultStart checks that the state can be dumped without an explicit
// start position.
func TestDumpDefaultStart(t *testing.T) {
	t.Parallel()
	source := filepath.Join(t.TempDir(), "genesis.json")
	genesis := `{"config":{"chainId":9876},"gasLimit":30000000,"alloc":{"Q01` + strings.Repeat("0", 126) + `":{"balance":"0x1"}}}`
	if err := os.WriteFile(source, []byte(genesis), 0600); err != nil {
		t.Fatal(err)
	}
	datadir := t.TempDir()
	init := runGqrl(t, "--datadir", datadir, "init", source)
	init.ExpectExit()
	if init.ExitStatus() != 0 {
		t.Fatal(init.StderrText())
	}
	dump := runGqrl(t, "--datadir", datadir, "dump", "--incompletes", "--iterative")
	output := string(dump.Output())
	dump.WaitExit()
	if dump.ExitStatus() != 0 {
		t.Fatalf("exit status %d, output %q, stderr %q", dump.ExitStatus(), output, dump.StderrText())
	}
	if !strings.Contains(output, `"balance":"1"`) {
		t.Fatalf("account missing in dump: %q", output)
	}
}

// TestCustomBackend that the backend selection and detection (leveldb vs pebble) works properly.
func TestCustomBackend(t *testing.T) {
	t.Parallel()
	// Test pebble, but only on 64-bit platforms
	if strconv.IntSize != 64 {
		t.Skip("Custom backends are only available on 64-bit platform")
	}
	// coinbase widens to 128 hex chars so the 64-byte IsAddress check accepts
	// it; the genesis extra data expected from an invalid-backend init below
	// then matches the default-mainnet genesis block.
	genesis := `{
		"alloc"      : {},
		"coinbase"   : "Q00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000",
		"extraData"  : "0x0000000000001338",
		"gasLimit"   : "0x2fefd8",
		"mixhash"    : "0x00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000",
		"parentHash" : "0x00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000",
		"timestamp"  : "0x00",
		"config"     : {}
	}`
	type backendTest struct {
		initArgs   []string
		initExpect string
		execArgs   []string
		execExpect string
	}
	testfunc := func(t *testing.T, tt backendTest) error {
		// Create a temporary data directory to use and inspect later
		datadir := t.TempDir()

		// Initialize the data directory with the custom genesis block
		json := filepath.Join(datadir, "genesis.json")
		if err := os.WriteFile(json, []byte(genesis), 0600); err != nil {
			return fmt.Errorf("failed to write genesis file: %v", err)
		}
		{ // Init
			args := append(tt.initArgs, "--datadir", datadir, "init", json)
			gqrl := runGqrl(t, args...)
			gqrl.ExpectRegexp(tt.initExpect)
			gqrl.ExpectExit()
		}
		{ // Exec + query
			args := append(tt.execArgs, "--networkid", "1337", "--syncmode=full", "--cache", "16",
				"--datadir", datadir, "--maxpeers", "0", "--port", "0", "--authrpc.port", "0",
				"--nodiscover", "--nat", "none", "--ipcdisable",
				"--exec", "qrl.getBlock(0).extraData", "console")
			gqrl := runGqrl(t, args...)
			gqrl.ExpectRegexp(tt.execExpect)
			gqrl.ExpectExit()
		}
		return nil
	}
	for i, tt := range []backendTest{
		{ // When not specified, it should default to pebble
			execArgs:   []string{"--db.engine", "pebble"},
			execExpect: "0x0000000000001338",
		},
		{ // Explicit leveldb
			initArgs:   []string{"--db.engine", "leveldb"},
			execArgs:   []string{"--db.engine", "leveldb"},
			execExpect: "0x0000000000001338",
		},
		{ // Explicit leveldb first, then autodiscover
			initArgs:   []string{"--db.engine", "leveldb"},
			execExpect: "0x0000000000001338",
		},
		{ // Explicit pebble
			initArgs:   []string{"--db.engine", "pebble"},
			execArgs:   []string{"--db.engine", "pebble"},
			execExpect: "0x0000000000001338",
		},
		{ // Explicit pebble, then auto-discover
			initArgs:   []string{"--db.engine", "pebble"},
			execExpect: "0x0000000000001338",
		},
		{ // Can't start pebble on top of leveldb
			initArgs:   []string{"--db.engine", "leveldb"},
			execArgs:   []string{"--db.engine", "pebble"},
			execExpect: `Fatal: Failed to register the QRL service: db.engine choice was pebble but found pre-existing leveldb database in specified data directory`,
		},
		{ // Can't start leveldb on top of pebble
			initArgs:   []string{"--db.engine", "pebble"},
			execArgs:   []string{"--db.engine", "leveldb"},
			execExpect: `Fatal: Failed to register the QRL service: db.engine choice was leveldb but found pre-existing pebble database in specified data directory`,
		},
		{ // Reject invalid backend choice
			initArgs:   []string{"--db.engine", "mssql"},
			initExpect: `Fatal: Invalid choice for db.engine 'mssql', allowed 'leveldb' or 'pebble'`,
			// Since the init fails, this will return the (default) mainnet genesis
			// block extra data
			execExpect: `0x11bbe8db4e347b4e8c937c1c8370e4b5ed33adb3db69cbdb7a38e1e50b1b82fa`,
		},
	} {
		if err := testfunc(t, tt); err != nil {
			t.Fatalf("test %d-leveldb: %v", i, err)
		}
	}
}
