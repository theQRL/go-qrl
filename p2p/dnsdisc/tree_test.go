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
	"bytes"
	"net"
	"reflect"
	"strings"
	"testing"

	"github.com/davecgh/go-spew/spew"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
)

// testHash returns the hash of an entry with the given text.
func testHash(text string) string {
	return subdomain(&testEntry{text})
}

func TestParseRoot(t *testing.T) {
	var (
		hash1  = testHash("1")
		hash2  = testHash("2")
		sig    = bytes.Repeat([]byte{0xdc, 0x59, 0x97}, 423)
		sigstr = b64format.EncodeToString(sig)
		long   = b64format.EncodeToString(make([]byte, nodekey.MaxSignatureSize+1))
		max    = b64format.EncodeToString(make([]byte, nodekey.MaxSignatureSize))
	)
	if len(hash1) != 103 {
		t.Fatalf("hash has %d characters, want 103", len(hash1))
	}
	tests := []struct {
		input string
		e     rootEntry
		err   error
	}{
		{
			input: "qnrtree-root:v2 e=" + hash1 + " seq=3 sig=" + sigstr,
			err:   entryError{"root", errSyntax},
		},
		{
			// The root of a tree in the format with secp256k1 signatures.
			input: "qnrtree-root:v1 e=QFT4PBCRX4XQCV3VUYJ6BTCEPU l=JGUFMSAGI7KZYB3P7IZW4S5Y3A seq=3 sig=3FmXuVwpa8Y7OstZTx9PIb1mt8FrW7VpDOFv4AaGCsZ2EIHmhraWhe4NxYhQDlw5MjeFXYMbJjsPeKlHzmJREQE",
			err:   entryError{"root", errSyntax},
		},
		{
			// Hashes are not abbreviated.
			input: "qnrtree-root:v2 e=QFT4PBCRX4XQCV3VUYJ6BTCEPU l=" + hash2 + " seq=3 sig=" + sigstr,
			err:   entryError{"root", errInvalidChild},
		},
		{
			input: "qnrtree-root:v2 e=" + hash1 + " l=" + hash2[:51] + " seq=3 sig=" + sigstr,
			err:   entryError{"root", errInvalidChild},
		},
		{
			input: "qnrtree-root:v2 e=" + hash1 + " l=" + hash2 + "A seq=3 sig=" + sigstr,
			err:   entryError{"root", errInvalidChild},
		},
		{
			input: "qnrtree-root:v2 e=" + hash1 + " l=" + hash2 + " seq=3 sig=",
			err:   entryError{"root", errSyntax},
		},
		{
			input: "qnrtree-root:v2 e=" + hash1 + " l=" + hash2 + " seq=3 sig=" + sigstr + "=",
			err:   entryError{"root", errInvalidSig},
		},
		{
			input: "qnrtree-root:v2 e=" + hash1 + " l=" + hash2 + " seq=3 sig=" + long,
			err:   entryError{"root", errInvalidSig},
		},
		{
			input: "qnrtree-root:v2 e=" + hash1 + " l=" + hash2 + " seq=3 sig=" + max,
			e:     rootEntry{eroot: hash1, lroot: hash2, seq: 3, sig: make([]byte, nodekey.MaxSignatureSize)},
		},
		{
			input: "qnrtree-root:v2 e=" + hash1 + " l=" + hash2 + " seq=3 sig=" + sigstr,
			e:     rootEntry{eroot: hash1, lroot: hash2, seq: 3, sig: sig},
		},
	}
	for i, test := range tests {
		e, err := parseRoot(test.input)
		if !reflect.DeepEqual(e, test.e) {
			t.Errorf("test %d: wrong entry %s, want %s", i, spew.Sdump(e), spew.Sdump(test.e))
		}
		if err != test.err {
			t.Errorf("test %d: wrong error %q, want %q", i, err, test.err)
		}
		if err == nil && e.String() != test.input {
			t.Errorf("test %d: entry text %q differs from input", i, e.String())
		}
	}
}

func TestParseEntry(t *testing.T) {
	var (
		hash1 = testHash("1")
		hash2 = testHash("2")
		idstr = "8f257e22a1cbbf8c9aa1d1f7a7c6d6c6f1c2ae0b1a1c5a5d6a8f2a3b4c5d6e7f" +
			"0d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4d5e6f7a8b9c0d1e"
		id      = qnode.HexID(idstr)
		pubkey  = signingKeyForTesting.Public()
		keystr  = b64format.EncodeToString(pubkey.Bytes())
		keyHash = subdomain(&keyEntry{pubkey})
	)
	tests := []struct {
		input string
		e     entry
		err   string
	}{
		// Subtrees:
		{
			input: "qnrtree-branch:1,2",
			err:   "invalid branch entry: invalid child hash",
		},
		{
			input: "qnrtree-branch:" + hash1 + "A",
			err:   "invalid branch entry: invalid child hash",
		},
		{
			// Hashes are not abbreviated.
			input: "qnrtree-branch:AAAAAAAAAAAAAAAAAAAAAAAAAA",
			err:   "invalid branch entry: invalid child hash",
		},
		{
			// A hash of 256 bits.
			input: "qnrtree-branch:" + hash1[:52],
			err:   "invalid branch entry: invalid child hash",
		},
		{
			input: "qnrtree-branch:" + hash1 + "," + strings.ToLower(hash2),
			err:   "invalid branch entry: invalid child hash",
		},
		{
			input: "qnrtree-branch:",
			e:     &branchEntry{},
		},
		{
			input: "qnrtree-branch:" + hash1,
			e:     &branchEntry{[]string{hash1}},
		},
		{
			input: "qnrtree-branch:" + hash1 + "," + hash2,
			e:     &branchEntry{[]string{hash1, hash2}},
		},
		// Links
		{
			input: "qnrtree://" + keyHash + "@nodes.example.org",
			e: &linkEntry{
				str:     keyHash + "@nodes.example.org",
				domain:  "nodes.example.org",
				keyHash: keyHash,
			},
		},
		{
			input: "qnrtree://nodes.example.org",
			err:   "invalid link entry: missing public key",
		},
		{
			// A link with a secp256k1 public key.
			input: "qnrtree://AKPYQIUQIL7PSIACI32J7FGZW56E5FKHEFCCOFHILBIMW3M6LWXS2@nodes.example.org",
			err:   "invalid link entry: invalid public key",
		},
		{
			input: "qnrtree://" + keyHash[:51] + "@nodes.example.org",
			err:   "invalid link entry: invalid public key",
		},
		{
			input: "qnrtree://" + keyHash[:51] + "1@nodes.example.org",
			err:   "invalid link entry: invalid public key",
		},
		// Nodes
		{
			input: "qnode://" + idstr + "@203.0.113.5:30303",
			e:     &nodeEntry{qnode.NewUnsigned(id, net.IP{203, 0, 113, 5}, 30303, 30303)},
		},
		{
			input: "qnode://" + idstr + "@203.0.113.5:30303?discport=30301",
			e:     &nodeEntry{qnode.NewUnsigned(id, net.IP{203, 0, 113, 5}, 30303, 30301)},
		},
		{
			input: "qnode://" + idstr + "@[2001:db8::5]:30303?discport=30301",
			e:     &nodeEntry{qnode.NewUnsigned(id, net.ParseIP("2001:db8::5"), 30303, 30301)},
		},
		{
			input: "qnode://" + idstr + "@203.0.113.5:0?discport=30301",
			e:     &nodeEntry{qnode.NewUnsigned(id, net.IP{203, 0, 113, 5}, 0, 30301)},
		},
		{
			// A host name would have to be looked up.
			input: "qnode://" + idstr + "@nodes.example.org:30303",
			err:   "invalid node entry: invalid node URL",
		},
		{
			input: "qnode://" + idstr,
			err:   "invalid node entry: invalid node URL",
		},
		{
			input: "qnode://" + idstr + "@203.0.113.5",
			err:   "invalid node entry: invalid port",
		},
		{
			input: "qnode://" + idstr + "@203.0.113.5:70000",
			err:   "invalid node entry: invalid port",
		},
		{
			input: "qnode://" + idstr[:126] + "@203.0.113.5:30303",
			err:   "invalid node entry: invalid node ID (wrong length, want 128 hex chars)",
		},
		// Node URLs are accepted in one form only.
		{
			input: "qnode://" + strings.ToUpper(idstr) + "@203.0.113.5:30303",
			err:   "invalid node entry: invalid node URL",
		},
		{
			input: "qnode://" + idstr + "@203.0.113.5:30303?discport=30303",
			err:   "invalid node entry: invalid node URL",
		},
		{
			input: "qnode://" + idstr + "@203.0.113.5:30303?discport=30301&x=1",
			err:   "invalid node entry: invalid node URL",
		},
		{
			input: "qnode://" + idstr + "@203.0.113.5:030303",
			err:   "invalid node entry: invalid node URL",
		},
		{
			input: "qnode://" + idstr + "@203.0.113.5:30303/",
			err:   "invalid node entry: invalid node URL",
		},
		{
			input: "qnode://" + idstr + "@203.0.113.5:30303#x",
			err:   "invalid node entry: invalid node URL",
		},
		{
			// Node records are not entries of the tree.
			input: "qnr:-HW4QES8QIeXTYlDzbfr1WEzE-XKY4f8gJFJzjJL-9D7TC9lJb4Z3JPRRz1lP4pL_N_QpT6rGQjAU9Apnc-C1iMP36OAgmlkgnY0iXNlY3AyNTZrMaED5IdwfMxdmR8W37HqSFdQLjDkIwBd4Q_MjxgZifgKSdM",
			err:   "unknown entry type",
		},
		// Keys
		{
			input: "qnrtree-key:" + keystr,
			e:     &keyEntry{pubkey},
		},
		{
			input: "qnrtree-key:" + keystr[:len(keystr)-4],
			err:   "invalid key entry: invalid public key",
		},
		{
			input: "qnrtree-key:" + keystr + "AAAA",
			err:   "invalid key entry: invalid public key",
		},
		{
			input: "qnrtree-key:" + keystr + "=",
			err:   "invalid key entry: invalid public key",
		},
		{
			input: "qnrtree-key:",
			err:   "invalid key entry: invalid public key",
		},
		// Invalid:
		{input: "", err: "unknown entry type"},
		{input: "foo", err: "unknown entry type"},
		{input: "qnrtree", err: "unknown entry type"},
		{input: "qnrtree-x=", err: "unknown entry type"},
	}
	for i, test := range tests {
		e, err := parseEntry(test.input)
		if test.err != "" {
			if err == nil || err.Error() != test.err {
				t.Errorf("test %d: wrong error %q, want %q", i, err, test.err)
			}
			if e != nil {
				t.Errorf("test %d: entry returned with error: %s", i, spew.Sdump(e))
			}
			continue
		}
		if err != nil {
			t.Errorf("test %d: unexpected error %q", i, err)
			continue
		}
		if !entriesEqual(e, test.e) {
			t.Errorf("test %d: wrong entry %s, want %s", i, spew.Sdump(e), spew.Sdump(test.e))
		}
		if e.String() != test.input {
			t.Errorf("test %d: entry text %q differs from input %q", i, e.String(), test.input)
		}
	}
}

// entriesEqual compares two entries.
func entriesEqual(a, b entry) bool {
	if ka, ok := a.(*keyEntry); ok {
		kb, ok := b.(*keyEntry)
		return ok && ka.pubkey.Equal(kb.pubkey)
	}
	return reflect.DeepEqual(a, b)
}

func TestMakeTree(t *testing.T) {
	nodes := testNodes(50)
	tree, err := MakeTree(2, nodes, nil)
	if err != nil {
		t.Fatal(err)
	}
	txt := tree.ToTXT("")
	if len(txt) < len(nodes)+1 {
		t.Fatal("too few TXT records in output")
	}
	// All nodes are in the tree, as they were given.
	if !reflect.DeepEqual(sortByID(tree.Nodes()), sortByID(nodes)) {
		t.Fatal("wrong nodes in tree")
	}
	// The tree is not signed and has no key entry.
	for name, text := range txt {
		if strings.HasPrefix(text, keyPrefix) {
			t.Fatalf("unsigned tree has key entry at %q", name)
		}
	}

	url, err := tree.Sign(signingKeyForTesting, "example.org")
	if err != nil {
		t.Fatal(err)
	}
	var (
		signed          = tree.ToTXT("example.org")
		keyHash         = subdomain(&keyEntry{signingKeyForTesting.Public()})
		branches, leafs int
	)
	if len(signed) != len(txt)+1 {
		t.Fatalf("signed tree has %d TXT records, want %d", len(signed), len(txt)+1)
	}
	if url != "qnrtree://"+keyHash+"@example.org" {
		t.Fatalf("wrong URL %q", url)
	}
	if _, ok := signed[entryName(keyHash, "example.org")]; !ok {
		t.Fatal("no key entry in signed tree")
	}
	for name, text := range signed {
		if name == "example.org" {
			if !strings.HasPrefix(text, rootPrefix) {
				t.Errorf("wrong entry at the domain of the tree: %q", text)
			}
			// The root entry fits into the TXT record of a DNS provider.
			if len(text) > 2200 {
				t.Errorf("root entry has %d characters", len(text))
			}
			continue
		}
		// The entries are at the name which is made from their hash.
		if want := entryName(testHash(text), "example.org"); name != want {
			t.Errorf("entry %q is at %q, want %q", text, name, want)
		}
		for _, label := range strings.Split(name, ".") {
			if len(label) > 63 {
				t.Errorf("name %q has a label of %d characters", name, len(label))
			}
		}
		e, err := parseEntry(text)
		if err != nil {
			t.Errorf("invalid entry at %q: %v", name, err)
			continue
		}
		switch e := e.(type) {
		case *keyEntry:
			if len(text) > 2500 {
				t.Errorf("key entry has %d characters", len(text))
			}
			continue
		case *branchEntry:
			branches++
			if len(e.children) > maxChildren {
				t.Errorf("branch entry has %d children", len(e.children))
			}
		case *nodeEntry:
			leafs++
		}
		// A DNS response with the entry fits into 512 bytes.
		if len(text) > 330 {
			t.Errorf("entry at %q has %d characters", name, len(text))
		}
	}
	if leafs != len(nodes) || branches < len(nodes)/maxChildren {
		t.Errorf("tree has %d node entries and %d branch entries", leafs, branches)
	}
	if maxChildren != 3 {
		t.Errorf("maxChildren is %d, want 3", maxChildren)
	}
}

// This test checks the DNS name of an entry. The hash of an entry is longer than a
// label of a DNS name can be, so the name has two labels below the domain of the tree.
func TestEntryName(t *testing.T) {
	hash := testHash("1")
	if len(hash) != hashStrSize {
		t.Fatalf("hash has %d characters, want %d", len(hash), hashStrSize)
	}
	name := entryName(hash, "nodes.example.org")
	if want := hash[:52] + "." + hash[52:] + ".nodes.example.org"; name != want {
		t.Errorf("name is %q, want %q", name, want)
	}
	labels := strings.Split(name, ".")
	if len(labels[0]) != 52 || len(labels[1]) != 51 {
		t.Errorf("labels have %d and %d characters, want 52 and 51", len(labels[0]), len(labels[1]))
	}
	if got := strings.Join(labels[:2], ""); got != hash {
		t.Errorf("labels give %q, want the hash %q", got, hash)
	}
	if name := entryName(hash, ""); name != hash[:52]+"."+hash[52:] {
		t.Errorf("name without domain is %q", name)
	}
	// The largest DNS response for a branch entry, see the comment at maxChildren.
	branch := &branchEntry{children: []string{hash, hash, hash}}
	if size := 45 + len(entryName(hash, strings.Repeat("d", 36))) + len(branch.String()); size > 512 {
		t.Errorf("response for a full branch entry has %d bytes", size)
	}
}

// This test checks which nodes a tree accepts. The tree lists a node with its ID and
// endpoint, whether the node is given with its record or not.
func TestMakeTreeNodes(t *testing.T) {
	key, err := nodekey.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	id := qnode.PubkeyToID(key.Public())
	signed := func(entries ...qnr.Entry) *qnode.Node {
		r := new(qnr.Record)
		for _, e := range entries {
			r.Set(e)
		}
		if err := qnode.Sign(r, key); err != nil {
			t.Fatal(err)
		}
		n, err := qnode.New(qnode.ValidSchemes, r)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	ip := net.IP{203, 0, 113, 5}

	tests := []struct {
		name    string
		node    *qnode.Node
		want    string // the node entry
		wantErr string
	}{
		{
			name: "node with record",
			node: signed(qnr.IP(ip), qnr.TCP(30303), qnr.UDP(30301), qnr.WithEntry("qrl", uint64(5))),
			want: "qnode://" + id.String() + "@203.0.113.5:30303?discport=30301",
		},
		{
			name: "node without record",
			node: qnode.NewUnsigned(id, ip, 30303, 30301),
			want: "qnode://" + id.String() + "@203.0.113.5:30303?discport=30301",
		},
		{
			name: "node with IPv6 address",
			node: signed(qnr.IPv6(net.ParseIP("2001:db8::5")), qnr.TCP(30303), qnr.UDP(30303)),
			want: "qnode://" + id.String() + "@[2001:db8::5]:30303",
		},
		{
			name: "UDP port only",
			node: signed(qnr.IP(ip), qnr.UDP(30301)),
			want: "qnode://" + id.String() + "@203.0.113.5:0?discport=30301",
		},
		{
			// A port which is out of range is not a port of the node.
			name: "TCP port and UDP port out of range",
			node: signed(qnr.IP(ip), qnr.TCP(30303), qnr.WithEntry("udp", uint32(70000))),
			want: "qnode://" + id.String() + "@203.0.113.5:30303?discport=0",
		},
		{
			name:    "port out of range",
			node:    signed(qnr.IP(ip), qnr.WithEntry("udp", uint32(70000))),
			wantErr: "no port",
		},
		{
			name:    "no IP address",
			node:    signed(qnr.TCP(30303), qnr.UDP(30301)),
			wantErr: "no IP address",
		},
		{
			name:    "no endpoint",
			node:    qnode.NewUnsigned(id, nil, 0, 0),
			wantErr: "no IP address",
		},
		{
			name:    "no port",
			node:    qnode.NewUnsigned(id, ip, 0, 0),
			wantErr: "no port",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			tree, err := MakeTree(1, []*qnode.Node{test.node}, nil)
			if test.wantErr != "" {
				if err == nil || !strings.HasSuffix(err.Error(), test.wantErr) {
					t.Fatalf("wrong error %q, want %q", err, test.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			nodes := tree.Nodes()
			if len(nodes) != 1 {
				t.Fatalf("tree has %d nodes", len(nodes))
			}
			if nodes[0].HasRecord() {
				t.Error("node in tree has a record")
			}
			if got := tree.entries[tree.root.eroot].String(); got != test.want {
				t.Errorf("wrong node entry %q, want %q", got, test.want)
			}
			// The entry is read back as the same node.
			e, err := parseEntry(test.want)
			if err != nil {
				t.Fatalf("entry is not valid: %v", err)
			}
			if !reflect.DeepEqual(e, &nodeEntry{nodes[0]}) {
				t.Errorf("entry is read back as %s", spew.Sdump(e))
			}
		})
	}
}

func TestTreeSignature(t *testing.T) {
	nodes := testNodes(5)
	tree, err := MakeTree(4, nodes, nil)
	if err != nil {
		t.Fatal(err)
	}
	url, err := tree.Sign(signingKeyForTesting, "example.org")
	if err != nil {
		t.Fatal(err)
	}
	pubkey := signingKeyForTesting.Public()
	if want := URL("example.org", pubkey); url != want {
		t.Fatalf("Sign returned URL %q, want %q", url, want)
	}
	domain, keyHash, err := ParseURL(url)
	if err != nil {
		t.Fatal(err)
	}
	if domain != "example.org" || keyHash != subdomain(&keyEntry{pubkey}) {
		t.Fatalf("wrong parts of URL: %q, %q", domain, keyHash)
	}
	if _, _, err := ParseURL("qnrtree://example.org"); err == nil {
		t.Fatal("URL without key hash is accepted")
	}

	// The signature can be set on a tree with the same content.
	same, _ := MakeTree(4, nodes, nil)
	if err := same.SetSignature(pubkey, tree.Signature()); err != nil {
		t.Fatalf("signature not accepted: %v", err)
	}
	if !reflect.DeepEqual(same.ToTXT("example.org"), tree.ToTXT("example.org")) {
		t.Fatal("tree with signature set differs from signed tree")
	}

	// It is not accepted for another key, another sequence number, or other nodes.
	if err := same.SetSignature(otherKeyForTesting.Public(), tree.Signature()); err != errInvalidSig {
		t.Errorf("signature set with another key: %v", err)
	}
	otherSeq, _ := MakeTree(5, nodes, nil)
	if err := otherSeq.SetSignature(pubkey, tree.Signature()); err != errInvalidSig {
		t.Errorf("signature set on tree with another seq: %v", err)
	}
	otherNodes, _ := MakeTree(4, nodes[:4], nil)
	if err := otherNodes.SetSignature(pubkey, tree.Signature()); err != errInvalidSig {
		t.Errorf("signature set on tree with other nodes: %v", err)
	}
	otherLinks, _ := MakeTree(4, nodes, []string{URL("other.example.org", pubkey)})
	if err := otherLinks.SetSignature(pubkey, tree.Signature()); err != errInvalidSig {
		t.Errorf("signature set on tree with other links: %v", err)
	}
	for _, sig := range []string{"", "AAAA", tree.Signature() + "=", b64format.EncodeToString(make([]byte, nodekey.MaxSignatureSize+1))} {
		if err := same.SetSignature(pubkey, sig); err != errInvalidSig {
			t.Errorf("signature %.10q: got error %v", sig, err)
		}
	}
	// The signature of a node record is not the signature of a tree, whatever
	// is signed: the signatures are made for different purposes.
	sig, err := signingKeyForTesting.Sign("QRL node record v1", tree.root.sigText())
	if err != nil {
		t.Fatal(err)
	}
	if err := same.SetSignature(pubkey, b64format.EncodeToString(sig)); err != errInvalidSig {
		t.Errorf("signature for another purpose: %v", err)
	}
}
