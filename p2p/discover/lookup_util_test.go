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
	target: qnode.HexID("ca93ad98dc1d7789adb76beae45c83b825c0b8b707c1346a6cacb8eea073368372ca992bb40041a1ea374eea50a310b6ab16c3850d9e232202a145438c8a2e3c"),
	dists: [hashBits + 1][]*nodekey.PrivateKey{
		507: {
			hexSeedKey("09c6dd9f7918c5f7cabe858c660955db03e117b9b0309f4b2966b5cc15c7333390e70bfec5057200efed875dc26c51ab"),
			hexSeedKey("92cb4cd32d893f9a14d1052ce0cc9611daba122bcd1c136d7c0072d51297fc4daf2e3940c2a1db384125eb7ba8dea7f5"),
			hexSeedKey("32d0db9fd6d10ab44691966413a16c424a9c356033e25ba93a985d5dc11c6fe591fd64e27870fe43712699a664c44739"),
			hexSeedKey("d87627b074443a08893c795375ef1c89b4b405c4104f695df48704efe7a85cd1ad4cf4692bd972b4f7bf76c4efc6b552"),
			hexSeedKey("851bcf53a709f8f7fbfd9f479bb47bda8fc0db778840d115305c38bdca8acab95885559bc6d7e2541210d0a115ed2004"),
		},
		508: {
			hexSeedKey("ef8f0042e5d5e72b3f15910a9aeda802187891fabc9c6dc9a1812f766d948b22bf205430637011cdb96f00bda6a940b7"),
			hexSeedKey("27896a747ac609e4f0343744629757624b1ad1cebb8c65a72a74ef0aee2619076ac682fadf138d1443f9ab1de5561c98"),
			hexSeedKey("0ab6e97b6837aa9827a17b992eabcb4b6a2c4173b035d624e2fed6310f7474c7278f99d3ef0acb2c86a36ad02f5b6988"),
		},
		509: {
			hexSeedKey("5d482e16d4dff69b3208170e2dcb65e7a08e4768dc04deb5b3aab216ec2d58285668fbe9327f6290da420740dab6ea3a"),
			hexSeedKey("9df894999a74d675376ce1ea65652b7cbcde56a59195e26be097376083ef1a1e279ef8617eaff2f0603d1bd7c3176510"),
			hexSeedKey("c3b06026425749f7d9b013117000d7137507b3a08c7f531d1f08d0bc407e8ff1b7b64c849786cccceee99d9f1c967a25"),
			hexSeedKey("72b49ec239c3842ad59c4144b9ae66cb5bf3fb7f980e881dbaf60b92baf752533cdd456d2e5cc8fe969e7dd9bf5384d3"),
			hexSeedKey("3689d80a445c77fb9c006d4eac3324996ae192099c5c824214426c082a1870f8bd810cec68cb2f7e7ac05779dad95eb3"),
			hexSeedKey("1ca9d1195dd7a85fb384e490679786270dbd76c999b799b04f7cd787a02ddd14b10e55e9b60b325803b5e75459cf1327"),
			hexSeedKey("591eb6fbb40a5e9915a9670cb65087307ca9d3eb8c388cee60d706982b3e839d10101352d0e1b8e1c62530b88b317ada"),
			hexSeedKey("c6905baef8112d585edab5487483752305604ff9b4e0c2f3d4eeee31cfea2ee8f8e74ea5d7124f2364c6a5fbba53e83d"),
		},
		510: {
			hexSeedKey("a23f1592f12d0af6147e50bbf3ad015142a488c57690fb121df15616c09342deff09f10ddd8df7407d76905151436a04"),
			hexSeedKey("5719e456d8b73d8022461e3d3418c1bfc4a075019cfbe33439083ec56151b204c239e266551995ac37d16f6980c1d675"),
			hexSeedKey("16de0baed5acfe08d75073d7e37034797a8cb3a90ae38f54aac9fc5cc3cb952fbc279a9dbb3c6c04b3c9f2c47e3c7876"),
			hexSeedKey("75b3e247d37a346cbd260dfe1e8ee1bb152e0e1a05ea4fc335c59f3be617e6295ee9d79a3a3a26587245b655251fb7f4"),
			hexSeedKey("081ce4a03c41bef83bcd5351bb5ea5dee127c32671cb9114ff870d5dc02dd7139dfa80325c60943e324476934efff6f4"),
			hexSeedKey("e73494935a725c3c95b46a318aa9d75079e7f750837e80b44b5dd7fb66ffd3afb45ca223d4fd825b20e9fff48b88f44b"),
			hexSeedKey("450946a2db4b53e5d70ae819faf62f23723807c1f93b6bf5530c3f9385150cb9146d58751c5d689d379fbc53a63ed070"),
			hexSeedKey("d1eb9b1890d3df7ba2e6d7d2df05b20d72c3dc03f7389f1503ba86c6c4b0cce52ae07f5e0fd1d5267fbcae0af7c28d8b"),
		},
		511: {
			hexSeedKey("8eaa1802ef45651ebd4729aad0c7a7cbceba7114fbe9f1d468774592af00ff3d7177543c4d8f8d9e2ac66aa5a6e982f8"),
			hexSeedKey("6f5292457e8cc8751275fc841df99aa24b0ee05666443555e2c35fe64b1f2ca16baebe23e37e0d23bdbd0b76c48c10c2"),
			hexSeedKey("1dcbb2852d3d396697f547e6c558650668460f438706b2bda8eb3ee7fa2d096b0d8b59dbb4bf0e291f58e1e86c78e98f"),
			hexSeedKey("69bc013ad0cc742a5c1b66e75816f328296d530db435d24166ae9218f929d6781d43a760987caafe2694b178b7776a2c"),
			hexSeedKey("d8d1656c975892137fe3d73073cd5b6e1e3ea5ce2fc521125e1bd6839ee8bb3702d77e21c358431c81650a3a8e423fa1"),
			hexSeedKey("4907abe948c65b2f76cb5bf72668984db5362731ddfcd22650947956c162b689e3d9894c66a19fcd9163feb206835e1d"),
			hexSeedKey("f972806b652b52555f9aa790c36b57372b6f996bebf6f6ba67f361faf1574734322ad6cd3238c66a1d7218bd010e46d7"),
			hexSeedKey("e0757fec9eb22a2e937e394c19b9f4e4c69f0d459b57d6f35bd9b5aa4a2900d89edcf0c41ae060991a0a2ad656fe345f"),
		},
		512: {
			hexSeedKey("8c9f287b90f698041d06f9d10bd6e267a7e58f7ecaf1b53edb79c10ab2821b31c39170ceb345cb2d345407f833ef8be5"),
			hexSeedKey("4a31c2bc121e6874c590922d3d39e2bee96832a190e973c4aad35c212f7835a6f52d3c9fd99da43a1ef8338b17cba0a9"),
			hexSeedKey("5396dc51146644f65e98f670ac33fe97edf16caba10eb6823598e591c5416ab0ae4e326d9a4734cd58dfd4db2c53f988"),
			hexSeedKey("85ae37d003b0baed52d66d8de75aefc3464190c323ebe3251e8304e520d52d0d6c80b9a5f5cff982086ce466ee73e0b2"),
			hexSeedKey("b4565a02226dd3edfac3cb29901959795eb3c8e55dcb1a7629268feac89ab786208637b38c89527637d2abc6cd34600e"),
			hexSeedKey("a8d8c6ea82039febdf753ab1fe34956b2c375ba9a97697c7f255d5dd37ff1153fc51659609c99106f2fc268e928660ff"),
			hexSeedKey("2486f76d84746dd022eec5f764e2922392714244665d890796cbec65657a653a00a4a5d185c3ee30582e897c577ff0c7"),
			hexSeedKey("80d3062c561b6ce833660cbb09f239eeae4a65c1a6f8ffcb6cfca49991e7ba5cce8f377314da47350a20ba2f8f505f2a"),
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
	// hashBits-n takes 2^(n+1) keys on average.
	want := map[int]int{
		hashBits - 5: 5, hashBits - 4: 3, hashBits - 3: 8,
		hashBits - 2: 8, hashBits - 1: 8, hashBits: 8,
	}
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
	fmt.Printf("	dists: [hashBits + 1][]*nodekey.PrivateKey{\n")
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
