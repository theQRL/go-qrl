// Copyright 2020 The go-ethereum Authors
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
	"bytes"
	"fmt"
	"net"

	"github.com/theQRL/go-qrl/cmd/devp2p/internal/qrltest"
	"github.com/theQRL/go-qrl/crypto/nodekey"
	"github.com/theQRL/go-qrl/p2p"
	"github.com/theQRL/go-qrl/p2p/qnode"
	"github.com/theQRL/go-qrl/p2p/rlpx"
	"github.com/theQRL/go-qrl/rlp"
	"github.com/urfave/cli/v2"
)

// decodeRLPxDisconnect parses a disconnect message payload. Per the RLPx spec
// the payload is a list containing a single reason, but some implementations
// (including older gqrl) sent the reason as a bare byte. Accept both forms.
func decodeRLPxDisconnect(data []byte) (p2p.DiscReason, error) {
	s := rlp.NewStream(bytes.NewReader(data), uint64(len(data)))
	k, _, err := s.Kind()
	if err != nil {
		return 0, err
	}
	var reason p2p.DiscReason
	if k == rlp.List {
		if _, err := s.List(); err != nil {
			return 0, err
		}
		if err := s.Decode(&reason); err != nil {
			return 0, err
		}
		return reason, nil
	}
	if err := s.Decode(&reason); err != nil {
		return 0, err
	}
	return reason, nil
}

var (
	rlpxCommand = &cli.Command{
		Name:  "rlpx",
		Usage: "RLPx Commands",
		Subcommands: []*cli.Command{
			rlpxPingCommand,
			rlpxQRLTestCommand,
			rlpxSnapTestCommand,
		},
	}
	rlpxPingCommand = &cli.Command{
		Name:   "ping",
		Usage:  "ping <node>",
		Action: rlpxPing,
	}
	rlpxQRLTestCommand = &cli.Command{
		Name:      "qrl-test",
		Usage:     "Runs qrl protocol tests against a node",
		ArgsUsage: "<node>",
		Action:    rlpxQRLTest,
		Flags: []cli.Flag{
			testPatternFlag,
			testTAPFlag,
			testChainDirFlag,
			testNodeFlag,
			testNodeJWTFlag,
			testNodeEngineFlag,
		},
	}
	rlpxSnapTestCommand = &cli.Command{
		Name:      "snap-test",
		Usage:     "Runs snap protocol tests against a node",
		ArgsUsage: "",
		Action:    rlpxSnapTest,
		Flags: []cli.Flag{
			testPatternFlag,
			testTAPFlag,
			testChainDirFlag,
			testNodeFlag,
			testNodeJWTFlag,
			testNodeEngineFlag,
		},
	}
)

func rlpxPing(ctx *cli.Context) error {
	n := getNodeArg(ctx)
	addr := &net.TCPAddr{IP: n.IP(), Port: n.TCP()}
	fd, err := net.Dial("tcp", addr.String())
	if err != nil {
		return err
	}
	// The node shows in the handshake that it holds the key which its ID is the
	// hash of.
	dest := n.ID()
	conn := rlpx.NewConn(fd, &dest)
	ourKey, err := nodekey.GenerateKey()
	if err != nil {
		return err
	}
	_, err = conn.Handshake(ourKey)
	if err != nil {
		return err
	}
	code, data, _, err := conn.Read()
	if err != nil {
		return err
	}
	switch code {
	case 0:
		var h qrltest.Hello
		if err := rlp.DecodeBytes(data, &h); err != nil {
			return fmt.Errorf("invalid handshake: %v", err)
		}
		fmt.Printf("%+v\n", h)
	case 1:
		// The disconnect message is specified as a list containing the reason,
		// but some implementations (including older gqrl) send the reason as a
		// single byte. Handle both forms, and on failure include the raw payload
		// so the operator can see what was actually sent.
		reason, decErr := decodeRLPxDisconnect(data)
		if decErr != nil {
			return fmt.Errorf("invalid disconnect message: %v (raw=0x%x)", decErr, data)
		}
		return fmt.Errorf("received disconnect message: %v", reason)
	default:
		return fmt.Errorf("invalid message code %d, expected handshake (code zero) or disconnect (code one)", code)
	}
	return nil
}

// rlpxQRLTest runs the qrl protocol test suite.
func rlpxQRLTest(ctx *cli.Context) error {
	p := cliTestParams(ctx)
	suite, err := qrltest.NewSuite(p.node, p.chainDir, p.engineAPI, p.jwt)
	if err != nil {
		exit(err)
	}
	return runTests(ctx, suite.QRLTests())
}

// rlpxSnapTest runs the snap protocol test suite.
func rlpxSnapTest(ctx *cli.Context) error {
	p := cliTestParams(ctx)
	suite, err := qrltest.NewSuite(p.node, p.chainDir, p.engineAPI, p.jwt)
	if err != nil {
		exit(err)
	}
	return runTests(ctx, suite.SnapTests())
}

type testParams struct {
	node      *qnode.Node
	engineAPI string
	jwt       string
	chainDir  string
}

func cliTestParams(ctx *cli.Context) *testParams {
	nodeStr := ctx.String(testNodeFlag.Name)
	node, err := parseNode(nodeStr)
	if err != nil {
		exit(err)
	}
	p := testParams{
		node:      node,
		engineAPI: ctx.String(testNodeEngineFlag.Name),
		jwt:       ctx.String(testNodeJWTFlag.Name),
		chainDir:  ctx.String(testChainDirFlag.Name),
	}
	return &p
}
