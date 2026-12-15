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
	"reflect"
	"testing"

	"github.com/naoina/toml"
	"github.com/theQRL/go-qrl/node"
	"github.com/urfave/cli/v2"
)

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
