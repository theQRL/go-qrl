// Copyright 2026 The go-qrl Authors
// This file is part of the go-qrl library.

package qrltest

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/state"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/core/vm"
	"github.com/theQRL/go-qrl/crypto/pqcrypto"
	"github.com/theQRL/go-qrl/crypto/pqcrypto/wallet"
	"github.com/theQRL/go-qrl/internal/testutil"
	"github.com/theQRL/go-qrl/qrl/qrlconfig"
	"github.com/theQRL/go-qrl/rlp"
	"github.com/theQRL/go-qrl/trie"
)

// TestRegenerateChain rewrites testdata/chain.rlp and testdata/headstate.json
// after a change to how transactions are signed or hashed. Run it with
//
//	WRITE_FIXTURES=1 go test -run TestRegenerateChain ./cmd/devp2p/internal/qrltest
//
// and review the diff. The transactions are signed deterministically, so a
// second run changes nothing.
//
// Every transaction is signed again by its sender, whose key has to be in
// testdata/accounts.json. Each block keeps its header apart from the parent
// hash, the transaction root and the state root. The block is executed on top
// of its regenerated parent to obtain the state root and is then imported into
// a blockchain, which validates it as a node does, including the receipt root,
// the bloom and the gas used that it kept. The head state is dumped in the
// layout of headstate.json.
//
// The genesis and the accounts stay as they are.
func TestRegenerateChain(t *testing.T) {
	if os.Getenv("WRITE_FIXTURES") == "" {
		t.Skip("set WRITE_FIXTURES=1 to regenerate the test chain")
	}
	dir := "testdata"
	gen, err := loadGenesis(filepath.Join(dir, "genesis.json"))
	if err != nil {
		t.Fatal(err)
	}
	blocks, err := blocksFromFile(filepath.Join(dir, "chain.rlp"), gen.ToBlock())
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := readAccounts(filepath.Join(dir, "accounts.json"))
	if err != nil {
		t.Fatal(err)
	}
	// Fixtures are signed deterministically, the suite itself is not.
	signers := make(map[common.Address]wallet.Wallet)
	for addr, acc := range accounts {
		w, err := testutil.NewDeterministicWallet(acc.Key)
		if err != nil {
			t.Fatal(err)
		}
		signers[addr] = w
	}

	// The dump of the head state gives each account by address, which takes the
	// preimages of the trie keys.
	cacheConfig := core.DefaultCacheConfigWithScheme(rawdb.HashScheme)
	cacheConfig.Preimages = true
	bc, err := core.NewBlockChain(rawdb.NewMemoryDatabase(), cacheConfig, &gen, qrlconfig.CreateConsensusEngine(), vm.Config{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer bc.Stop()

	var (
		signer  = types.NewZondSigner(gen.Config.ChainID)
		parent  = blocks[0]
		out     bytes.Buffer
		signed  int
		changed int
	)
	for _, b := range blocks[1:] {
		txs := make(types.Transactions, 0, len(b.Transactions()))
		for i, tx := range b.Transactions() {
			// The signature may no longer verify, so the sender comes from the
			// public key and not from the signer.
			desc, err := pqcrypto.BytesToDescriptor(tx.Descriptor())
			if err != nil {
				t.Fatalf("block %d tx %d: %v", b.NumberU64(), i, err)
			}
			from, err := pqcrypto.PublicKeyAndDescriptorToAddress(tx.RawPublicKeyValue(), desc)
			if err != nil {
				t.Fatalf("block %d tx %d: %v", b.NumberU64(), i, err)
			}
			w, ok := signers[from]
			if !ok {
				t.Fatalf("block %d tx %d: no key in accounts.json for sender %v", b.NumberU64(), i, from)
			}
			tx, err = types.SignTx(tx, signer, w)
			if err != nil {
				t.Fatalf("block %d tx %d: %v", b.NumberU64(), i, err)
			}
			txs = append(txs, tx)
			signed++
		}
		header := types.CopyHeader(b.Header())
		header.ParentHash = parent.Hash()
		header.TxHash = types.DeriveSha(txs, trie.NewStackTrie(nil))
		body := types.Body{Transactions: txs, Withdrawals: b.Withdrawals()}

		statedb, err := bc.StateAt(parent.Root())
		if err != nil {
			t.Fatalf("block %d: no state of the parent: %v", b.NumberU64(), err)
		}
		if _, _, _, err := bc.Processor().Process(types.NewBlockWithHeader(header).WithBody(body), statedb, vm.Config{}); err != nil {
			t.Fatalf("block %d: %v", b.NumberU64(), err)
		}
		header.Root = statedb.IntermediateRoot(true)

		block := types.NewBlockWithHeader(header).WithBody(body)
		if _, err := bc.InsertChain(types.Blocks{block}); err != nil {
			t.Fatalf("block %d: %v", b.NumberU64(), err)
		}
		if block.Hash() != b.Hash() {
			changed++
		}
		if err := rlp.Encode(&out, block); err != nil {
			t.Fatal(err)
		}
		parent = block
	}

	statedb, err := bc.StateAt(parent.Root())
	if err != nil {
		t.Fatal(err)
	}
	dump := statedb.RawDump(&state.DumpConfig{OnlyWithAddresses: true})
	headstate, err := json.MarshalIndent(dump, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	headstate = append(headstate, '\n')

	// Signing again moves no account, and an account whose preimage is missing
	// is left out of the dump.
	old, err := readState(filepath.Join(dir, "headstate.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(dump.Accounts) != len(old) {
		t.Fatalf("head state dump has %d accounts, headstate.json has %d", len(dump.Accounts), len(old))
	}

	if err := os.WriteFile(filepath.Join(dir, "chain.rlp"), out.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "headstate.json"), headstate, 0644); err != nil {
		t.Fatal(err)
	}
	t.Logf("signed %d transactions in %d blocks, %d block hashes changed, head state has %d accounts",
		signed, len(blocks)-1, changed, len(dump.Accounts))
}
