// Copyright 2021 The go-ethereum Authors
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

package types_test

import (
	"bytes"
	"fmt"
	"io"
	"math/big"
	mrand "math/rand"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/common/hexutil"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/internal/testutil"
	"github.com/theQRL/go-qrl/rlp"
	"github.com/theQRL/go-qrl/trie"
	"github.com/theQRL/go-qrl/triedb"
)

func TestDeriveSha(t *testing.T) {
	txs, err := genTxs(t, 0)
	if err != nil {
		t.Fatal(err)
	}
	for len(txs) < 1000 {
		exp := types.DeriveSha(txs, trie.NewEmpty(triedb.NewDatabase(rawdb.NewMemoryDatabase(), nil)))
		got := types.DeriveSha(txs, trie.NewStackTrie(nil))
		if !bytes.Equal(got[:], exp[:]) {
			t.Fatalf("%d txs: got %x exp %x", len(txs), got, exp)
		}
		newTxs, err := genTxs(t, uint64(len(txs)+1))
		if err != nil {
			t.Fatal(err)
		}
		txs = append(txs, newTxs...)
	}
}

// TestEIP2718DeriveSha tests that the input to the DeriveSha function is correct.
func TestEIP2718DeriveSha(t *testing.T) {
	var to common.Address
	for i := range to {
		to[i] = byte(i + 1)
	}
	tx := types.NewTx(&types.DynamicFeeTx{
		ChainID:   big.NewInt(1),
		Nonce:     1,
		GasTipCap: big.NewInt(2),
		GasFeeCap: big.NewInt(3),
		Gas:       21000,
		To:        &to,
		Value:     big.NewInt(4),
		Data:      common.FromHex("0506"),
		AccessList: types.AccessList{
			{
				Address:     common.BytesToAddress(common.FromHex("010203")),
				StorageKeys: []common.StorageKey{common.BytesToHash512(common.FromHex("070809"))},
			},
		},
	})
	txdata, err := tx.MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	rlpData, err := rlp.EncodeToBytes(txdata)
	if err != nil {
		t.Fatal(err)
	}
	d := &hashToHumanReadable{}
	var t1, t2 types.Transaction
	if err := rlp.DecodeBytes(rlpData, &t1); err != nil {
		t.Fatal(err)
	}
	if err := rlp.DecodeBytes(rlpData, &t2); err != nil {
		t.Fatal(err)
	}
	txs := types.Transactions{&t1, &t2}
	types.DeriveSha(txs, d)
	typedTx := common.Bytes2Hex(txdata)
	exp := "01 " + typedTx + "\n80 " + typedTx + "\n"
	if exp != string(d.data) {
		t.Fatalf("Want\n%v\nhave:\n%v", exp, string(d.data))
	}
}

func BenchmarkDeriveSha200(b *testing.B) {
	txs, err := genTxs(b, 200)
	if err != nil {
		b.Fatal(err)
	}
	var exp common.Hash512
	var got common.Hash512
	b.Run("std_trie", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			exp = types.DeriveSha(txs, trie.NewEmpty(triedb.NewDatabase(rawdb.NewMemoryDatabase(), nil)))
		}
	})

	b.Run("stack_trie", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			got = types.DeriveSha(txs, trie.NewStackTrie(nil))
		}
	})
	if got != exp {
		b.Errorf("got %x exp %x", got, exp)
	}
}

func TestFuzzDeriveSha(t *testing.T) {
	// increase this for longer runs -- it's set to quite low for travis
	rndSeed := mrand.Int()
	for i := range 10 {
		seed := rndSeed + i
		exp := types.DeriveSha(newDummy(i), trie.NewEmpty(triedb.NewDatabase(rawdb.NewMemoryDatabase(), nil)))
		got := types.DeriveSha(newDummy(i), trie.NewStackTrie(nil))
		if !bytes.Equal(got[:], exp[:]) {
			printList(t, newDummy(seed))
			t.Fatalf("seed %d: got %x exp %x", seed, got, exp)
		}
	}
}

// TestDerivableList contains testcases found via fuzzing
func TestDerivableList(t *testing.T) {
	type tcase []string
	tcs := []tcase{
		{
			"0xc041",
		},
		{
			"0xf04cf757812428b0763112efb33b6f4fad7deb445e",
			"0xf04cf757812428b0763112efb33b6f4fad7deb445e",
		},
		{
			"0xca410605310cdc3bb8d4977ae4f0143df54a724ed873457e2272f39d66e0460e971d9d",
			"0x6cd850eca0a7ac46bb1748d7b9cb88aa3bd21c57d852c28198ad8fa422c4595032e88a4494b4778b36b944fe47a52b8c5cd312910139dfcb4147ab8e972cc456bcb063f25dd78f54c4d34679e03142c42c662af52947d45bdb6e555751334ace76a5080ab5a0256a1d259855dfc5c0b8023b25befbb13fd3684f9f755cbd3d63544c78ee2001452dd54633a7593ade0b183891a0a4e9c7844e1254005fbe592b1b89149a502c24b6e1dca44c158aebedf01beae9c30cabe16a",
			"0x14abd5c47c0be87b0454596baad2",
			"0xca410605310cdc3bb8d4977ae4f0143df54a724ed873457e2272f39d66e0460e971d9d",
		},
	}
	for i, tc := range tcs[1:] {
		exp := types.DeriveSha(flatList(tc), trie.NewEmpty(triedb.NewDatabase(rawdb.NewMemoryDatabase(), nil)))
		got := types.DeriveSha(flatList(tc), trie.NewStackTrie(nil))
		if !bytes.Equal(got[:], exp[:]) {
			t.Fatalf("case %d: got %x exp %x", i, got, exp)
		}
	}
}

func genTxs(tb testing.TB, num uint64) (types.Transactions, error) {
	acc := testutil.LoadAccount(tb, "alice")
	wallet := acc.Wallet(tb)
	addr := acc.AddressBytes(tb)
	newTx := func(i uint64) (*types.Transaction, error) {
		signer := types.NewZondSigner(big.NewInt(18))
		utx := types.NewTx(&types.DynamicFeeTx{
			Nonce:     i,
			To:        &addr,
			Value:     new(big.Int),
			Gas:       0,
			GasFeeCap: new(big.Int).SetUint64(10000000),
			Data:      nil,
		})
		tx, err := types.SignTx(utx, signer, wallet)
		return tx, err
	}
	var txs types.Transactions
	for i := range num {
		tx, err := newTx(i)
		if err != nil {
			return nil, err
		}
		txs = append(txs, tx)
	}
	return txs, nil
}

type dummyDerivableList struct {
	len  int
	seed int
}

func newDummy(seed int) *dummyDerivableList {
	d := &dummyDerivableList{}
	src := mrand.NewSource(int64(seed))
	// don't use lists longer than 4K items
	d.len = int(src.Int63() & 0x0FFF)
	d.seed = seed
	return d
}

func (d *dummyDerivableList) Len() int {
	return d.len
}

func (d *dummyDerivableList) EncodeIndex(i int, w *bytes.Buffer) {
	src := mrand.NewSource(int64(d.seed + i))
	// max item size 256, at least 1 byte per item
	size := 1 + src.Int63()&0x00FF
	io.CopyN(w, mrand.New(src), size)
}

func printList(t *testing.T, l types.DerivableList) {
	var buf bytes.Buffer
	_, _ = fmt.Fprintf(&buf, "list length: %d, ", l.Len())
	buf.WriteString("list: [")
	for i := 0; i < l.Len(); i++ {
		var itemBuf bytes.Buffer
		l.EncodeIndex(i, &itemBuf)
		if i == l.Len()-1 {
			_, _ = fmt.Fprintf(&buf, "\"%#x\"", itemBuf.Bytes())
		} else {
			_, _ = fmt.Fprintf(&buf, "\"%#x\",", itemBuf.Bytes())
		}
	}
	buf.WriteString("]")
	t.Log(buf.String())
}

type flatList []string

func (f flatList) Len() int {
	return len(f)
}
func (f flatList) EncodeIndex(i int, w *bytes.Buffer) {
	w.Write(hexutil.MustDecode(f[i]))
}

type hashToHumanReadable struct {
	data []byte
}

func (d *hashToHumanReadable) Reset() {
	d.data = make([]byte, 0)
}

func (d *hashToHumanReadable) Update(i []byte, i2 []byte) error {
	l := fmt.Sprintf("%x %x\n", i, i2)
	d.data = append(d.data, []byte(l)...)
	return nil
}

func (d *hashToHumanReadable) Hash() common.Hash512 {
	return common.Hash512{}
}
