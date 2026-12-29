// Copyright 2022 The go-ethereum Authors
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
	"sync"
	"time"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/log"
	"github.com/theQRL/go-qrl/node"
	"github.com/theQRL/go-qrl/qrl"
	"github.com/theQRL/go-qrl/qrl/downloader"
)

// FullSyncTester is an auxiliary service that allows Gqrl to perform full sync
// alone without consensus-layer attached. Users must specify a valid block hash
// as the sync target.
//
// This tester can be only be applied for full-sync.
type FullSyncTester struct {
	stack          *node.Node
	backend        *qrl.QRL
	target         common.Hash512
	closed         chan struct{}
	wg             sync.WaitGroup
	exitWhenSynced bool
}

// RegisterFullSyncTester registers the full-sync tester service into the node
// stack for launching and stopping the service controlled by node.
func RegisterFullSyncTester(stack *node.Node, backend *qrl.QRL, target common.Hash512, exitWhenSynced bool) (*FullSyncTester, error) {
	cl := &FullSyncTester{
		stack:          stack,
		backend:        backend,
		target:         target,
		closed:         make(chan struct{}),
		exitWhenSynced: exitWhenSynced,
	}
	stack.RegisterLifecycle(cl)
	return cl, nil
}

// Start launches the beacon sync with provided sync target.
func (tester *FullSyncTester) Start() error {
	tester.wg.Go(func() {
		// Trigger beacon sync with the provided block hash as trusted
		// chain head.
		err := tester.backend.Downloader().BeaconDevSync(downloader.FullSync, tester.target, tester.closed)
		if err != nil {
			log.Info("Failed to trigger beacon sync", "err", err)
		}

		ticker := time.NewTicker(time.Second * 5)
		defer ticker.Stop()

		for {
			select {
			case <-ticker.C:
				// Stop in case the target block is already stored locally.
				if block := tester.backend.BlockChain().GetBlockByHash(tester.target); block != nil {
					log.Info("Full-sync target reached", "number", block.NumberU64(), "hash", block.Hash())

					if tester.exitWhenSynced {
						go tester.stack.Close() // async since we need to close ourselves
						log.Info("Terminating the node")
					}
					return
				}

			case <-tester.closed:
				return
			}
		}
	})
	return nil
}

// Stop stops the full-sync tester to stop all background activities.
// This function can only be called for one time.
func (tester *FullSyncTester) Stop() error {
	close(tester.closed)
	tester.wg.Wait()
	return nil
}
