// Copyright 2023 The go-ethereum Authors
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

package catalyst

import (
	"context"
	"math/big"
	"testing"
	"time"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/txpool/legacypool"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/internal/testutil"
	"github.com/theQRL/go-qrl/miner"
	"github.com/theQRL/go-qrl/node"
	"github.com/theQRL/go-qrl/p2p"
	"github.com/theQRL/go-qrl/params"
	"github.com/theQRL/go-qrl/qrl"
	"github.com/theQRL/go-qrl/qrl/downloader"
	"github.com/theQRL/go-qrl/qrl/qrlconfig"
)

func startSimulatedBeaconQRLService(t *testing.T, genesis *core.Genesis, period uint64) (*node.Node, *qrl.QRL, *SimulatedBeacon) {
	t.Helper()

	n, err := node.New(&node.Config{
		P2P: p2p.Config{
			ListenAddr:  "127.0.0.1:8545",
			NoDiscovery: true,
			MaxPeers:    0,
		},
	})
	if err != nil {
		t.Fatal("can't create node:", err)
	}

	// Transactions submitted through the API backend are only treated as local
	// if their sender is a local account of the pool. Register the genesis
	// accounts as such, so that the transactions of the tests are exempt from
	// the minimum tip of the miner and from the limits for remote accounts.
	var locals []common.Address
	for addr := range genesis.Alloc {
		locals = append(locals, addr)
	}
	qrlcfg := &qrlconfig.Config{Genesis: genesis, SyncMode: downloader.FullSync, TrieTimeout: time.Minute, TrieDirtyCache: 256, TrieCleanCache: 256, Miner: miner.DefaultConfig, TxPool: legacypool.Config{Locals: locals}}
	qrlservice, err := qrl.New(n, qrlcfg)
	if err != nil {
		t.Fatal("can't create qrl service:", err)
	}

	simBeacon, err := NewSimulatedBeacon(period, common.Address{}, qrlservice)
	if err != nil {
		t.Fatal("can't create simulated beacon:", err)
	}

	n.RegisterLifecycle(simBeacon)

	if err := n.Start(); err != nil {
		t.Fatal("can't start node:", err)
	}

	qrlservice.SetSynced()
	return n, qrlservice, simBeacon
}

// send 20 transactions, >10 withdrawals and ensure they are included in order
// send enough transactions to fill multiple blocks
func TestSimulatedBeaconSendWithdrawals(t *testing.T) {
	var withdrawals []types.Withdrawal
	txs := make(map[common.Hash512]*types.Transaction)

	var (
		// testWallet is a wallet to use for funding a tester account.
		testWallet = testutil.MustLoadAccount("alice").MustWallet()

		// testAddr is the QRL address of the tester account.
		testAddr = testWallet.GetAddress()
	)

	// short period (1 second) for testing purposes
	var gasLimit uint64 = 10_000_000
	genesis := core.DeveloperGenesisBlock(gasLimit, testAddr)
	node, qrlService, mock := startSimulatedBeaconQRLService(t, genesis, 1)
	_ = mock
	defer node.Close()

	chainHeadCh := make(chan core.ChainHeadEvent, 10)
	subscription := qrlService.BlockChain().SubscribeChainHeadEvent(chainHeadCh)
	defer subscription.Unsubscribe()

	// generate some withdrawals
	for i := range 20 {
		withdrawals = append(withdrawals, types.Withdrawal{Index: uint64(i)})
		if err := mock.withdrawals.add(&withdrawals[i]); err != nil {
			t.Fatal("addWithdrawal failed", err)
		}
	}

	// generate a bunch of transactions
	signer := types.NewZondSigner(qrlService.BlockChain().Config().ChainID)
	tipCap := big.NewInt(params.Shor)
	feeCap := new(big.Int).Add(big.NewInt(params.InitialBaseFee), tipCap)
	for i := range 20 {
		tx, err := types.SignTx(types.NewTx(&types.DynamicFeeTx{Nonce: uint64(i), To: &common.Address{}, Value: big.NewInt(1000), Gas: params.TxGas, GasTipCap: tipCap, GasFeeCap: feeCap, Data: nil}), signer, testWallet)
		if err != nil {
			t.Fatalf("error signing transaction, err=%v", err)
		}
		txs[tx.Hash()] = tx

		if err := qrlService.APIBackend.SendTx(t.Context(), tx); err != nil {
			t.Fatal("SendTx failed", err)
		}
	}

	includedTxs := make(map[common.Hash512]struct{})
	var includedWithdrawals []uint64

	timer := time.NewTimer(30 * time.Second)
	for {
		select {
		case evt := <-chainHeadCh:
			for _, includedTx := range evt.Block.Transactions() {
				includedTxs[includedTx.Hash()] = struct{}{}
			}
			for _, includedWithdrawal := range evt.Block.Withdrawals() {
				includedWithdrawals = append(includedWithdrawals, includedWithdrawal.Index)
			}

			// ensure all withdrawals/txs included. this will at least take two blocks b/c number of withdrawals > 10
			if len(includedTxs) == len(txs) && len(includedWithdrawals) == len(withdrawals) {
				return
			}
		case <-timer.C:
			t.Fatal("timed out without including all withdrawals/txs")
		}
	}
}

// Tests that zero-period dev mode can handle a lot of simultaneous
// transactions/withdrawals
func TestOnDemandSpam(t *testing.T) {
	var (
		withdrawals     []types.Withdrawal
		txs                    = make(map[common.Hash512]*types.Transaction)
		testWallet             = testutil.MustLoadAccount("alice").MustWallet()
		testAddr               = testWallet.GetAddress()
		gasLimit        uint64 = 10_000_000
		genesis                = core.DeveloperGenesisBlock(gasLimit, testAddr)
		node, qrl, mock        = startSimulatedBeaconQRLService(t, genesis, 0)
		_                      = newSimulatedBeaconAPI(mock)
		signer                 = types.NewZondSigner(qrl.BlockChain().Config().ChainID)
		chainHeadCh            = make(chan core.ChainHeadEvent, 100)
		sub                    = qrl.BlockChain().SubscribeChainHeadEvent(chainHeadCh)
	)
	defer node.Close()
	defer sub.Unsubscribe()

	// generate some withdrawals
	for i := 0; i < 20; i++ {
		withdrawals = append(withdrawals, types.Withdrawal{Index: uint64(i)})
		if err := mock.withdrawals.add(&withdrawals[i]); err != nil {
			t.Fatal("addWithdrawal failed", err)
		}
	}

	// generate a bunch of transactions
	for i := 0; i < 20000; i++ {
		tx, err := types.SignTx(types.NewTx(&types.DynamicFeeTx{Nonce: uint64(i), To: &common.Address{byte(i), byte(1)}, Value: big.NewInt(1000), Gas: params.TxGas, GasFeeCap: big.NewInt(params.InitialBaseFee * 2)}), signer, testWallet)
		if err != nil {
			t.Fatal("error signing transaction", err)
		}
		txs[tx.Hash()] = tx
		if err := qrl.APIBackend.SendTx(context.Background(), tx); err != nil {
			t.Fatal("error adding txs to pool", err)
		}
	}

	var (
		includedTxs = make(map[common.Hash512]struct{})
		includedWxs []uint64
	)
	for {
		select {
		case evt := <-chainHeadCh:
			for _, itx := range evt.Block.Transactions() {
				includedTxs[itx.Hash()] = struct{}{}
			}
			for _, iwx := range evt.Block.Withdrawals() {
				includedWxs = append(includedWxs, iwx.Index)
			}
			// ensure all withdrawals/txs included. this will take two blocks b/c number of withdrawals > 10
			if len(includedTxs) == len(txs) && len(includedWxs) == len(withdrawals) {
				return
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("timed out without including all withdrawals/txs: have txs %d, want %d, have wxs %d, want %d", len(includedTxs), len(txs), len(includedWxs), len(withdrawals))
		}
	}
}
