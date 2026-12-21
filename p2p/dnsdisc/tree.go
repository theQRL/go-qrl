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
	"encoding/base32"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"slices"
	"strings"

	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"golang.org/x/crypto/sha3"
)

// Tree is a merkle tree of nodes.
//
// The tree is signed with a Falcon-1024 key. The public key is an entry of the signed
// tree, and the URL of the tree contains the hash of that entry. The leaves of the tree
// are node URLs: the record of a node is too large for a DNS TXT record, so a node is
// listed with its ID and endpoint.
type Tree struct {
	root    *rootEntry
	key     *keyEntry // public key of the signature, nil if the tree is not signed
	entries map[string]entry
}

// Sign signs the tree with the given private key and sets the sequence number.
func (t *Tree) Sign(key *nodekey.PrivateKey, domain string) (url string, err error) {
	root := *t.root
	sig, err := key.Sign(rootSigDomain, root.sigText())
	if err != nil {
		return "", err
	}
	root.sig = sig
	t.root = &root
	t.key = &keyEntry{key.Public()}
	link := newLinkEntry(domain, key.Public())
	return link.String(), nil
}

// SetSignature verifies the given signature and assigns it as the tree's current
// signature if valid.
func (t *Tree) SetSignature(pubkey *nodekey.PublicKey, signature string) error {
	sig, err := b64format.DecodeString(signature)
	if err != nil || len(sig) == 0 || len(sig) > nodekey.MaxSignatureSize {
		return errInvalidSig
	}
	root := *t.root
	root.sig = sig
	if !root.verifySignature(pubkey) {
		return errInvalidSig
	}
	t.root = &root
	t.key = &keyEntry{pubkey}
	return nil
}

// URL returns the URL of a tree which is published at the given domain and signed
// with the given key.
func URL(domain string, pubkey *nodekey.PublicKey) string {
	return newLinkEntry(domain, pubkey).String()
}

// PublicKey returns the key the tree is signed with. It is nil if the tree is not signed.
func (t *Tree) PublicKey() *nodekey.PublicKey {
	if t.key == nil {
		return nil
	}
	return t.key.pubkey
}

// Seq returns the sequence number of the tree.
func (t *Tree) Seq() uint {
	return t.root.seq
}

// Signature returns the signature of the tree.
func (t *Tree) Signature() string {
	return b64format.EncodeToString(t.root.sig)
}

// ToTXT returns all DNS TXT records required for the tree.
func (t *Tree) ToTXT(domain string) map[string]string {
	records := map[string]string{domain: t.root.String()}
	add := func(e entry) {
		records[entryName(subdomain(e), domain)] = e.String()
	}
	for _, e := range t.entries {
		add(e)
	}
	if t.key != nil {
		add(t.key)
	}
	return records
}

// Links returns all links contained in the tree.
func (t *Tree) Links() []string {
	var links []string
	for _, e := range t.entries {
		if le, ok := e.(*linkEntry); ok {
			links = append(links, le.String())
		}
	}
	return links
}

// Nodes returns all nodes contained in the tree.
func (t *Tree) Nodes() []*qnode.Node {
	var nodes []*qnode.Node
	for _, e := range t.entries {
		if ee, ok := e.(*nodeEntry); ok {
			nodes = append(nodes, ee.node)
		}
	}
	return nodes
}

/*
The entries of the tree are addressed by their hash, which is 64 bytes and takes 103
characters in base32. A label of a DNS name holds at most 63 characters, so the name of
an entry consists of two labels below the domain of the tree, see entryName.

The root entry and the key entry are larger than a DNS response over UDP can be, and
resolvers fetch them over TCP. A root entry is about 1950 characters, a key entry is
about 2400.

The other entries are kept small. A DNS response with one of them fits into 512 bytes,
the size which every resolver handles over UDP. The response is a fixed overhead of
about 45 bytes, the name, which is the 104 characters of the hash, a dot and the domain
name of the tree, and the entry itself. A branch entry with three children has 326
characters, which fits for a domain name of up to 36 characters. A node entry has at
most 200 characters.
*/
const (
	hashSize     = 64                   // size of the hash of an entry
	hashStrSize  = (hashSize*8 + 4) / 5 // size of the hash in base32
	hashLabelLen = 52                   // size of the first label of an entry's name
	maxChildren  = 3
)

// MakeTree creates a tree containing the given nodes and links.
func MakeTree(seq uint, nodes []*qnode.Node, links []string) (*Tree, error) {
	// Sort nodes by ID and ensure all of them have an endpoint. The tree lists a
	// node with its ID and endpoint, also when the node is given with its record.
	records := make([]*qnode.Node, len(nodes))

	copy(records, nodes)
	sortByID(records)
	qnrEntries := make([]entry, len(records))
	for i, n := range records {
		if n.Incomplete() {
			return nil, fmt.Errorf("can't add node %v: no IP address", n.ID())
		}
		if n.TCP() == 0 && n.UDP() == 0 {
			return nil, fmt.Errorf("can't add node %v: no port", n.ID())
		}
		e := &nodeEntry{qnode.NewUnsigned(n.ID(), n.IP(), n.TCP(), n.UDP())}
		// Check that the entry can be read back.
		if _, err := parseNode(e.String()); err != nil {
			return nil, fmt.Errorf("can't add node %v: %v", n.ID(), err)
		}
		qnrEntries[i] = e
	}
	linkEntries := make([]entry, len(links))
	for i, l := range links {
		le, err := parseLink(l)
		if err != nil {
			return nil, err
		}
		linkEntries[i] = le
	}

	// Create intermediate nodes.
	t := &Tree{entries: make(map[string]entry)}
	eroot := t.build(qnrEntries)
	t.entries[subdomain(eroot)] = eroot
	lroot := t.build(linkEntries)
	t.entries[subdomain(lroot)] = lroot
	t.root = &rootEntry{seq: seq, eroot: subdomain(eroot), lroot: subdomain(lroot)}
	return t, nil
}

func (t *Tree) build(entries []entry) entry {
	if len(entries) == 1 {
		return entries[0]
	}
	if len(entries) <= maxChildren {
		hashes := make([]string, len(entries))
		for i, e := range entries {
			hashes[i] = subdomain(e)
			t.entries[hashes[i]] = e
		}
		return &branchEntry{hashes}
	}
	var subtrees []entry
	for len(entries) > 0 {
		n := min(len(entries), maxChildren)
		sub := t.build(entries[:n])
		entries = entries[n:]
		subtrees = append(subtrees, sub)
		t.entries[subdomain(sub)] = sub
	}
	return t.build(subtrees)
}

func sortByID(nodes []*qnode.Node) []*qnode.Node {
	slices.SortFunc(nodes, func(a, b *qnode.Node) int {
		return bytes.Compare(a.ID().Bytes(), b.ID().Bytes())
	})
	return nodes
}

// Entry Types

type entry interface {
	fmt.Stringer
}

type (
	rootEntry struct {
		eroot string
		lroot string
		seq   uint
		sig   []byte
	}
	branchEntry struct {
		children []string
	}
	nodeEntry struct {
		node *qnode.Node // has ID and endpoint, no record
	}
	linkEntry struct {
		str     string
		domain  string
		keyHash string // hash of the key entry of the tree
	}
	keyEntry struct {
		pubkey *nodekey.PublicKey
	}
)

// Entry Encoding

var (
	b32format = base32.StdEncoding.WithPadding(base32.NoPadding)
	b64format = base64.RawURLEncoding
)

const (
	rootPrefix   = "qnrtree-root:v2"
	linkPrefix   = "qnrtree://"
	branchPrefix = "qnrtree-branch:"
	keyPrefix    = "qnrtree-key:"
	nodePrefix   = "qnode://"

	// rootSigDomain is the domain of the signature of the root entry.
	rootSigDomain = "QRL node list root v2"
)

// subdomain returns the hash of an entry, by which other entries refer to it and from
// which its DNS name is made. The hash has 512 bits, which gives 256 bits of security
// against two entries with the same hash.
func subdomain(e entry) string {
	h := sha3.NewLegacyKeccak512()
	io.WriteString(h, e.String())
	return b32format.EncodeToString(h.Sum(nil))
}

// entryName returns the DNS name of the entry with the given hash in the tree at
// domain. The hash is longer than a label of a DNS name can be, and is split into two
// labels.
func entryName(hash, domain string) string {
	name := hash
	if len(hash) > hashLabelLen {
		name = hash[:hashLabelLen] + "." + hash[hashLabelLen:]
	}
	if domain != "" {
		name = name + "." + domain
	}
	return name
}

func (e *rootEntry) String() string {
	return fmt.Sprintf(rootPrefix+" e=%s l=%s seq=%d sig=%s", e.eroot, e.lroot, e.seq, b64format.EncodeToString(e.sig))
}

// sigText returns the part of the root entry which is signed.
func (e *rootEntry) sigText() []byte {
	return fmt.Appendf(nil, rootPrefix+" e=%s l=%s seq=%d", e.eroot, e.lroot, e.seq)
}

func (e *rootEntry) verifySignature(pubkey *nodekey.PublicKey) bool {
	return pubkey.Verify(rootSigDomain, e.sigText(), e.sig)
}

func (e *branchEntry) String() string {
	return branchPrefix + strings.Join(e.children, ",")
}

func (e *nodeEntry) String() string {
	return e.node.URL()
}

func (e *linkEntry) String() string {
	return linkPrefix + e.str
}

func (e *keyEntry) String() string {
	return keyPrefix + b64format.EncodeToString(e.pubkey.Bytes())
}

func newLinkEntry(domain string, pubkey *nodekey.PublicKey) *linkEntry {
	keyHash := subdomain(&keyEntry{pubkey})
	str := keyHash + "@" + domain
	return &linkEntry{str, domain, keyHash}
}

// Entry Parsing

func parseEntry(e string) (entry, error) {
	switch {
	case strings.HasPrefix(e, linkPrefix):
		return parseLinkEntry(e)
	case strings.HasPrefix(e, branchPrefix):
		return parseBranch(e)
	case strings.HasPrefix(e, nodePrefix):
		return parseNode(e)
	case strings.HasPrefix(e, keyPrefix):
		return parseKey(e)
	default:
		return nil, errUnknownEntry
	}
}

func parseRoot(e string) (rootEntry, error) {
	var eroot, lroot, sig string
	var seq uint
	if _, err := fmt.Sscanf(e, rootPrefix+" e=%s l=%s seq=%d sig=%s", &eroot, &lroot, &seq, &sig); err != nil {
		return rootEntry{}, entryError{"root", errSyntax}
	}
	if !isValidHash(eroot) || !isValidHash(lroot) {
		return rootEntry{}, entryError{"root", errInvalidChild}
	}
	sigb, err := b64format.DecodeString(sig)
	if err != nil || len(sigb) == 0 || len(sigb) > nodekey.MaxSignatureSize {
		return rootEntry{}, entryError{"root", errInvalidSig}
	}
	return rootEntry{eroot, lroot, seq, sigb}, nil
}

func parseLinkEntry(e string) (entry, error) {
	le, err := parseLink(e)
	if err != nil {
		return nil, err
	}
	return le, nil
}

func parseLink(e string) (*linkEntry, error) {
	if !strings.HasPrefix(e, linkPrefix) {
		return nil, errors.New("wrong/missing scheme 'qnrtree' in URL")
	}
	e = e[len(linkPrefix):]

	keyHash, domain, found := strings.Cut(e, "@")
	if !found {
		return nil, entryError{"link", errNoPubkey}
	}
	if !isValidHash(keyHash) {
		return nil, entryError{"link", errBadPubkey}
	}
	return &linkEntry{e, domain, keyHash}, nil
}

func parseBranch(e string) (entry, error) {
	e = e[len(branchPrefix):]
	if e == "" {
		return &branchEntry{}, nil // empty entry is OK
	}
	hashes := make([]string, 0, strings.Count(e, ","))
	for c := range strings.SplitSeq(e, ",") {
		if !isValidHash(c) {
			return nil, entryError{"branch", errInvalidChild}
		}
		hashes = append(hashes, c)
	}
	return &branchEntry{hashes}, nil
}

// parseNode parses a node entry, which is the URL of the node. The URL has the ID of
// the node and its endpoint, and it is in the form which Node.URL returns.
func parseNode(e string) (entry, error) {
	// The host must be an IP address. A host name would be looked up.
	u, err := url.Parse(e)
	if err != nil || net.ParseIP(u.Hostname()) == nil {
		return nil, entryError{"node", errInvalidNode}
	}
	n, err := qnode.ParseURL(e)
	if err != nil {
		return nil, entryError{"node", err}
	}
	if n.URL() != e {
		return nil, entryError{"node", errInvalidNode}
	}
	return &nodeEntry{n}, nil
}

func parseKey(e string) (entry, error) {
	enc, err := b64format.DecodeString(e[len(keyPrefix):])
	if err != nil {
		return nil, entryError{"key", errBadPubkey}
	}
	pubkey, err := nodekey.ParsePublicKey(enc)
	if err != nil {
		return nil, entryError{"key", errBadPubkey}
	}
	return &keyEntry{pubkey}, nil
}

// isValidHash checks that s is the base32 encoding of a hash.
func isValidHash(s string) bool {
	if len(s) != hashStrSize {
		return false
	}
	h, err := b32format.DecodeString(s)
	return err == nil && len(h) == hashSize
}

// URL encoding

// ParseURL parses a qnrtree:// URL and returns its components. The URL has the domain
// of the tree and the hash of the tree's key entry, see URL.
func ParseURL(url string) (domain string, keyHash string, err error) {
	le, err := parseLink(url)
	if err != nil {
		return "", "", err
	}
	return le.domain, le.keyHash, nil
}
