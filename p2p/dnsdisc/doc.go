// Copyright 2017 The go-ethereum Authors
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

// Package dnsdisc implements node discovery via DNS.
//
// A node list is a merkle tree of entries in DNS TXT records, which is derived from
// EIP-1459. The tree is published at a domain name and has a URL of the form
//
//	qnrtree://<key hash>@<domain>
//
// These are the entries of a tree. All entries but the root are stored at a subdomain
// which is the hash of their text. The hash is Keccak-512, in base32 without padding.
// It has 103 characters, more than a label of a DNS name can hold, so the subdomain has
// two labels: the first 52 characters of the hash, a dot, and the other 51.
//
//   - The root entry is stored at the domain itself. It contains the hashes of the node
//     subtree and the link subtree, a sequence number, and the signature of the tree:
//     "qnrtree-root:v2 e=<hash> l=<hash> seq=<number> sig=<signature>". The signature is
//     made with a Falcon-1024 key over the text before " sig=", and is in base64.
//   - The key entry contains the public key of the signature in base64:
//     "qnrtree-key:<public key>". The hash in the URL of the tree is the hash of this
//     entry, so the URL tells the key of the tree without containing it.
//   - A branch entry contains the hashes of up to three other entries:
//     "qnrtree-branch:<hash>,<hash>,...".
//   - A node entry is the URL of a node, "qnode://<node ID>@<IP>:<port>". It has the ID
//     and the endpoint of the node, and not its record: the record with the keys of
//     the node is larger than DNS providers accept in a TXT record. Whoever connects to
//     the node receives its key and checks it against the ID.
//   - A link entry is the URL of another tree.
package dnsdisc
