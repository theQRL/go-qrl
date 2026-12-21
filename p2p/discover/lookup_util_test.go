// Copyright 2018 The go-ethereum Authors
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

package discover

import (
	"fmt"
	"net"
	"slices"
	"sync"
	"testing"

	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
)

// checkLookupResults verifies that the results of a lookup are the closest nodes to
// the testnet's target.
func checkLookupResults(t *testing.T, tn *preminedTestnet, results []*qnode.Node) {
	t.Helper()
	t.Logf("results:")
	for _, e := range results {
		t.Logf("  ld=%d, %x", qnode.LogDist(tn.target, e.ID()), e.ID().Bytes())
	}
	if hasDuplicates(wrapNodes(results)) {
		t.Errorf("result set contains duplicate entries")
	}
	if !sortedByDistanceTo(tn.target, wrapNodes(results)) {
		t.Errorf("result set not sorted by distance to target")
	}
	wantNodes := tn.closest(len(results))
	if err := checkNodesEqual(results, wantNodes); err != nil {
		t.Error(err)
	}
}

// This is the test network for the Lookup test.
// The nodes were obtained by running lookupTestnet.mine with a random NodeID as target.
var lookupTestnet = &preminedTestnet{
	target: qnode.HexID("5d485bdcbe9bc89314a10ae9231e429d33853e3a8fa2af39f5f827370a2e4185"),
	dists: [257][]*nodekey.PrivateKey{
		251: {
			hexSeedKey("bc69a72bf48b409a529252687f61cd866be60fb684c2e204f03331dddcbd2717af769556406e5201ac6d5bd4293b8152"),
			hexSeedKey("3239c7cb3811d12a81812439e32b0a33a27cd97a3b87051d15af565d4128a003d2c6e0346fabbfb676d49bcd668631fb"),
			hexSeedKey("3dfaba59a302856ef7199fe703684abc17f41465350938549c4769c2d0e846292d628049e96ded1f256dc70a97a8e627"),
			hexSeedKey("5d5f84531e562af175cc651f1fd169a2ba0ee99d699f17016741d17223a89923040fa4afdf129117dcb7b232f12814f7"),
			hexSeedKey("51e0f2308d10e48750f131c4ce6ea45604090c754e51936ae477869b338b7c23242fe52d50b11ae4d48637f14a1ca2a4"),
		},
		252: {
			hexSeedKey("51393adabf95c65147b5d56d5d7dd1495d23816dc658f55540e01f1a27c26c92316263226da4ea54b4a76e6ec0b7f415"),
			hexSeedKey("d6a2fa7c8596b5cc3a8292fdd79db336a16c0082f58396f74170371ad328f3f40bdfde9f7b399e9cf10a1cca0dc6a836"),
			hexSeedKey("cc88a3a3c2d1f62e1340296ae43958689ad4d98a11fb4f595bd2a1b495f3a874a8869cff6ea52bc7366371b6d4ca237e"),
		},
		253: {
			hexSeedKey("704e2498799a2d8c5065cc2a2ce2d03f773e1976537d6a83ad9efdbe2a4012c09b7f6da710cc0d7e3702a37a0a376e4f"),
			hexSeedKey("90d87d8685ffdc39e8abcf128228d96b9d6a1759d60b23340670f5680e39002e8545afdcbbcca17ca58536a9dde3dcb8"),
			hexSeedKey("9c73984843b8b53daa1b15d78442fcbaa029e343d6e21bc25e0beed5fea4346dd325085ef31b2f29fb39ab477680c997"),
			hexSeedKey("bada7bdb3248f0183ba1c6bc22d38801170a598af54b79b96520c3af1a629e84d74573931af45c52e17ad846659be89a"),
			hexSeedKey("1a5ab849d062602a9572f86862459f68804d9fc9d27a4098de81478f5cba5bec9c16bc88e3de28df65be375ee6acb7ac"),
			hexSeedKey("8e08dc3b532cdb1390da1f7a0456519a2228f58df77e92faf5126a6db49a2483c9faa5938cf653e5bb6d859031f18215"),
			hexSeedKey("06693bef2cf8818f5e5dd6525311c1c125cc616d4d38d3b31703a2d92da5ea66c5240f7a135e39e0c66cf46ed7c242db"),
			hexSeedKey("055679642627c04bfbe7429e90af2f6db8febed2d411be265ce0e4f17ce3a839cc2deb9b80235a528e24fb302de79e2a"),
		},
		254: {
			hexSeedKey("96fd6ec49c6efd45d885845d96760e5c0499cac87a426a9b6311b4452eef6fb7cf0edea92b4dda7ce0c6846521e99d3a"),
			hexSeedKey("4e84cc528f801d100928840142171321e61e6c34f2a38464e4e9d4bb7999309a5af0b7fa655dfbedfc3a9554104af2f7"),
			hexSeedKey("a59263416461d166c19525af858c07edd86f40ecb8c2e8bf86a3dcd3ea893f28f11487308132c3e17c423193429fad35"),
			hexSeedKey("7ed8c01b80ce5827ab62821b830c5f64c15bf8fbef2dcddae0188611c927097725f25da83651d4d55e3ee3cc7e0306cf"),
			hexSeedKey("48c23f63d78e99293210c251632af82234455ddcb1e8970ba1e2874f9fd0dafd058bba4ac6cb5f196ec187d0e1e2eca7"),
			hexSeedKey("033b1d4e698be861960ef223725b5248bea1be3fbddc16b3ddfe8ef9a6eb1348d7447bfc522f1ca04f63a64b0ba3edb5"),
			hexSeedKey("599ff44875f95f2cbc0828691f8ba743d8a1a58849287308c1329cfa2f4d603d0a3874f53bd6b5dc4f99de999a4373d4"),
			hexSeedKey("518a51bc3783f06b7edb937fb3745e1b31ec4ee0eacacfc1f9e54bbfa87c69b8f3805fcf4f1efd515d03f6e4507614d1"),
		},
		255: {
			hexSeedKey("c42516626bb3285903c89d14c1ed264614d9b83bda2fee79e663c573dfe4ade609f7292389e27663a67ab58779501c84"),
			hexSeedKey("b5c8cf3d72eff175adcd4d04d9cca2c075d7ce8a0cb7110680d203bf35b6d66fa3b967e0d7e1b82d257fa49dd63c7997"),
			hexSeedKey("c2720aa062acd208b6700202e581f104b2c0fe3e8b404b6bb5f4c9d8e309889f1b1371f7fbf135c16c3e18c5374f36c5"),
			hexSeedKey("07ef6fd1866b1546a6835efc9a53cc933802f11ae9f58cfe30a59d0055150f3a4eccca7e23dc899d18bf3f8856cb700c"),
			hexSeedKey("fc8737d4d193e638cbb72d117cf0d5d72c0d3b18e38ec35f1564e950126c79917bc2e42f695f4f6b0c9122d9a49c17c0"),
			hexSeedKey("594d1894959699b851a794c0cd0b273ba3a810c744675bb02bbee03782033a507a5c2e5e65d55eed7b38ae4c1dd2aaad"),
			hexSeedKey("66d9f9ee114dd62bd4c2e90e87400c68b554ac7ef103acb31ee1acb2c0ff1815b9ffe93404c3859d8df7db705a8d2268"),
			hexSeedKey("8e189b1e16cff0f03c78cfffcd6be4cf6bfef0243ff441d49d79b2bd48598eb1ce2c297a27345c8febae73b47def7aab"),
		},
		256: {
			hexSeedKey("453f54d8369102908c7c26c28243211f4711d342a432389ee6091b6dec08162613383972051ae7224e3b460edc5dc3b6"),
			hexSeedKey("4912254bdf2c5871116ed8c94191f417178c4bcb17b615a4a8104fccaac6329f0eb603bbbb973439cb546576ddcd2135"),
			hexSeedKey("df30353c6c2381465a8c483cc26980f66afd1f6182ae156b3dadcceb80d17ed3c6021d20e5b7fb5df4303a10d35fe3a8"),
			hexSeedKey("875bfa94a871228bf00d980b0fcf1f6a9e17053694bbff8bee374e0f047f5361ab2a72785cb2ce196eaadf2c75fc92e9"),
			hexSeedKey("f3013e91a627628ca811057534d509a956bb29115f0376b37e9e713cd3702f65a45cb59adf38401b1d481b123c9d4717"),
			hexSeedKey("8b59808e8b39ceee365381bff2c097f5f9abf90f3d1d990dc29b558b6fe3f3f69fb11c31d26595da8f2f41cfd3b54d00"),
			hexSeedKey("4c311c8dbde5edb5c1a849d8702e74c86af3e6249d7181bcc3325d488832efaff4c9de4ca0d0069a0c7dc52c679db08f"),
			hexSeedKey("cae832bcaff2d8a8aa98b0a8cb1449f072da7f23de0485430703ad3a46fa14d01fc98e46b92dfca9082ab0df52e8682b"),
		},
	},
}

type preminedTestnet struct {
	target qnode.ID
	dists  [hashBits + 1][]*nodekey.PrivateKey

	// Signing a record is costly and gives a different signature each time. The nodes
	// are created once, so that every use of the network sees the same records.
	mu      sync.Mutex
	created map[[2]int]*qnode.Node
}

func (tn *preminedTestnet) len() int {
	n := 0
	for _, keys := range tn.dists {
		n += len(keys)
	}
	return n
}

func (tn *preminedTestnet) nodes() []*qnode.Node {
	result := make([]*qnode.Node, 0, tn.len())
	for dist, keys := range tn.dists {
		for index := range keys {
			result = append(result, tn.node(dist, index))
		}
	}
	sortByID(result)
	return result
}

func (tn *preminedTestnet) node(dist, index int) *qnode.Node {
	tn.mu.Lock()
	defer tn.mu.Unlock()

	if n := tn.created[[2]int{dist, index}]; n != nil {
		return n
	}
	key := tn.dists[dist][index]
	rec := new(qnr.Record)
	rec.Set(qnr.IP{127, byte(dist >> 8), byte(dist), byte(index)})
	rec.Set(qnr.UDP(5000))
	qnode.Sign(rec, key)
	n, _ := qnode.New(qnode.ValidSchemes, rec)
	if tn.created == nil {
		tn.created = make(map[[2]int]*qnode.Node)
	}
	tn.created[[2]int{dist, index}] = n
	return n
}

func (tn *preminedTestnet) nodeByAddr(addr *net.UDPAddr) (*qnode.Node, *nodekey.PrivateKey) {
	dist := int(addr.IP[1])<<8 + int(addr.IP[2])
	index := int(addr.IP[3])
	key := tn.dists[dist][index]
	return tn.node(dist, index), key
}

func (tn *preminedTestnet) neighborsAtDistances(base *qnode.Node, distances []uint, elems int) []*qnode.Node {
	var result []*qnode.Node
	for d := range lookupTestnet.dists {
		for i := range lookupTestnet.dists[d] {
			n := lookupTestnet.node(d, i)
			d := qnode.LogDist(base.ID(), n.ID())
			if slices.Contains(distances, uint(d)) {
				result = append(result, n)
				if len(result) >= elems {
					return result
				}
			}
		}
	}
	return result
}

func (tn *preminedTestnet) closest(n int) (nodes []*qnode.Node) {
	for d := range tn.dists {
		for i := range tn.dists[d] {
			nodes = append(nodes, tn.node(d, i))
		}
	}
	slices.SortFunc(nodes, func(a, b *qnode.Node) int {
		return qnode.DistCmp(tn.target, a.ID(), b.ID())
	})
	return nodes[:n]
}

var _ = (*preminedTestnet).mine // avoid linter warning about mine being dead code.

// mine generates a testnet struct literal with nodes at
// various distances to the network's target.
func (tn *preminedTestnet) mine() {
	// Clear existing slices first (useful when re-mining).
	for i := range tn.dists {
		tn.dists[i] = nil
	}
	tn.created = nil

	// The number of nodes wanted at each distance. Finding a node at distance
	// 256-n takes 2^(n+1) keys on average.
	want := map[int]int{251: 5, 252: 3, 253: 8, 254: 8, 255: 8, 256: 8}
	found, need := 0, 40
	for found < need {
		k := newkey()
		ld := qnode.LogDist(tn.target, qnode.PubkeyToID(k.Public()))
		if len(tn.dists[ld]) < want[ld] {
			tn.dists[ld] = append(tn.dists[ld], k)
			found++
			fmt.Printf("found ID with ld %d (%d/%d)\n", ld, found, need)
		}
	}
	fmt.Printf("&preminedTestnet{\n")
	fmt.Printf("	target: qnode.HexID(\"%x\"),\n", tn.target[:])
	fmt.Printf("	dists: [%d][]*nodekey.PrivateKey{\n", len(tn.dists))
	for ld, ns := range tn.dists {
		if len(ns) == 0 {
			continue
		}
		fmt.Printf("		%d: {\n", ld)
		for _, key := range ns {
			fmt.Printf("			hexSeedKey(\"%x\"),\n", key.Seed())
		}
		fmt.Printf("		},\n")
	}
	fmt.Printf("	},\n")
	fmt.Printf("}\n")
}
