// Copyright 2026 The go-ethereum Authors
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
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/dnsdisc"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
)

// txtResolver serves the TXT records of a tree.
type txtResolver map[string]string

func (r txtResolver) LookupTXT(ctx context.Context, name string) ([]string, error) {
	if txt, ok := r[name]; ok {
		return []string{txt}, nil
	}
	return nil, &net.DNSError{Err: "no such host", Name: name, IsNotFound: true}
}

// This test signs a tree definition, exports its TXT records, and reads the tree back
// from them the way a node does.
func TestDNSSignAndExport(t *testing.T) {
	var (
		tmp     = t.TempDir()
		dir     = filepath.Join(tmp, "nodes.example.org")
		keyfile = filepath.Join(tmp, "key")
		txtfile = filepath.Join(tmp, "txt.json")
		nodes   = make(nodeSet)
	)
	// One node is given with its record, the others as URLs.
	key, err := nodekey.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	nodes.add(
		signedNode(t, key, net.IP{203, 0, 113, 9}, 30303, 30301),
		qnode.MustParseURL("qnode://0b6ff6e18624607120773c6548d2901271e1b8d01b365325589c6b2716c016f00b6ff6e18624607120773c6548d2901271e1b8d01b365325589c6b2716c016f0@203.0.113.1:30303"),
		qnode.MustParseURL("qnode://8eb5c8f132cd5d4d1ff1cb61a4033112c854c9094af803343d6db07eb9da70d28eb5c8f132cd5d4d1ff1cb61a4033112c854c9094af803343d6db07eb9da70d2@203.0.113.2:30303?discport=30301"),
		qnode.MustParseURL("qnode://ae26b01ca59d0d1936c5e664ace5c143475f3052c7638784359c1db9f9f54b5aae26b01ca59d0d1936c5e664ace5c143475f3052c7638784359c1db9f9f54b5a@[2001:db8::3]:30303"),
	)
	if err := os.Mkdir(dir, 0755); err != nil {
		t.Fatal(err)
	}
	_, nodesFile := treeDefinitionFiles(dir)
	writeNodesJSON(nodesFile, nodes)

	signingKey, err := nodekey.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if err := nodekey.SaveKey(keyfile, signingKey); err != nil {
		t.Fatal(err)
	}

	// The tree can't be exported before it is signed.
	err = app.Run([]string{"devp2p", "dns", "to-txt", dir, txtfile})
	if err == nil || !strings.Contains(err.Error(), "missing 'url' field") {
		t.Fatalf("export of unsigned tree: got error %v", err)
	}

	if err := app.Run([]string{"devp2p", "dns", "sign", dir, keyfile}); err != nil {
		t.Fatalf("sign failed: %v", err)
	}
	var (
		metaFile, _ = treeDefinitionFiles(dir)
		meta        dnsMetaJSON
		url         = dnsdisc.URL("nodes.example.org", signingKey.Public())
	)
	if err := common.LoadJSON(metaFile, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.URL != url {
		t.Fatalf("wrong URL %q in definition, want %q", meta.URL, url)
	}
	if meta.Seq != 1 || meta.Sig == "" {
		t.Fatalf("definition has seq %d and signature %q", meta.Seq, meta.Sig)
	}
	if want := base64.RawURLEncoding.EncodeToString(signingKey.Public().Bytes()); meta.PublicKey != want {
		t.Fatalf("wrong public key in definition")
	}

	if err := app.Run([]string{"devp2p", "dns", "to-txt", dir, txtfile}); err != nil {
		t.Fatalf("to-txt failed: %v", err)
	}
	var txt txtResolver
	if err := common.LoadJSON(txtfile, &txt); err != nil {
		t.Fatal(err)
	}
	// The root, the key, the empty link subtree, two branches, and four nodes: a
	// branch has up to three children.
	if len(txt) != 9 {
		t.Fatalf("tree has %d TXT records, want 9", len(txt))
	}

	// A client which knows the URL reads the same nodes.
	client := dnsdisc.NewClient(dnsdisc.Config{Resolver: txt, RateLimit: 1000})
	tree, err := client.SyncTree(url)
	if err != nil {
		t.Fatalf("can't read the exported tree: %v", err)
	}
	var got, want []string
	for _, n := range tree.Nodes() {
		got = append(got, n.String())
	}
	for _, n := range nodes.nodes() {
		want = append(want, n.URL())
	}
	// The tree returns its nodes in no particular order.
	slices.Sort(got)
	slices.Sort(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("wrong nodes in exported tree:\n got %v\nwant %v", got, want)
	}

	// The export checks the key and the signature in the definition.
	corrupt := func(change func(*dnsMetaJSON), wantErr string) {
		t.Helper()
		m := meta
		change(&m)
		enc, _ := json.Marshal(&m)
		if err := os.WriteFile(metaFile, enc, 0644); err != nil {
			t.Fatal(err)
		}
		err := app.Run([]string{"devp2p", "dns", "to-txt", dir, txtfile})
		if err == nil || !strings.Contains(err.Error(), wantErr) {
			t.Fatalf("got error %v, want %q", err, wantErr)
		}
	}
	otherKey := base64.RawURLEncoding.EncodeToString(key.Public().Bytes())
	corrupt(func(m *dnsMetaJSON) { m.PublicKey = "" }, "missing 'publicKey' field")
	corrupt(func(m *dnsMetaJSON) { m.PublicKey = "AAAA" }, "invalid 'publicKey' field")
	corrupt(func(m *dnsMetaJSON) { m.PublicKey = otherKey }, "'publicKey' field is not the key of the 'url' field")
	corrupt(func(m *dnsMetaJSON) { m.Seq++ }, "invalid signature on tree")
	corrupt(func(m *dnsMetaJSON) { m.Sig = "" }, "missing signature")
}

// signedNode creates a node with a signed record.
func signedNode(t *testing.T, key *nodekey.PrivateKey, ip net.IP, tcp, udp int) *qnode.Node {
	var r qnr.Record
	r.Set(qnr.IP(ip))
	r.Set(qnr.TCP(tcp))
	r.Set(qnr.UDP(udp))
	if err := qnode.Sign(&r, key); err != nil {
		t.Fatal(err)
	}
	n, err := qnode.New(qnode.ValidSchemes, &r)
	if err != nil {
		t.Fatal(err)
	}
	return n
}
