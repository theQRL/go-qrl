// Copyright 2022 The go-ethereum Authors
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

package pathdb

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"
	"math/rand"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/crypto"
	"github.com/theQRL/go-qrl/qrldb"
	"github.com/theQRL/go-qrl/qrldb/memorydb"
	"github.com/theQRL/go-qrl/rlp"
	"github.com/theQRL/go-qrl/trie/testutil"
	"github.com/theQRL/go-qrl/trie/trienode"
	"github.com/theQRL/go-qrl/trie/triestate"
)

func updateTrie(addrHash common.Hash512, root common.Hash512, dirties, cleans map[common.Hash512][]byte) (common.Hash512, *trienode.NodeSet) {
	h, err := newTestHasher(addrHash, root, cleans)
	if err != nil {
		panic(fmt.Errorf("failed to create hasher, err: %w", err))
	}
	for key, val := range dirties {
		if len(val) == 0 {
			h.Delete(key.Bytes())
		} else {
			h.Update(key.Bytes(), val)
		}
	}
	root, nodes, _ := h.Commit(false)
	return root, nodes
}

func generateAccount(storageRoot common.Hash512) types.StateAccount {
	return types.StateAccount{
		Nonce:    uint64(rand.Intn(100)),
		Balance:  big.NewInt(rand.Int63()),
		CodeHash: testutil.RandBytes(32),
		Root:     storageRoot,
	}
}

const (
	createAccountOp int = iota
	modifyAccountOp
	deleteAccountOp
	opLen
)

type genctx struct {
	accounts      map[common.Hash512][]byte
	storages      map[common.Hash512]map[common.Hash512][]byte
	accountOrigin map[common.Address][]byte
	storageOrigin map[common.Address]map[common.Hash512][]byte
	nodes         *trienode.MergedNodeSet
}

func newCtx() *genctx {
	return &genctx{
		accounts:      make(map[common.Hash512][]byte),
		storages:      make(map[common.Hash512]map[common.Hash512][]byte),
		accountOrigin: make(map[common.Address][]byte),
		storageOrigin: make(map[common.Address]map[common.Hash512][]byte),
		nodes:         trienode.NewMergedNodeSet(),
	}
}

type tester struct {
	db        *Database
	roots     []common.Hash512
	preimages map[common.Hash512]common.Address
	accounts  map[common.Hash512][]byte
	storages  map[common.Hash512]map[common.Hash512][]byte

	// state snapshots
	snapAccounts map[common.Hash512]map[common.Hash512][]byte
	snapStorages map[common.Hash512]map[common.Hash512]map[common.Hash512][]byte
}

func newTester(t *testing.T, historyLimit uint64) *tester {
	return newTesterWithStore(t, rawdb.NewMemoryDatabase(), t.TempDir(), historyLimit)
}

// newTesterWithStore creates the tester on top of the given key-value store
// and ancient store directory.
func newTesterWithStore(t *testing.T, kvdb qrldb.KeyValueStore, ancient string, historyLimit uint64) *tester {
	var (
		disk, _ = rawdb.NewDatabaseWithFreezer(kvdb, ancient, "", false)
		db      = New(disk, &Config{
			StateHistory:   historyLimit,
			CleanCacheSize: 256 * 1024,
			DirtyCacheSize: 256 * 1024,
		})
		obj = &tester{
			db:           db,
			preimages:    make(map[common.Hash512]common.Address),
			accounts:     make(map[common.Hash512][]byte),
			storages:     make(map[common.Hash512]map[common.Hash512][]byte),
			snapAccounts: make(map[common.Hash512]map[common.Hash512][]byte),
			snapStorages: make(map[common.Hash512]map[common.Hash512]map[common.Hash512][]byte),
		}
	)
	for i := range 2 * 128 {
		var parent = types.EmptyRootHash
		if len(obj.roots) != 0 {
			parent = obj.roots[len(obj.roots)-1]
		}
		root, nodes, states := obj.generate(parent)
		if err := db.Update(root, parent, uint64(i), nodes, states); err != nil {
			panic(fmt.Errorf("failed to update state changes, err: %w", err))
		}
		obj.roots = append(obj.roots, root)
	}
	return obj
}

func (t *tester) release() {
	t.db.Close()
	t.db.diskdb.Close()
}

func (t *tester) randAccount() (common.Address, []byte) {
	for addrHash, account := range t.accounts {
		return t.preimages[addrHash], account
	}
	return common.Address{}, nil
}

func (t *tester) generateStorage(ctx *genctx, addr common.Address) common.Hash512 {
	var (
		addrHash = crypto.Keccak512Hash(addr.Bytes())
		storage  = make(map[common.Hash512][]byte)
		origin   = make(map[common.Hash512][]byte)
	)
	for range 10 {
		v, _ := rlp.EncodeToBytes(common.TrimLeftZeroes(testutil.RandBytes(32)))
		hash := testutil.RandomHash()

		storage[hash] = v
		origin[hash] = nil
	}
	root, set := updateTrie(addrHash, types.EmptyRootHash, storage, nil)

	ctx.storages[addrHash] = storage
	ctx.storageOrigin[addr] = origin
	ctx.nodes.Merge(set)
	return root
}

func (t *tester) mutateStorage(ctx *genctx, addr common.Address, root common.Hash512) common.Hash512 {
	var (
		addrHash = crypto.Keccak512Hash(addr.Bytes())
		storage  = make(map[common.Hash512][]byte)
		origin   = make(map[common.Hash512][]byte)
	)
	for hash, val := range t.storages[addrHash] {
		origin[hash] = val
		storage[hash] = nil

		if len(origin) == 3 {
			break
		}
	}
	for range 3 {
		v, _ := rlp.EncodeToBytes(common.TrimLeftZeroes(testutil.RandBytes(32)))
		hash := testutil.RandomHash()

		storage[hash] = v
		origin[hash] = nil
	}
	root, set := updateTrie(crypto.Keccak512Hash(addr.Bytes()), root, storage, t.storages[addrHash])

	ctx.storages[addrHash] = storage
	ctx.storageOrigin[addr] = origin
	ctx.nodes.Merge(set)
	return root
}

func (t *tester) clearStorage(ctx *genctx, addr common.Address, root common.Hash512) common.Hash512 {
	var (
		addrHash = crypto.Keccak512Hash(addr.Bytes())
		storage  = make(map[common.Hash512][]byte)
		origin   = make(map[common.Hash512][]byte)
	)
	for hash, val := range t.storages[addrHash] {
		origin[hash] = val
		storage[hash] = nil
	}
	root, set := updateTrie(addrHash, root, storage, t.storages[addrHash])
	if root != types.EmptyRootHash {
		panic("failed to clear storage trie")
	}
	ctx.storages[addrHash] = storage
	ctx.storageOrigin[addr] = origin
	ctx.nodes.Merge(set)
	return root
}

func (t *tester) generate(parent common.Hash512) (common.Hash512, *trienode.MergedNodeSet, *triestate.Set) {
	var (
		ctx     = newCtx()
		dirties = make(map[common.Hash512]struct{})
	)
	for i := range 20 {
		// Start with account creation always
		op := createAccountOp
		if i > 0 {
			op = rand.Intn(opLen)
		}
		switch op {
		case createAccountOp:
			// account creation
			addr := testutil.RandomAddress()
			addrHash := crypto.Keccak512Hash(addr.Bytes())
			if _, ok := t.accounts[addrHash]; ok {
				continue
			}
			if _, ok := dirties[addrHash]; ok {
				continue
			}
			dirties[addrHash] = struct{}{}

			root := t.generateStorage(ctx, addr)
			ctx.accounts[addrHash] = types.SlimAccountRLP(generateAccount(root))
			ctx.accountOrigin[addr] = nil
			t.preimages[addrHash] = addr

		case modifyAccountOp:
			// account mutation
			addr, account := t.randAccount()
			if addr == (common.Address{}) {
				continue
			}
			addrHash := crypto.Keccak512Hash(addr.Bytes())
			if _, ok := dirties[addrHash]; ok {
				continue
			}
			dirties[addrHash] = struct{}{}

			acct, _ := types.FullAccount(account)
			stRoot := t.mutateStorage(ctx, addr, acct.Root)
			newAccount := types.SlimAccountRLP(generateAccount(stRoot))

			ctx.accounts[addrHash] = newAccount
			ctx.accountOrigin[addr] = account

		case deleteAccountOp:
			// account deletion
			addr, account := t.randAccount()
			if addr == (common.Address{}) {
				continue
			}
			addrHash := crypto.Keccak512Hash(addr.Bytes())
			if _, ok := dirties[addrHash]; ok {
				continue
			}
			dirties[addrHash] = struct{}{}

			acct, _ := types.FullAccount(account)
			if acct.Root != types.EmptyRootHash {
				t.clearStorage(ctx, addr, acct.Root)
			}
			ctx.accounts[addrHash] = nil
			ctx.accountOrigin[addr] = account
		}
	}
	root, set := updateTrie(common.Hash512{}, parent, ctx.accounts, t.accounts)
	ctx.nodes.Merge(set)

	// Save state snapshot before commit
	t.snapAccounts[parent] = copyAccounts(t.accounts)
	t.snapStorages[parent] = copyStorages(t.storages)

	// Commit all changes to live state set
	for addrHash, account := range ctx.accounts {
		if len(account) == 0 {
			delete(t.accounts, addrHash)
		} else {
			t.accounts[addrHash] = account
		}
	}
	for addrHash, slots := range ctx.storages {
		if _, ok := t.storages[addrHash]; !ok {
			t.storages[addrHash] = make(map[common.Hash512][]byte)
		}
		for sHash, slot := range slots {
			if len(slot) == 0 {
				delete(t.storages[addrHash], sHash)
			} else {
				t.storages[addrHash][sHash] = slot
			}
		}
	}
	return root, ctx.nodes, triestate.New(ctx.accountOrigin, ctx.storageOrigin)
}

// lastHash returns the latest root hash, or empty if nothing is cached.
func (t *tester) lastHash() common.Hash512 {
	if len(t.roots) == 0 {
		return common.Hash512{}
	}
	return t.roots[len(t.roots)-1]
}

func (t *tester) verifyState(root common.Hash512) error {
	reader, err := t.db.Reader(root)
	if err != nil {
		return err
	}
	_, err = reader.Node(common.Hash512{}, nil, root)
	if err != nil {
		return errors.New("root node is not available")
	}
	for addrHash, account := range t.snapAccounts[root] {
		path := crypto.Keccak512(addrHash.Bytes())
		blob, err := reader.Node(common.Hash512{}, path, crypto.Keccak512Hash(account))
		if err != nil || !bytes.Equal(blob, account) {
			return fmt.Errorf("account is mismatched: %w", err)
		}
	}
	for addrHash, slots := range t.snapStorages[root] {
		for hash, slot := range slots {
			path := crypto.Keccak512(hash.Bytes())
			blob, err := reader.Node(addrHash, path, crypto.Keccak512Hash(slot))
			if err != nil || !bytes.Equal(blob, slot) {
				return fmt.Errorf("slot is mismatched: %w", err)
			}
		}
	}
	return nil
}

func (t *tester) verifyHistory() error {
	bottom := t.bottomIndex()
	for i, root := range t.roots {
		// The state history related to the state above disk layer should not exist.
		if i > bottom {
			_, err := readHistory(t.db.freezer, uint64(i+1))
			if err == nil {
				return errors.New("unexpected state history")
			}
			continue
		}
		// The state history related to the state below or equal to the disk layer
		// should exist.
		obj, err := readHistory(t.db.freezer, uint64(i+1))
		if err != nil {
			return err
		}
		parent := types.EmptyRootHash
		if i != 0 {
			parent = t.roots[i-1]
		}
		if obj.meta.parent != parent {
			return fmt.Errorf("unexpected parent, want: %x, got: %x", parent, obj.meta.parent)
		}
		if obj.meta.root != root {
			return fmt.Errorf("unexpected root, want: %x, got: %x", root, obj.meta.root)
		}
	}
	return nil
}

// bottomIndex returns the index of current disk layer.
func (t *tester) bottomIndex() int {
	bottom := t.db.tree.bottom()
	for i := 0; i < len(t.roots); i++ {
		if t.roots[i] == bottom.rootHash() {
			return i
		}
	}
	return -1
}

func TestDatabaseRollback(t *testing.T) {
	// Verify state histories
	tester := newTester(t, 0)
	defer tester.release()

	if err := tester.verifyHistory(); err != nil {
		t.Fatalf("Invalid state history, err: %v", err)
	}
	// Revert database from top to bottom
	for i := tester.bottomIndex(); i >= 0; i-- {
		root := tester.roots[i]
		parent := types.EmptyRootHash
		if i > 0 {
			parent = tester.roots[i-1]
		}
		loader := newHashLoader(tester.snapAccounts[root], tester.snapStorages[root])
		if err := tester.db.Recover(parent, loader); err != nil {
			t.Fatalf("Failed to revert db, err: %v", err)
		}
		if i > 0 {
			if err := tester.verifyState(parent); err != nil {
				t.Fatalf("Failed to verify state, err: %v", err)
			}
		}
	}
	if tester.db.tree.len() != 1 {
		t.Fatal("Only disk layer is expected")
	}
}

func TestDatabaseRecoverable(t *testing.T) {
	var (
		tester = newTester(t, 0)
		index  = tester.bottomIndex()
	)
	defer tester.release()

	var cases = []struct {
		root   common.Hash512
		expect bool
	}{
		// Unknown state should be unrecoverable
		{common.Hash512{0x1}, false},

		// Initial state should be recoverable
		{types.EmptyRootHash, true},

		// Initial state should be recoverable
		{common.Hash512{}, true},

		// Layers below current disk layer are recoverable
		{tester.roots[index-1], true},

		// Disklayer itself is not recoverable, since it's
		// available for accessing.
		{tester.roots[index], false},

		// Layers above current disk layer are not recoverable
		// since they are available for accessing.
		{tester.roots[index+1], false},
	}
	for i, c := range cases {
		result := tester.db.Recoverable(c.root)
		if result != c.expect {
			t.Fatalf("case: %d, unexpected result, want %t, got %t", i, c.expect, result)
		}
	}
}

// TestRecoverableDisabled checks that a database disabled for state sync
// reports nothing as recoverable, matching Recover which refuses to roll
// back mid-sync. Regression test for a snap-sync restart crash loop: during
// chain repair Recoverable returned true while Recover returned
// errDatabaseWaitSync, so setHeadBeyondRoot tripped a log.Crit.
func TestRecoverableDisabled(t *testing.T) {
	tester := newTester(t, 0)
	defer tester.release()

	// A state below the disk layer is recoverable while the database is active.
	root := tester.roots[tester.bottomIndex()-1]
	if !tester.db.Recoverable(root) {
		t.Fatalf("state below the disk layer should be recoverable while active")
	}
	// Disable the database to simulate an interrupted, still-running snap sync.
	if err := tester.db.Disable(); err != nil {
		t.Fatalf("failed to disable database: %v", err)
	}
	// Recover refuses while the sync is in progress.
	loader := newHashLoader(tester.snapAccounts[root], tester.snapStorages[root])
	if err := tester.db.Recover(root, loader); !errors.Is(err, errDatabaseWaitSync) {
		t.Fatalf("Recover: want errDatabaseWaitSync, got %v", err)
	}
	// Recoverable must agree, otherwise chain repair enters a Recover it
	// believes is safe and crashes on the waitSync error.
	if tester.db.Recoverable(root) {
		t.Fatalf("disabled database must not report any state as recoverable")
	}
}

func TestDisable(t *testing.T) {
	tester := newTester(t, 0)
	defer tester.release()

	_, stored := rawdb.ReadAccountTrieNode(tester.db.diskdb, nil)
	if err := tester.db.Disable(); err != nil {
		t.Fatalf("Failed to deactivate database: %v", err)
	}
	if err := tester.db.Enable(types.EmptyRootHash); err == nil {
		t.Fatal("Invalid activation should be rejected")
	}
	if err := tester.db.Enable(stored); err != nil {
		t.Fatalf("Failed to activate database: %v", err)
	}

	// Ensure journal is deleted from disk
	if blob := rawdb.ReadTrieJournal(tester.db.diskdb); len(blob) != 0 {
		t.Fatal("Failed to clean journal")
	}
	// Ensure all trie histories are removed
	n, err := tester.db.freezer.Ancients()
	if err != nil {
		t.Fatal("Failed to clean state history")
	}
	if n != 0 {
		t.Fatal("Failed to clean state history")
	}
	// Verify layer tree structure, single disk layer is expected
	if tester.db.tree.len() != 1 {
		t.Fatalf("Extra layer kept %d", tester.db.tree.len())
	}
	if tester.db.tree.bottom().rootHash() != stored {
		t.Fatalf("Root hash is not matched exp %x got %x", stored, tester.db.tree.bottom().rootHash())
	}
}

// syncTracker is an in-memory key-value store that remembers its content as of
// the last SyncKeyValue: what a crash leaves behind when writes are not synced,
// as with Pebble in gqrl. The freezers write their files directly.
type syncTracker struct {
	qrldb.KeyValueStore
	synced map[string][]byte
}

func newSyncTracker() *syncTracker {
	return &syncTracker{
		KeyValueStore: memorydb.New(),
		synced:        make(map[string][]byte),
	}
}

func (s *syncTracker) SyncKeyValue() error {
	s.synced = make(map[string][]byte)

	it := s.NewIterator(nil, nil)
	defer it.Release()

	for it.Next() {
		s.synced[string(it.Key())] = common.CopyBytes(it.Value())
	}
	return it.Error()
}

// crash returns a key-value store holding the content as of the last sync.
func (s *syncTracker) crash() qrldb.KeyValueStore {
	db := memorydb.New()
	for k, v := range s.synced {
		db.Put([]byte(k), v)
	}
	return db
}

// TestReactivationCrash checks that the database can be opened after a crash
// right after its reactivation at the end of a state sync reset the state
// histories: the persistent state id reset must reach the disk before the
// freezer is reset.
func TestReactivationCrash(t *testing.T) {
	var (
		kvdb    = newSyncTracker()
		ancient = t.TempDir()
		tester  = newTesterWithStore(t, kvdb, ancient, 0)

		released bool
	)
	defer func() {
		if !released {
			tester.release()
		}
	}()
	// Persist everything: a state id above zero and the state histories,
	// all on disk.
	if err := tester.db.Commit(tester.lastHash(), false); err != nil {
		t.Fatalf("Failed to commit, err: %v", err)
	}
	if err := kvdb.SyncKeyValue(); err != nil {
		t.Fatalf("Failed to sync, err: %v", err)
	}
	if rawdb.ReadPersistentStateID(kvdb) == 0 {
		t.Fatal("Persistent state id should be above zero")
	}
	_, stored := rawdb.ReadAccountTrieNode(tester.db.diskdb, nil)

	// A state sync ends with the reactivation, and the machine crashes right
	// after the freezer reset: only the key-value writes synced before it
	// survive, the freezer keeps its files.
	if err := tester.db.Disable(); err != nil {
		t.Fatalf("Failed to disable database: %v", err)
	}
	if err := tester.db.Enable(stored); err != nil {
		t.Fatalf("Failed to enable database: %v", err)
	}
	if n, err := tester.db.freezer.Ancients(); err != nil || n != 0 {
		t.Fatalf("The state histories weren't reset, items: %d, err: %v", n, err)
	}
	crashed := kvdb.crash()
	tester.release()
	released = true

	// The state id that survived the crash must match the emptied state
	// history, otherwise the database can't be opened.
	if id := rawdb.ReadPersistentStateID(crashed); id != 0 {
		t.Fatalf("Persistent state id %d survived the crash, the state histories did not", id)
	}
	disk, err := rawdb.NewDatabaseWithFreezer(crashed, ancient, "", false)
	if err != nil {
		t.Fatalf("Failed to reopen database: %v", err)
	}
	defer disk.Close()

	db := New(disk, &Config{CleanCacheSize: 256 * 1024, DirtyCacheSize: 256 * 1024})
	defer db.Close()

	if db.tree.bottom().stateID() != 0 {
		t.Fatalf("Unexpected state id %d of the reopened database", db.tree.bottom().stateID())
	}
}

func TestCommit(t *testing.T) {
	tester := newTester(t, 0)
	defer tester.release()

	if err := tester.db.Commit(tester.lastHash(), false); err != nil {
		t.Fatalf("Failed to cap database, err: %v", err)
	}
	// Verify layer tree structure, single disk layer is expected
	if tester.db.tree.len() != 1 {
		t.Fatal("Layer tree structure is invalid")
	}
	if tester.db.tree.bottom().rootHash() != tester.lastHash() {
		t.Fatal("Layer tree structure is invalid")
	}
	// Verify states
	if err := tester.verifyState(tester.lastHash()); err != nil {
		t.Fatalf("State is invalid, err: %v", err)
	}
	// Verify state histories
	if err := tester.verifyHistory(); err != nil {
		t.Fatalf("State history is invalid, err: %v", err)
	}
}

func TestJournal(t *testing.T) {
	tester := newTester(t, 0)
	defer tester.release()

	if err := tester.db.Journal(tester.lastHash()); err != nil {
		t.Errorf("Failed to journal, err: %v", err)
	}
	tester.db.Close()
	tester.db = New(tester.db.diskdb, nil)

	// Verify states including disk layer and all diff on top.
	for i := 0; i < len(tester.roots); i++ {
		if i >= tester.bottomIndex() {
			if err := tester.verifyState(tester.roots[i]); err != nil {
				t.Fatalf("Invalid state, err: %v", err)
			}
			continue
		}
		if err := tester.verifyState(tester.roots[i]); err == nil {
			t.Fatal("Unexpected state")
		}
	}
}

func TestCorruptedJournal(t *testing.T) {
	tester := newTester(t, 0)
	defer tester.release()

	if err := tester.db.Journal(tester.lastHash()); err != nil {
		t.Errorf("Failed to journal, err: %v", err)
	}
	tester.db.Close()
	_, root := rawdb.ReadAccountTrieNode(tester.db.diskdb, nil)

	// Mutate the journal in disk, it should be regarded as invalid
	blob := rawdb.ReadTrieJournal(tester.db.diskdb)
	blob[0] = byte(journalVersion + 1)
	rawdb.WriteTrieJournal(tester.db.diskdb, blob)

	// Verify states, all not-yet-written states should be discarded
	tester.db = New(tester.db.diskdb, nil)
	for i := 0; i < len(tester.roots); i++ {
		if tester.roots[i] == root {
			if err := tester.verifyState(root); err != nil {
				t.Fatalf("Disk state is corrupted, err: %v", err)
			}
			continue
		}
		if err := tester.verifyState(tester.roots[i]); err == nil {
			t.Fatal("Unexpected state")
		}
	}
}

// TestTailTruncateHistory function is designed to test a specific edge case where,
// when history objects are removed from the end, it should trigger a state flush
// if the ID of the new tail object is even higher than the persisted state ID.
//
// For example, let's say the ID of the persistent state is 10, and the current
// history objects range from ID(5) to ID(15). As we accumulate six more objects,
// the history will expand to cover ID(11) to ID(21). ID(11) then becomes the
// oldest history object, and its ID is even higher than the stored state.
//
// In this scenario, it is mandatory to update the persistent state before
// truncating the tail histories. This ensures that the ID of the persistent state
// always falls within the range of [oldest-history-id, latest-history-id].
func TestTailTruncateHistory(t *testing.T) {
	tester := newTester(t, 10)
	defer tester.release()

	tester.db.Close()
	tester.db = New(tester.db.diskdb, &Config{StateHistory: 10})

	head, err := tester.db.freezer.Ancients()
	if err != nil {
		t.Fatalf("Failed to obtain freezer head")
	}
	stored := rawdb.ReadPersistentStateID(tester.db.diskdb)
	if head != stored {
		t.Fatalf("Failed to truncate excess history object above, stored: %d, head: %d", stored, head)
	}
}

// copyAccounts returns a deep-copied account set of the provided one.
func copyAccounts(set map[common.Hash512][]byte) map[common.Hash512][]byte {
	copied := make(map[common.Hash512][]byte, len(set))
	for key, val := range set {
		copied[key] = common.CopyBytes(val)
	}
	return copied
}

// copyStorages returns a deep-copied storage set of the provided one.
func copyStorages(set map[common.Hash512]map[common.Hash512][]byte) map[common.Hash512]map[common.Hash512][]byte {
	copied := make(map[common.Hash512]map[common.Hash512][]byte, len(set))
	for addrHash, subset := range set {
		copied[addrHash] = make(map[common.Hash512][]byte, len(subset))
		for key, val := range subset {
			copied[addrHash][key] = common.CopyBytes(val)
		}
	}
	return copied
}
