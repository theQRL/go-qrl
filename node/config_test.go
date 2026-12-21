// Copyright 2015 The go-ethereum Authors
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

package node

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/log"
	"github.com/theQRL/go-qrl/p2p"
)

// Tests that datadirs can be successfully created, be them manually configured
// ones or automatically generated temporary ones.
func TestDatadirCreation(t *testing.T) {
	// Create a temporary data dir and check that it can be used by a node
	dir := t.TempDir()

	node, err := New(&Config{DataDir: dir})
	if err != nil {
		t.Fatalf("failed to create stack with existing datadir: %v", err)
	}
	if err := node.Close(); err != nil {
		t.Fatalf("failed to close node: %v", err)
	}
	// Generate a long non-existing datadir path and check that it gets created by a node
	dir = filepath.Join(dir, "a", "b", "c", "d", "e", "f")
	node, err = New(&Config{DataDir: dir})
	if err != nil {
		t.Fatalf("failed to create stack with creatable datadir: %v", err)
	}
	if err := node.Close(); err != nil {
		t.Fatalf("failed to close node: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("freshly created datadir not accessible: %v", err)
	}
	// Verify that an impossible datadir fails creation
	file, err := os.CreateTemp(t.TempDir(), "")
	if err != nil {
		t.Fatalf("failed to create temporary file: %v", err)
	}
	defer func() {
		file.Close()
	}()

	dir = filepath.Join(file.Name(), "invalid/path")
	_, err = New(&Config{DataDir: dir})
	if err == nil {
		t.Fatalf("protocol stack created with an invalid datadir")
	}
}

// Tests that IPC paths are correctly resolved to valid endpoints of different
// platforms.
func TestIPCPathResolution(t *testing.T) {
	var tests = []struct {
		DataDir  string
		IPCPath  string
		Windows  bool
		Endpoint string
	}{
		{"", "", false, ""},
		{"data", "", false, ""},
		{"", "gqrl.ipc", false, filepath.Join(os.TempDir(), "gqrl.ipc")},
		{"data", "gqrl.ipc", false, "data/gqrl.ipc"},
		{"data", "./gqrl.ipc", false, "./gqrl.ipc"},
		{"data", "/gqrl.ipc", false, "/gqrl.ipc"},
		{"", "", true, ``},
		{"data", "", true, ``},
		{"", "gqrl.ipc", true, `\\.\pipe\gqrl.ipc`},
		{"data", "gqrl.ipc", true, `\\.\pipe\gqrl.ipc`},
		{"data", `\\.\pipe\gqrl.ipc`, true, `\\.\pipe\gqrl.ipc`},
	}
	for i, test := range tests {
		// Only run when platform/test match
		if (runtime.GOOS == "windows") == test.Windows {
			if endpoint := (&Config{DataDir: test.DataDir, IPCPath: test.IPCPath}).IPCEndpoint(); endpoint != test.Endpoint {
				t.Errorf("test %d: IPC endpoint mismatch: have %s, want %s", i, endpoint, test.Endpoint)
			}
		}
	}
}

// Tests that node keys can be correctly created, persisted, loaded and/or made
// ephemeral.
func TestNodeKeyPersistency(t *testing.T) {
	// Create a temporary folder and make sure no key is present
	dir := t.TempDir()

	keyfile := filepath.Join(dir, "unit-test", datadirPrivateKey)

	// Configure a node with a preset key and ensure it's not persisted
	key, err := nodekey.GenerateKey()
	if err != nil {
		t.Fatalf("failed to generate one-shot node key: %v", err)
	}
	config := &Config{Name: "unit-test", DataDir: dir, P2P: p2p.Config{PrivateKey: key}}
	config.NodeKey()
	if _, err := os.Stat(keyfile); err == nil {
		t.Fatalf("one-shot node key persisted to data directory")
	}

	// Configure a node with no preset key and ensure it is persisted this time
	config = &Config{Name: "unit-test", DataDir: dir}
	config.NodeKey()
	if _, err := os.Stat(keyfile); err != nil {
		t.Fatalf("node key not persisted to data directory: %v", err)
	}
	if _, err = nodekey.LoadKey(keyfile); err != nil {
		t.Fatalf("failed to load freshly persisted node key: %v", err)
	}
	blob1, err := os.ReadFile(keyfile)
	if err != nil {
		t.Fatalf("failed to read freshly persisted node key: %v", err)
	}

	// Configure a new node and ensure the previously persisted key is loaded
	config = &Config{Name: "unit-test", DataDir: dir}
	config.NodeKey()
	blob2, err := os.ReadFile(keyfile)
	if err != nil {
		t.Fatalf("failed to read previously persisted node key: %v", err)
	}
	if !bytes.Equal(blob1, blob2) {
		t.Fatalf("persisted node key mismatch: have %x, want %x", blob2, blob1)
	}

	// Configure ephemeral node and ensure no key is dumped locally
	config = &Config{Name: "unit-test", DataDir: ""}
	config.NodeKey()
	if _, err := os.Stat(filepath.Join(".", "unit-test", datadirPrivateKey)); err == nil {
		t.Fatalf("ephemeral node key persisted to disk")
	}
}

// Tests that a node key file which can't be used is not replaced by a new key, and
// that the node does not start with it.
func TestNodeKeyInvalidFile(t *testing.T) {
	const dirEnv = "GQRL_TEST_INVALID_NODEKEY_DIR"
	if dir := os.Getenv(dirEnv); dir != "" {
		// This is the child process. NodeKey must not return.
		log.SetDefault(log.NewLogger(log.NewTerminalHandler(os.Stderr, false)))
		config := &Config{Name: "unit-test", DataDir: dir}
		config.NodeKey()
		os.Exit(0)
	}

	for name, content := range map[string]string{
		// The key file of a version with secp256k1 node keys.
		"secp256k1": "45a915e4d060149eb4365960e6a7a45f334393093061116b197e3240065ff2d8",
		"not hex":   strings.Repeat("zz", nodekey.SeedSize),
		"too long":  strings.Repeat("11", nodekey.SeedSize+1),
		"empty":     "",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			keyfile := filepath.Join(dir, "unit-test", datadirPrivateKey)
			if err := os.MkdirAll(filepath.Dir(keyfile), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(keyfile, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}

			cmd := exec.Command(os.Args[0], "-test.run=^TestNodeKeyInvalidFile$")
			cmd.Env = append(os.Environ(), dirEnv+"="+dir)
			output, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("node key was created with an invalid key file present, output:\n%s", output)
			}
			if !strings.Contains(string(output), "Failed to load node key") {
				t.Errorf("unexpected output:\n%s", output)
			}
			after, err := os.ReadFile(keyfile)
			if err != nil {
				t.Fatalf("key file is gone: %v", err)
			}
			if string(after) != content {
				t.Fatalf("key file was changed: have %q, want %q", after, content)
			}
		})
	}
}
