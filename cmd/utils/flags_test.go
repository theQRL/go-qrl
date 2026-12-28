// Copyright 2019 The go-ethereum Authors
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

// Package utils contains internal helper functions for go-ethereum commands.
package utils

import (
	"flag"
	"math/big"
	"reflect"
	"testing"

	"github.com/naoina/toml"
	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/node"
	"github.com/theQRL/go-qrl/params"
	"github.com/theQRL/go-qrl/qrldb"
	"github.com/theQRL/go-qrl/triedb"
	"github.com/theQRL/go-qrl/triedb/pathdb"
	"github.com/urfave/cli/v2"
)

func TestRPCTLSFlags(t *testing.T) {
	set := flag.NewFlagSet("rpc", flag.ContinueOnError)
	cert, key := *RPCTLSCertFlag, *RPCTLSKeyFlag
	for _, f := range []cli.Flag{&cert, &key} {
		if err := f.Apply(set); err != nil {
			t.Fatal(err)
		}
	}
	if err := set.Parse([]string{"--rpc.tlscert=server.pem", "--rpc.tlskey=key.pem"}); err != nil {
		t.Fatal(err)
	}
	cfg := node.DefaultConfig
	setHTTP(cli.NewContext(nil, set, nil), &cfg)
	if cfg.RPCTLSCert != "server.pem" || cfg.RPCTLSKey != "key.pem" {
		t.Fatal("RPC TLS credentials were not applied independently of --http")
	}
}

func TestGraphQLResourceFlags(t *testing.T) {
	for _, value := range []string{"default", "0", "12"} {
		t.Run(value, func(t *testing.T) {
			set := flag.NewFlagSet("graphql", flag.ContinueOnError)
			for _, f := range []cli.Flag{GraphQLMaxConcurrentFlag, GraphQLMaxWorkFlag, GraphQLMaxRetainedBytesFlag} {
				if err := f.Apply(set); err != nil {
					t.Fatal(err)
				}
			}
			var args []string
			if value != "default" {
				args = []string{"--graphql.maxconcurrent=" + value, "--graphql.maxwork=" + value, "--graphql.maxretainedbytes=" + value}
			}
			if err := set.Parse(args); err != nil {
				t.Fatal(err)
			}
			ctx := cli.NewContext(nil, set, nil)
			cfg := node.DefaultConfig
			setGraphQL(ctx, &cfg)
			if cfg.GraphQLMaxConcurrent != ctx.Int(GraphQLMaxConcurrentFlag.Name) || cfg.GraphQLMaxWork != ctx.Int(GraphQLMaxWorkFlag.Name) || cfg.GraphQLMaxRetainedBytes != ctx.Int(GraphQLMaxRetainedBytesFlag.Name) {
				t.Fatal("GraphQL limits were not applied")
			}
			encoded, err := toml.Marshal(&cfg)
			if err != nil {
				t.Fatal(err)
			}
			decoded := node.DefaultConfig
			if err := toml.Unmarshal(encoded, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.GraphQLMaxConcurrent != cfg.GraphQLMaxConcurrent || decoded.GraphQLMaxWork != cfg.GraphQLMaxWork || decoded.GraphQLMaxRetainedBytes != cfg.GraphQLMaxRetainedBytes {
				t.Fatal("GraphQL limits did not survive TOML round trip")
			}
		})
	}
}

func Test_SplitTagsFlag(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		args string
		want map[string]string
	}{
		{
			"2 tags case",
			"host=localhost,bzzkey=123",
			map[string]string{
				"host":   "localhost",
				"bzzkey": "123",
			},
		},
		{
			"1 tag case",
			"host=localhost123",
			map[string]string{
				"host": "localhost123",
			},
		},
		{
			"empty case",
			"",
			map[string]string{},
		},
		{
			"garbage",
			"smth=smthelse=123",
			map[string]string{
				"smth": "smthelse=123",
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := SplitTagsFlag(tt.args); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("splitTagsFlag() = %v, want %v", got, tt.want)
			}
		})
	}
}

// Tests that a network preset flag which is explicitly set to false does not
// count as a selected preset.
func TestIsNetworkPresetUsesFlagValue(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want bool
	}{
		{
			name: "unset",
			want: false,
		},
		{
			name: "enabled",
			args: []string{"--testnet"},
			want: true,
		},
		{
			name: "explicit false",
			args: []string{"--testnet=false"},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := newTestContext(t, tt.args, NetworkFlags...)
			if got := IsNetworkPreset(ctx); got != tt.want {
				t.Fatalf("IsNetworkPreset() = %v, want %v", got, tt.want)
			}
		})
	}
}

func newTestContext(t *testing.T, args []string, flags ...cli.Flag) *cli.Context {
	t.Helper()

	set := flag.NewFlagSet("test", flag.ContinueOnError)
	for _, f := range flags {
		if err := f.Apply(set); err != nil {
			t.Fatal(err)
		}
	}
	if err := set.Parse(args); err != nil {
		t.Fatal(err)
	}
	return cli.NewContext(nil, set, nil)
}

// Tests the state scheme resolution, in particular that archive mode ends up
// on the hash-based scheme if the database is not initialized yet, and that
// the scheme of an initialized database is never changed.
func TestParseStateScheme(t *testing.T) {
	const (
		fresh     = iota // nothing in the database
		hashState        // genesis committed in the hash scheme
		pathState        // genesis committed in the path scheme
		noState          // genesis without accounts, no state on disk
	)
	makeDB := func(kind int) qrldb.Database {
		db := rawdb.NewMemoryDatabase()
		if kind == fresh {
			return db
		}
		config := &triedb.Config{PathDB: pathdb.Defaults}
		if kind == hashState {
			config = triedb.HashDefaults
		}
		tdb := triedb.NewDatabase(db, config)
		defer tdb.Close()

		gspec := &core.Genesis{Config: params.TestChainConfig}
		if kind != noState {
			gspec.Alloc = core.GenesisAlloc{common.Address{1}: {Balance: big.NewInt(1)}}
		}
		gspec.MustCommit(db, tdb)
		return db
	}
	for i, tt := range []struct {
		db       int
		provided string
		archive  bool
		want     string // empty if an error is expected
	}{
		{db: fresh, provided: "", want: rawdb.PathScheme},
		{db: fresh, provided: rawdb.HashScheme, want: rawdb.HashScheme},
		{db: fresh, provided: rawdb.PathScheme, want: rawdb.PathScheme},
		{db: hashState, provided: "", want: rawdb.HashScheme},
		{db: hashState, provided: rawdb.PathScheme},
		{db: pathState, provided: "", want: rawdb.PathScheme},
		{db: pathState, provided: rawdb.HashScheme},
		{db: noState, provided: "", want: rawdb.PathScheme},

		// Archive mode forces the hash scheme if the database is not initialized.
		{db: fresh, provided: "", archive: true, want: rawdb.HashScheme},
		{db: fresh, provided: rawdb.HashScheme, archive: true, want: rawdb.HashScheme},
		{db: fresh, provided: rawdb.PathScheme, archive: true, want: rawdb.HashScheme},

		// Archive mode leaves the scheme of an initialized database alone.
		{db: hashState, provided: "", archive: true, want: rawdb.HashScheme},
		{db: hashState, provided: rawdb.PathScheme, archive: true},
		{db: pathState, provided: "", archive: true, want: rawdb.PathScheme},
		{db: pathState, provided: rawdb.PathScheme, archive: true, want: rawdb.PathScheme},
		{db: pathState, provided: rawdb.HashScheme, archive: true},
		{db: noState, provided: "", archive: true, want: rawdb.PathScheme},
		{db: noState, provided: rawdb.HashScheme, archive: true, want: rawdb.HashScheme},

		// A scheme which is neither of the two known ones is rejected.
		{db: fresh, provided: "invalid"},
		{db: fresh, provided: "invalid", archive: true},
		{db: hashState, provided: "invalid"},
		{db: pathState, provided: "invalid", archive: true},
	} {
		db := makeDB(tt.db)
		have, err := rawdb.ParseStateScheme(tt.provided, db, tt.archive)
		db.Close()

		if tt.want == "" {
			if err == nil {
				t.Errorf("test %d: have scheme %q, want error", i, have)
			}
			continue
		}
		if err != nil {
			t.Errorf("test %d: unexpected error: %v", i, err)
		} else if have != tt.want {
			t.Errorf("test %d: have scheme %q, want %q", i, have, tt.want)
		}
	}
}

func TestRedactURL(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in, want string
	}{
		{"http://localhost:8545", "http://localhost:8545"},
		{"https://user:secret@example.com/rpc", "https://user:xxxxx@example.com/rpc"},
		{"ws://user@example.com", "ws://user@example.com"},
		{"/path/to/gqrl.ipc", "/path/to/gqrl.ipc"},
	}
	for _, tt := range tests {
		if got := redactURL(tt.in); got != tt.want {
			t.Errorf("redactURL(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
