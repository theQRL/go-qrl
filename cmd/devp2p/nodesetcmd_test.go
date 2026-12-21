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
	"testing"

	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/qnr"
)

func TestDialableFilter(t *testing.T) {
	filter, err := dialableFilter(nil)
	if err != nil {
		t.Fatal(err)
	}

	makeNode := func(entries ...qnr.Entry) nodeJSON {
		r := new(qnr.Record)
		for _, e := range entries {
			r.Set(e)
		}
		key, err := nodekey.GenerateKey()
		if err != nil {
			t.Fatal(err)
		}
		if err := qnode.Sign(r, key); err != nil {
			t.Fatal(err)
		}
		n, err := qnode.New(qnode.ValidSchemes, r)
		if err != nil {
			t.Fatal(err)
		}
		return nodeJSON{N: n}
	}

	tests := []struct {
		name string
		node nodeJSON
		want bool
	}{
		{"tcp", makeNode(qnr.TCP(30303)), true},
		{"tcp6", makeNode(qnr.TCP6(30303)), true},
		{"no ports", makeNode(), false},
		{"udp only", makeNode(qnr.UDP(30303)), false},
		{"zero tcp", makeNode(qnr.TCP(0)), false},
		{"oversized tcp", makeNode(qnr.WithEntry("tcp", uint32(70000))), false},
	}
	for _, tt := range tests {
		if got := filter(tt.node); got != tt.want {
			t.Errorf("%s: dialable = %v, want %v", tt.name, got, tt.want)
		}
	}
}
