package qrl

import (
	"context"
	"errors"
	"math/big"
	"slices"
	"testing"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/consensus/beacon"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/txpool"
	"github.com/theQRL/go-qrl/core/txpool/legacypool"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/core/vm"
	"github.com/theQRL/go-qrl/internal/testutil"
	"github.com/theQRL/go-qrl/params"
)

func TestSendTxEnforcesRemotePoolLimits(t *testing.T) {
	w := testutil.MustLoadAccount("alice").MustWallet()
	sender := w.GetAddress()
	to := common.MustParseAddress("Q00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000999")

	db := rawdb.NewMemoryDatabase()
	defer db.Close()

	gspec := &core.Genesis{
		Config: params.TestChainConfig,
		Alloc: core.GenesisAlloc{
			sender: {Balance: new(big.Int).Mul(big.NewInt(1000), big.NewInt(params.Quanta))},
		},
		BaseFee: big.NewInt(params.InitialBaseFee),
	}
	bc, err := core.NewBlockChain(db, nil, gspec, beacon.NewFaker(), vm.Config{}, nil)
	if err != nil {
		t.Fatalf("failed to create blockchain: %v", err)
	}
	defer bc.Stop()

	cfg := legacypool.DefaultConfig
	cfg.Journal = ""
	cfg.AccountSlots = 2
	cfg.GlobalSlots = 4
	cfg.AccountQueue = 2
	cfg.GlobalQueue = 4
	legacyPool := legacypool.New(cfg, bc)
	pool, err := txpool.New(new(big.Int).SetUint64(cfg.PriceLimit), bc, []txpool.SubPool{legacyPool})
	if err != nil {
		t.Fatalf("failed to create txpool: %v", err)
	}
	defer pool.Close()

	backend := &QRLAPIBackend{
		qrl: &QRL{blockchain: bc, txPool: pool},
	}
	signer := types.NewZondSigner(gspec.Config.ChainID)

	// Send 6 future-nonce transactions (nonce gap starting at 5) via RPC SendTx.
	// That is fewer than the pool's 8 global slots, so every submission must be
	// accepted. Because SendTx does not auto-promote callers to local accounts,
	// AccountQueue=2 must then cut this sender's queue down to exactly two.
	for i := uint64(0); i < 6; i++ {
		tx, err := types.SignNewTx(w, signer, &types.DynamicFeeTx{
			ChainID:   gspec.Config.ChainID,
			Nonce:     5 + i,
			GasTipCap: big.NewInt(1e9),
			GasFeeCap: big.NewInt(2e9),
			Gas:       21000,
			To:        &to,
			Value:     big.NewInt(1),
		})
		if err != nil {
			t.Fatalf("sign tx %d: %v", i, err)
		}
		if err := backend.SendTx(context.Background(), tx); err != nil {
			t.Fatalf("SendTx %d failed: %v", i, err)
		}
	}
	// Trigger pool maintenance so queued truncation runs deterministically.
	pool.Sync()

	_, queued := pool.Stats()
	if uint64(queued) != cfg.AccountQueue {
		t.Fatalf("expected RPC sender to keep exactly AccountQueue=%d queued txs, got %d", cfg.AccountQueue, queued)
	}
}

func TestSendTxRespectsExplicitLocals(t *testing.T) {
	w := testutil.MustLoadAccount("alice").MustWallet()
	sender := w.GetAddress()
	to := common.MustParseAddress("Q00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000999")

	db := rawdb.NewMemoryDatabase()
	defer db.Close()

	gspec := &core.Genesis{
		Config: params.TestChainConfig,
		Alloc: core.GenesisAlloc{
			sender: {Balance: new(big.Int).Mul(big.NewInt(1000), big.NewInt(params.Quanta))},
		},
		BaseFee: big.NewInt(params.InitialBaseFee),
	}
	bc, err := core.NewBlockChain(db, nil, gspec, beacon.NewFaker(), vm.Config{}, nil)
	if err != nil {
		t.Fatalf("failed to create blockchain: %v", err)
	}
	defer bc.Stop()

	cfg := legacypool.DefaultConfig
	cfg.Journal = ""
	cfg.Locals = []common.Address{sender}
	cfg.AccountSlots = 2
	cfg.GlobalSlots = 4
	cfg.AccountQueue = 2
	cfg.GlobalQueue = 4
	legacyPool := legacypool.New(cfg, bc)
	pool, err := txpool.New(new(big.Int).SetUint64(cfg.PriceLimit), bc, []txpool.SubPool{legacyPool})
	if err != nil {
		t.Fatalf("failed to create txpool: %v", err)
	}
	defer pool.Close()

	backend := &QRLAPIBackend{
		qrl: &QRL{blockchain: bc, txPool: pool},
	}
	signer := types.NewZondSigner(gspec.Config.ChainID)

	// Explicit --txpool.locals accounts still bypass AccountQueue/GlobalQueue caps.
	for i := uint64(0); i < 6; i++ {
		tx, err := types.SignNewTx(w, signer, &types.DynamicFeeTx{
			ChainID:   gspec.Config.ChainID,
			Nonce:     5 + i,
			GasTipCap: big.NewInt(1e9),
			GasFeeCap: big.NewInt(2e9),
			Gas:       21000,
			To:        &to,
			Value:     big.NewInt(1),
		})
		if err != nil {
			t.Fatalf("sign tx %d: %v", i, err)
		}
		if err := backend.SendTx(context.Background(), tx); err != nil {
			t.Fatalf("SendTx %d failed: %v", i, err)
		}
	}
	pool.Sync()

	_, queued := pool.Stats()
	if queued != 6 {
		t.Fatalf("expected explicit local sender to keep 6 queued txs, got %d", queued)
	}
}

func TestSendTxExplicitLocalsKeepTipExemption(t *testing.T) {
	w := testutil.MustLoadAccount("alice").MustWallet()
	sender := w.GetAddress()
	to := common.MustParseAddress("Q00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000999")

	for _, tt := range []struct {
		name     string
		locals   []common.Address
		noLocals bool
		exempt   bool
	}{
		{name: "explicit local", locals: []common.Address{sender}, exempt: true},
		// --txpool.nolocals switches the price exemption off for everyone,
		// accounts listed in --txpool.locals included.
		{name: "explicit local with nolocals", locals: []common.Address{sender}, noLocals: true, exempt: false},
		{name: "ordinary sender", exempt: false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := rawdb.NewMemoryDatabase()
			defer db.Close()

			gspec := &core.Genesis{
				Config: params.TestChainConfig,
				Alloc: core.GenesisAlloc{
					sender: {Balance: new(big.Int).Mul(big.NewInt(1000), big.NewInt(params.Quanta))},
				},
				BaseFee: big.NewInt(params.InitialBaseFee),
			}
			bc, err := core.NewBlockChain(db, nil, gspec, beacon.NewFaker(), vm.Config{}, nil)
			if err != nil {
				t.Fatalf("failed to create blockchain: %v", err)
			}
			defer bc.Stop()

			cfg := legacypool.DefaultConfig
			cfg.Journal = ""
			cfg.Locals = tt.locals
			cfg.NoLocals = tt.noLocals
			legacyPool := legacypool.New(cfg, bc)
			pool, err := txpool.New(new(big.Int).SetUint64(cfg.PriceLimit), bc, []txpool.SubPool{legacyPool})
			if err != nil {
				t.Fatalf("failed to create txpool: %v", err)
			}
			defer pool.Close()

			backend := &QRLAPIBackend{
				qrl: &QRL{blockchain: bc, txPool: pool},
			}
			signer := types.NewZondSigner(gspec.Config.ChainID)

			send := func(nonce uint64, tip *big.Int) error {
				tx, err := types.SignNewTx(w, signer, &types.DynamicFeeTx{
					ChainID:   gspec.Config.ChainID,
					Nonce:     nonce,
					GasTipCap: tip,
					GasFeeCap: big.NewInt(2e9),
					Gas:       21000,
					To:        &to,
					Value:     big.NewInt(1),
				})
				if err != nil {
					t.Fatalf("sign tx %d: %v", nonce, err)
				}
				return backend.SendTx(context.Background(), tx)
			}
			check := func(what string, err error) {
				t.Helper()
				if tt.exempt {
					if err != nil {
						t.Fatalf("%s: expected sender to be exempt from the minimum tip, got %v", what, err)
					}
				} else if !errors.Is(err, txpool.ErrUnderpriced) {
					t.Fatalf("%s: expected submission to be rejected as underpriced, got %v", what, err)
				}
			}

			// A zero tip is below the pool's default minimum (PriceLimit).
			check("zero tip", send(0, new(big.Int)))

			// Raise the minimum the way miner_setGasPrice does and stay below it.
			pool.SetGasTip(big.NewInt(10 * params.Shor))
			check("tip below raised minimum", send(1, big.NewInt(params.Shor)))

			// Only configured accounts are local: submitting over RPC must never
			// turn an ordinary sender into one.
			wantLocal := len(tt.locals) > 0
			if got := slices.Contains(pool.Locals(), sender); got != wantLocal {
				t.Fatalf("sender local status: got %v, want %v", got, wantLocal)
			}
		})
	}
}
