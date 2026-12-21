// Copyright 2019 The go-ethereum Authors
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

package dnsdisc

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"maps"
	"net"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/davecgh/go-spew/spew"
	"github.com/theQRL/go-qrl/common/mclock"
	"github.com/theQRL/go-qrl/crypto"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/internal/testlog"
	"github.com/theQRL/go-qrl/log"
	"github.com/theQRL/go-qrl/p2p/qnode"
)

// To regenerate the signed tree in testdata, run
//
//	go test ./p2p/dnsdisc/ -run TestClientSyncTreeVector -write-test-tree
var writeTestTreeFlag = flag.Bool("write-test-tree", false, "Overwrite the signed test tree in testdata/")

var (
	signingKeyForTesting, _ = nodekey.HexToKey("dc599867fc513f8f5e2c2c9c489cde5e71362d1d9ec6e693e0de063236ed1240dc599867fc513f8f5e2c2c9c489cde5e")
	otherKeyForTesting, _   = nodekey.HexToKey("45a915e4d060149eb4365960e6a7a45f334393093061116b197e3240065ff2d845a915e4d060149eb4365960e6a7a45f")
)

func TestClientSyncTree(t *testing.T) {
	var (
		nodes       = testNodes(3)
		_, linkURL  = makeTestTree("morenodes.example.org", nil, nil)
		wantLinks   = []string{linkURL}
		tree, url   = makeTestTree("n", nodes, wantLinks)
		r           = mapResolver(tree.ToTXT("n"))
		wantSeq     = uint(1)
		wantRecords = 1 + 1 + 1 + 3 + 1 // root, key, branch, nodes, link
	)
	if len(r) != wantRecords {
		t.Fatalf("tree has %d TXT records, want %d", len(r), wantRecords)
	}

	c := NewClient(Config{Resolver: r, Logger: testlog.Logger(t, log.LvlTrace)})
	stree, err := c.SyncTree(url)
	if err != nil {
		t.Fatal("sync error:", err)
	}
	if !reflect.DeepEqual(sortByID(stree.Nodes()), sortByID(nodes)) {
		t.Errorf("wrong nodes in synced tree:\nhave %v\nwant %v", spew.Sdump(stree.Nodes()), spew.Sdump(nodes))
	}
	if !reflect.DeepEqual(stree.Links(), wantLinks) {
		t.Errorf("wrong links in synced tree: %v", stree.Links())
	}
	if stree.Seq() != wantSeq {
		t.Errorf("synced tree has wrong seq: %d", stree.Seq())
	}
	// The synced tree is the tree that was published, with its signature and key.
	if !reflect.DeepEqual(stree.ToTXT("n"), tree.ToTXT("n")) {
		t.Errorf("TXT records of the synced tree differ from the ones of the tree")
	}
}

// testTree is a signed tree as it is stored in testdata.
type testTree struct {
	URL   string            `json:"url"`
	Nodes []string          `json:"nodes"`
	Links []string          `json:"links"`
	TXT   map[string]string `json:"txt"`
}

// This test syncs a tree which was signed when the test was written. It ensures that
// trees which have been published stay valid.
func TestClientSyncTreeVector(t *testing.T) {
	const file = "testdata/tree.json"
	if *writeTestTreeFlag {
		nodes := []*qnode.Node{
			qnode.NewUnsigned(qnode.HexID("0b6ff6e18624607120773c6548d2901271e1b8d01b365325589c6b2716c016f00b6ff6e18624607120773c6548d2901271e1b8d01b365325589c6b2716c016f0"), net.IP{203, 0, 113, 1}, 30303, 30303),
			qnode.NewUnsigned(qnode.HexID("8eb5c8f132cd5d4d1ff1cb61a4033112c854c9094af803343d6db07eb9da70d28eb5c8f132cd5d4d1ff1cb61a4033112c854c9094af803343d6db07eb9da70d2"), net.IP{203, 0, 113, 2}, 30303, 30301),
			qnode.NewUnsigned(qnode.HexID("ae26b01ca59d0d1936c5e664ace5c143475f3052c7638784359c1db9f9f54b5aae26b01ca59d0d1936c5e664ace5c143475f3052c7638784359c1db9f9f54b5a"), net.ParseIP("2001:db8::3"), 30303, 30303),
		}
		link := URL("morenodes.example.org", otherKeyForTesting.Public())
		tree, err := MakeTree(7, nodes, []string{link})
		if err != nil {
			t.Fatal(err)
		}
		url, err := tree.Sign(signingKeyForTesting, "n")
		if err != nil {
			t.Fatal(err)
		}
		tt := testTree{URL: url, Links: []string{link}, TXT: tree.ToTXT("n")}
		for _, n := range sortByID(nodes) {
			tt.Nodes = append(tt.Nodes, n.URL())
		}
		enc, err := json.MarshalIndent(tt, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, append(enc, '\n'), 0644); err != nil {
			t.Fatal(err)
		}
	}

	var tt testTree
	enc, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(enc, &tt); err != nil {
		t.Fatal(err)
	}
	// The URL of the tree has the hash of the key entry. The key is derived from
	// its seed in the same way everywhere.
	if want := URL("n", signingKeyForTesting.Public()); tt.URL != want {
		t.Fatalf("wrong tree URL %q, want %q", tt.URL, want)
	}

	c := NewClient(Config{Resolver: mapResolver(tt.TXT), Logger: testlog.Logger(t, log.LvlTrace)})
	stree, err := c.SyncTree(tt.URL)
	if err != nil {
		t.Fatal("sync error:", err)
	}
	var nodes []string
	for _, n := range sortByID(stree.Nodes()) {
		nodes = append(nodes, n.URL())
	}
	if !slices.Equal(nodes, tt.Nodes) {
		t.Errorf("wrong nodes in synced tree: %v, want %v", nodes, tt.Nodes)
	}
	if !slices.Equal(stree.Links(), tt.Links) {
		t.Errorf("wrong links in synced tree: %v, want %v", stree.Links(), tt.Links)
	}
	if stree.Seq() != 7 {
		t.Errorf("synced tree has wrong seq: %d", stree.Seq())
	}
	if !reflect.DeepEqual(stree.ToTXT("n"), tt.TXT) {
		t.Errorf("TXT records of the synced tree differ from the stored ones")
	}

	// The tree is not accepted with a signature that does not verify.
	root := tt.TXT["n"]
	for name, modified := range map[string]string{
		"other seq":    strings.Replace(root, " seq=7 ", " seq=8 ", 1),
		"other prefix": strings.Replace(root, "sig=", "sig=A", 1),
	} {
		if modified == root {
			t.Fatalf("%s: root entry not modified", name)
		}
		txt := maps.Clone(tt.TXT)
		txt["n"] = modified
		c := NewClient(Config{Resolver: mapResolver(txt)})
		_, err := c.SyncTree(tt.URL)
		if want := (entryError{typ: "root", err: errInvalidSig}); err != want {
			t.Errorf("%s: wrong sync error %v, want %v", name, err, want)
		}
	}
}

// In this test, syncing the tree fails because it contains an invalid node entry.
func TestClientSyncTreeBadNode(t *testing.T) {
	badEntry := &testEntry{"qnode://-----"}
	badHash := subdomain(badEntry)
	tree, _ := MakeTree(3, nil, nil)
	tree.entries[badHash] = badEntry
	tree.root.eroot = badHash
	url, _ := tree.Sign(signingKeyForTesting, "n")

	c := NewClient(Config{Resolver: mapResolver(tree.ToTXT("n")), Logger: testlog.Logger(t, log.LvlTrace)})
	_, err := c.SyncTree(url)
	wantErr := nameError{name: entryName(badHash, "n"), err: entryError{typ: "node", err: errInvalidNode}}
	if err != wantErr {
		t.Fatalf("expected sync error %q, got %q", wantErr, err)
	}
}

// testEntry is a tree entry with arbitrary content.
type testEntry struct{ text string }

func (e *testEntry) String() string { return e.text }

// This test checks the errors of a sync for trees which are not what the URL says, and
// for trees with entries in the wrong place.
func TestClientSyncTreeErrors(t *testing.T) {
	nodes := testNodes(3)
	tree, url := makeTestTree("n", nodes, nil)
	keyHash := subdomain(tree.key)

	// A tree with the same content, signed with another key.
	otherTree, _ := MakeTree(1, nodes, nil)
	otherURL, err := otherTree.Sign(otherKeyForTesting, "n")
	if err != nil {
		t.Fatal(err)
	}
	otherKeyHash := subdomain(otherTree.key)

	// The hash of a node entry of the tree.
	var nodeHash string
	for hash, e := range tree.entries {
		if _, ok := e.(*nodeEntry); ok {
			nodeHash = hash
		}
	}

	tests := []struct {
		name    string
		url     string
		modify  func(txt map[string]string)
		wantErr error
	}{
		{
			name:   "unmodified",
			url:    url,
			modify: func(txt map[string]string) {},
		},
		{
			name:    "no key entry",
			url:     url,
			modify:  func(txt map[string]string) { delete(txt, entryName(keyHash, "n")) },
			wantErr: errors.New("not found"),
		},
		{
			name:    "key entry of another key",
			url:     url,
			modify:  func(txt map[string]string) { txt[entryName(keyHash, "n")] = otherTree.key.String() },
			wantErr: nameError{entryName(keyHash, "n"), errHashMismatch},
		},
		{
			name:    "root signed with another key",
			url:     url,
			modify:  func(txt map[string]string) { txt["n"] = otherTree.root.String() },
			wantErr: entryError{"root", errInvalidSig},
		},
		{
			// Both the key entry and the root are replaced. The URL has the hash
			// of the key, and the tree of another key is not accepted for it.
			name: "tree of another key",
			url:  url,
			modify: func(txt map[string]string) {
				clear(txt)
				maps.Copy(txt, otherTree.ToTXT("n"))
			},
			wantErr: errors.New("not found"),
		},
		{
			name: "tree of another key at the hash of the key",
			url:  url,
			modify: func(txt map[string]string) {
				clear(txt)
				maps.Copy(txt, otherTree.ToTXT("n"))
				txt[entryName(keyHash, "n")] = txt[entryName(otherKeyHash, "n")]
			},
			wantErr: nameError{entryName(keyHash, "n"), errHashMismatch},
		},
		{
			name:    "URL with the hash of an entry which is not a key",
			url:     linkPrefix + nodeHash + "@n",
			modify:  func(txt map[string]string) {},
			wantErr: nameError{entryName(nodeHash, "n"), errNoKey},
		},
		{
			name:    "URL of another key",
			url:     otherURL,
			modify:  func(txt map[string]string) { txt[entryName(otherKeyHash, "n")] = otherTree.key.String() },
			wantErr: entryError{"root", errInvalidSig},
		},
		{
			name:    "no root",
			url:     url,
			modify:  func(txt map[string]string) { delete(txt, "n") },
			wantErr: errors.New("not found"),
		},
		{
			name:    "root of an earlier version",
			url:     url,
			modify:  func(txt map[string]string) { txt["n"] = strings.Replace(txt["n"], "root:v2", "root:v1", 1) },
			wantErr: nameError{"n", errNoRoot},
		},
		{
			name:    "modified node entry",
			url:     url,
			modify:  func(txt map[string]string) { txt[entryName(nodeHash, "n")] = nodes[0].URL() + "0" },
			wantErr: nameError{entryName(nodeHash, "n"), errHashMismatch},
		},
		{
			name:    "missing node entry",
			url:     url,
			modify:  func(txt map[string]string) { delete(txt, entryName(nodeHash, "n")) },
			wantErr: errors.New("not found"),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			txt := tree.ToTXT("n")
			test.modify(txt)
			c := NewClient(Config{Resolver: mapResolver(txt), RateLimit: 500})
			_, err := c.SyncTree(test.url)
			if !reflect.DeepEqual(err, test.wantErr) {
				t.Fatalf("wrong sync error %q, want %q", err, test.wantErr)
			}
		})
	}

	// Entries in the wrong place: the tree is signed, with correct hashes.
	subtreeTests := []struct {
		name    string
		modify  func(tree *Tree) entry
		wantErr error
	}{
		{
			name: "key entry in node tree",
			modify: func(tree *Tree) entry {
				e := &keyEntry{otherKeyForTesting.Public()}
				tree.root.eroot = subdomain(e)
				return e
			},
			wantErr: errKeyInTree,
		},
		{
			name: "key entry in link tree",
			modify: func(tree *Tree) entry {
				e := &keyEntry{otherKeyForTesting.Public()}
				tree.root.lroot = subdomain(e)
				return e
			},
			wantErr: errKeyInTree,
		},
		{
			name: "link entry in node tree",
			modify: func(tree *Tree) entry {
				e := newLinkEntry("other", otherKeyForTesting.Public())
				tree.root.eroot = subdomain(e)
				return e
			},
			wantErr: errLinkInQNRTree,
		},
		{
			name: "node entry in link tree",
			modify: func(tree *Tree) entry {
				e := &nodeEntry{nodes[0]}
				tree.root.lroot = subdomain(e)
				return e
			},
			wantErr: errQNRInLinkTree,
		},
	}
	for _, test := range subtreeTests {
		t.Run(test.name, func(t *testing.T) {
			tree, _ := MakeTree(1, nodes, nil)
			e := test.modify(tree)
			tree.entries[subdomain(e)] = e
			url, err := tree.Sign(signingKeyForTesting, "n")
			if err != nil {
				t.Fatal(err)
			}
			c := NewClient(Config{Resolver: mapResolver(tree.ToTXT("n")), RateLimit: 500})
			if _, err := c.SyncTree(url); err != test.wantErr {
				t.Fatalf("wrong sync error %q, want %q", err, test.wantErr)
			}
		})
	}
}

// This test checks that randomIterator finds all entries.
func TestIterator(t *testing.T) {
	var (
		nodes     = testNodes(30)
		tree, url = makeTestTree("n", nodes, nil)
		r         = mapResolver(tree.ToTXT("n"))
	)

	c := NewClient(Config{
		Resolver:  r,
		Logger:    testlog.Logger(t, log.LvlTrace),
		RateLimit: 500,
	})
	it, err := c.NewIterator(url)
	if err != nil {
		t.Fatal(err)
	}

	checkIterator(t, it, nodes)
}

func TestIteratorCloseWithoutNext(t *testing.T) {
	tree1, url1 := makeTestTree("t1", nil, nil)
	c := NewClient(Config{Resolver: newMapResolver(tree1.ToTXT("t1"))})
	it, err := c.NewIterator(url1)
	if err != nil {
		t.Fatal(err)
	}

	it.Close()
	ok := it.Next()
	if ok {
		t.Fatal("Next returned true after Close")
	}
}

// This test checks if closing randomIterator races.
func TestIteratorClose(t *testing.T) {
	var (
		nodes       = testNodes(500)
		tree1, url1 = makeTestTree("t1", nodes, nil)
	)

	c := NewClient(Config{Resolver: newMapResolver(tree1.ToTXT("t1"))})
	it, err := c.NewIterator(url1)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		for it.Next() {
			_ = it.Node()
		}
		close(done)
	}()

	time.Sleep(50 * time.Millisecond)
	it.Close()
	<-done
}

// This test checks that randomIterator traverses linked trees as well as explicitly added trees.
func TestIteratorLinks(t *testing.T) {
	var (
		nodes       = testNodes(40)
		tree1, url1 = makeTestTree("t1", nodes[:10], nil)
		tree2, url2 = makeTestTree("t2", nodes[10:], []string{url1})
	)

	c := NewClient(Config{
		Resolver:  newMapResolver(tree1.ToTXT("t1"), tree2.ToTXT("t2")),
		Logger:    testlog.Logger(t, log.LvlTrace),
		RateLimit: 500,
	})
	it, err := c.NewIterator(url2)
	if err != nil {
		t.Fatal(err)
	}

	checkIterator(t, it, nodes)
}

// This test verifies that randomIterator re-checks the root of the tree to catch
// updates to nodes.
func TestIteratorNodeUpdates(t *testing.T) {
	var (
		clock    = new(mclock.Simulated)
		nodes    = testNodes(30)
		resolver = newMapResolver()
		c        = NewClient(Config{
			Resolver:        resolver,
			Logger:          testlog.Logger(t, log.LvlTrace),
			RecheckInterval: 20 * time.Minute,
			RateLimit:       500,
		})
	)
	c.clock = clock
	tree1, url := makeTestTree("n", nodes[:25], nil)
	it, err := c.NewIterator(url)
	if err != nil {
		t.Fatal(err)
	}

	// Sync the original tree.
	resolver.add(tree1.ToTXT("n"))
	checkIterator(t, it, nodes[:25])

	// Ensure RandomNode returns the new nodes after the tree is updated.
	updateSomeNodes(nodes)
	tree2, _ := makeTestTree("n", nodes, nil)
	clear(resolver)
	resolver.add(tree2.ToTXT("n"))
	t.Log("tree updated")

	clock.Run(c.cfg.RecheckInterval + 1*time.Second)
	checkIterator(t, it, nodes)
}

// This test checks that the tree root is rechecked when a couple of leaf
// requests have failed. The test is just like TestIteratorNodeUpdates, but
// without advancing the clock by recheckInterval after the tree update.
func TestIteratorRootRecheckOnFail(t *testing.T) {
	var (
		clock    = new(mclock.Simulated)
		nodes    = testNodes(30)
		resolver = newMapResolver()
		c        = NewClient(Config{
			Resolver:        resolver,
			Logger:          testlog.Logger(t, log.LvlTrace),
			RecheckInterval: 20 * time.Minute,
			RateLimit:       500,
			// Disabling the cache is required for this test because the client doesn't
			// notice leaf failures if all records are cached.
			CacheLimit: 1,
		})
	)
	c.clock = clock
	tree1, url := makeTestTree("n", nodes[:25], nil)
	it, err := c.NewIterator(url)
	if err != nil {
		t.Fatal(err)
	}

	// Sync the original tree.
	resolver.add(tree1.ToTXT("n"))
	checkIterator(t, it, nodes[:25])

	// Ensure RandomNode returns the new nodes after the tree is updated.
	updateSomeNodes(nodes)
	tree2, _ := makeTestTree("n", nodes, nil)
	clear(resolver)
	resolver.add(tree2.ToTXT("n"))
	t.Log("tree updated")

	checkIterator(t, it, nodes)
}

// This test checks that the iterator works correctly when the tree is initially empty.
func TestIteratorEmptyTree(t *testing.T) {
	var (
		clock    = new(mclock.Simulated)
		nodes    = testNodes(1)
		resolver = newMapResolver()
		c        = NewClient(Config{
			Resolver:        resolver,
			Logger:          testlog.Logger(t, log.LvlTrace),
			RecheckInterval: 20 * time.Minute,
			RateLimit:       500,
		})
	)
	c.clock = clock
	tree1, url := makeTestTree("n", nil, nil)
	tree2, _ := makeTestTree("n", nodes, nil)
	resolver.add(tree1.ToTXT("n"))

	// Start the iterator.
	node := make(chan *qnode.Node, 1)
	it, err := c.NewIterator(url)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		it.Next()
		node <- it.Node()
	}()

	// Wait for the client to get stuck in waitForRootUpdates.
	clock.WaitForTimers(1)

	// Now update the root.
	resolver.add(tree2.ToTXT("n"))

	// Wait for it to pick up the root change.
	clock.Run(c.cfg.RecheckInterval)
	select {
	case n := <-node:
		if n.ID() != nodes[0].ID() {
			t.Fatalf("wrong node returned")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("it.Next() did not unblock within 5s of real time")
	}
}

// updateSomeNodes changes the endpoint of some of the given nodes.
func updateSomeNodes(nodes []*qnode.Node) {
	for i, n := range nodes[:len(nodes)/2] {
		nodes[i] = qnode.NewUnsigned(n.ID(), net.IP{127, 0, 0, 1}, n.TCP()+1, n.UDP()+1)
	}
}

// This test verifies that randomIterator re-checks the root of the tree to catch
// updates to links.
func TestIteratorLinkUpdates(t *testing.T) {
	var (
		clock    = new(mclock.Simulated)
		nodes    = testNodes(30)
		resolver = newMapResolver()
		c        = NewClient(Config{
			Resolver:        resolver,
			Logger:          testlog.Logger(t, log.LvlTrace),
			RecheckInterval: 20 * time.Minute,
			RateLimit:       500,
		})
	)
	c.clock = clock
	tree3, url3 := makeTestTree("t3", nodes[20:30], nil)
	tree2, url2 := makeTestTree("t2", nodes[10:20], nil)
	tree1, url1 := makeTestTree("t1", nodes[0:10], []string{url2})
	resolver.add(tree1.ToTXT("t1"))
	resolver.add(tree2.ToTXT("t2"))
	resolver.add(tree3.ToTXT("t3"))

	it, err := c.NewIterator(url1)
	if err != nil {
		t.Fatal(err)
	}

	// Sync tree1 using RandomNode.
	checkIterator(t, it, nodes[:20])

	// Add link to tree3, remove link to tree2.
	tree1, _ = makeTestTree("t1", nodes[:10], []string{url3})
	resolver.add(tree1.ToTXT("t1"))
	t.Log("tree1 updated")

	clock.Run(c.cfg.RecheckInterval + 1*time.Second)

	var wantNodes []*qnode.Node
	wantNodes = append(wantNodes, tree1.Nodes()...)
	wantNodes = append(wantNodes, tree3.Nodes()...)
	checkIterator(t, it, wantNodes)

	// Check that linked trees are GCed when they're no longer referenced.
	knownTrees := it.(*randomIterator).trees
	if len(knownTrees) != 2 {
		t.Errorf("client knows %d trees, want 2", len(knownTrees))
	}
}

func checkIterator(t *testing.T, it qnode.Iterator, wantNodes []*qnode.Node) {
	t.Helper()

	var (
		want     = make(map[qnode.ID]*qnode.Node)
		maxCalls = len(wantNodes) * 3
		calls    = 0
	)
	for _, n := range wantNodes {
		want[n.ID()] = n
	}
	for ; len(want) > 0 && calls < maxCalls; calls++ {
		if !it.Next() {
			t.Fatalf("Next returned false (call %d)", calls)
		}
		n := it.Node()
		delete(want, n.ID())
	}
	t.Logf("checkIterator called Next %d times to find %d nodes", calls, len(wantNodes))
	for _, n := range want {
		t.Errorf("iterator didn't discover node %v", n.ID())
	}
}

func makeTestTree(domain string, nodes []*qnode.Node, links []string) (*Tree, string) {
	tree, err := MakeTree(1, nodes, links)
	if err != nil {
		panic(err)
	}
	url, err := tree.Sign(signingKeyForTesting, domain)
	if err != nil {
		panic(err)
	}
	return tree, url
}

// testNodes creates n nodes for testing. A tree lists nodes by ID and endpoint, the
// nodes need no keys.
func testNodes(n int) []*qnode.Node {
	nodes := make([]*qnode.Node, n)
	for i := range nodes {
		var id qnode.ID
		copy(id[:], crypto.Keccak256([]byte{byte(i), byte(i >> 8)}))
		ip := net.IP{10, 1, byte(i >> 8), byte(i)}
		nodes[i] = qnode.NewUnsigned(id, ip, 30303, 30000+i)
	}
	return nodes
}

type mapResolver map[string]string

func newMapResolver(maps ...map[string]string) mapResolver {
	mr := make(mapResolver, len(maps))
	for _, m := range maps {
		mr.add(m)
	}
	return mr
}

func (mr mapResolver) add(m map[string]string) {
	maps.Copy(mr, m)
}

func (mr mapResolver) LookupTXT(ctx context.Context, name string) ([]string, error) {
	if record, ok := mr[name]; ok {
		return []string{record}, nil
	}
	return nil, errors.New("not found")
}
