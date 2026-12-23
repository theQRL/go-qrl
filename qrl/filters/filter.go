// Copyright 2014 The go-ethereum Authors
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

package filters

import (
	"context"
	"errors"
	"math/big"
	"slices"
	"sort"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/core"
	"github.com/theQRL/go-qrl/core/bloombits"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/log"
	"github.com/theQRL/go-qrl/rpc"
)

// Filter can be used to retrieve and filter logs.
type Filter struct {
	sys *FilterSystem

	addresses []common.Address
	topics    [][]common.LogTopic

	block      *common.Hash512 // Block hash if filtering a single block
	txIndex    *uint64         // Transaction index if filtering a single transaction
	begin, end int64           // Range interval if filtering multiple blocks
	rangeLimit uint64

	matcher *bloombits.Matcher
}

// NewRangeFilter creates a new filter which uses a bloom filter on blocks to
// figure out whether a particular block is interesting or not.
func (sys *FilterSystem) NewRangeFilter(begin, end int64, addresses []common.Address, topics [][]common.LogTopic, rangeLimit uint64) *Filter {
	// Flatten the address and topic filter clauses into a single bloombits filter
	// system. Since the bloombits are not positional, nil topics are permitted,
	// which get flattened into a nil byte slice.
	var filters [][][]byte
	if len(addresses) > 0 {
		filter := make([][]byte, len(addresses))
		for i, address := range addresses {
			filter[i] = address.Bytes()
		}
		filters = append(filters, filter)
	}
	for _, topicList := range topics {
		filter := make([][]byte, len(topicList))
		for i, topic := range topicList {
			filter[i] = topic.Bytes()
		}
		filters = append(filters, filter)
	}
	size, _ := sys.backend.BloomStatus()

	// Create a generic filter and convert it into a range filter
	filter := newFilter(sys, addresses, topics)

	filter.matcher = bloombits.NewMatcher(size, filters)
	filter.begin = begin
	filter.end = end
	filter.rangeLimit = rangeLimit

	return filter
}

// NewBlockFilter creates a new filter which directly inspects the contents of
// a block to figure out whether it is interesting or not.
func (sys *FilterSystem) NewBlockFilter(block common.Hash512, addresses []common.Address, topics [][]common.LogTopic) *Filter {
	// Create a generic filter and convert it into a block filter
	filter := newFilter(sys, addresses, topics)
	filter.block = &block
	return filter
}

// NewTransactionFilter creates a block filter restricted to one transaction.
// Query limits apply only to the selected transaction's logs.
func (sys *FilterSystem) NewTransactionFilter(block common.Hash512, index uint64) *Filter {
	filter := sys.NewBlockFilter(block, nil, nil)
	filter.txIndex = &index
	return filter
}

// newFilter creates a generic filter that can either filter based on a block hash,
// or based on range queries. The search criteria needs to be explicitly set.
func newFilter(sys *FilterSystem, addresses []common.Address, topics [][]common.LogTopic) *Filter {
	return &Filter{
		sys:       sys,
		addresses: addresses,
		topics:    topics,
	}
}

// EstimateLogJSONBytes returns a conservative estimate of the JSON-encoded
// size of a single QRL log entry (64-byte address, 64-byte hashes/topics, and
// hex-encoded data).
func EstimateLogJSONBytes(l *types.Log) int {
	const (
		baseOverhead = 576
		topicBytes   = 136
	)
	return baseOverhead + len(l.Topics)*topicBytes + 2*len(l.Data)
}

// Logs searches the blockchain for matching log entries, returning all from the
// first block that contains matches, updating the start of the filter accordingly.
func (f *Filter) Logs(ctx context.Context) ([]*types.Log, error) {
	return f.LogsWithBudget(ctx, nil, nil)
}

// LogsWithBudget optionally reserves work for the resolved block range before
// scanning and charges each matching log before accumulating it. reserveScan
// includes blocks skipped by bloom filtering; singleton filters reserve one block.
// Either callback can abort the scan without returning partial results.
func (f *Filter) LogsWithBudget(ctx context.Context, accept func(*types.Log) error, reserveScan func(uint64) error) ([]*types.Log, error) {
	if err := f.sys.requestLimiter.Acquire(ctx); err != nil {
		return nil, err
	}
	// A request may run several GraphQL fields concurrently. Bound scans as well
	// as requests, and keep this guard for callers without a response scope.
	if f.sys.querySem != nil {
		select {
		case f.sys.querySem <- struct{}{}:
			defer func() { <-f.sys.querySem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	var (
		maxResults = f.sys.cfg.LogMaxResults
		maxBytes   = f.sys.cfg.LogMaxBytes
	)

	// If we're doing singleton block filtering, execute and return
	if f.block != nil {
		if reserveScan != nil {
			if err := reserveScan(1); err != nil {
				return nil, err
			}
		}
		header, err := f.sys.backend.HeaderByHash(ctx, *f.block)
		if err != nil {
			return nil, err
		}
		if header == nil {
			return nil, errUnknownBlock
		}
		logs, err := f.blockLogs(ctx, header)
		if err != nil {
			return nil, err
		}
		if maxResults > 0 && len(logs) > maxResults {
			return nil, limitExceededErr("query returned more than %d results", maxResults)
		}
		if maxBytes > 0 {
			var totalBytes int
			for _, l := range logs {
				totalBytes += EstimateLogJSONBytes(l)
				if totalBytes > maxBytes {
					return nil, limitExceededErr("query response exceeds maximum size of %d bytes", maxBytes)
				}
			}
		}
		if accept != nil {
			for _, log := range logs {
				if err := accept(log); err != nil {
					return nil, err
				}
			}
		}
		return logs, nil
	}

	// Disallow pending logs.
	if f.begin == rpc.PendingBlockNumber.Int64() || f.end == rpc.PendingBlockNumber.Int64() {
		return nil, errPendingLogsUnsupported
	}

	resolveSpecial := func(number int64) (int64, error) {
		var hdr *types.Header
		switch number {
		case rpc.LatestBlockNumber.Int64(), rpc.PendingBlockNumber.Int64():
			// we should return head here since we've already captured
			// that we need to get the pending logs in the pending boolean above
			hdr, _ = f.sys.backend.HeaderByNumber(ctx, rpc.LatestBlockNumber)
			if hdr == nil {
				return 0, errors.New("latest header not found")
			}
		case rpc.FinalizedBlockNumber.Int64():
			hdr, _ = f.sys.backend.HeaderByNumber(ctx, rpc.FinalizedBlockNumber)
			if hdr == nil {
				return 0, errors.New("finalized header not found")
			}
		case rpc.SafeBlockNumber.Int64():
			hdr, _ = f.sys.backend.HeaderByNumber(ctx, rpc.SafeBlockNumber)
			if hdr == nil {
				return 0, errors.New("safe header not found")
			}
		default:
			return number, nil
		}
		return hdr.Number.Int64(), nil
	}

	var (
		err       error
		endLatest = f.end == rpc.LatestBlockNumber.Int64()
	)
	// range query need to resolve the special begin/end block number
	if f.begin, err = resolveSpecial(f.begin); err != nil {
		return nil, err
	}
	if f.end, err = resolveSpecial(f.end); err != nil {
		return nil, err
	}
	if f.rangeLimit != 0 && uint64(f.end-f.begin) > f.rangeLimit {
		return nil, invalidParamsErr("exceed maximum block range %d", f.rangeLimit)
	}
	if reserveScan != nil {
		if f.begin < 0 || f.end < f.begin {
			return nil, invalidParamsErr("invalid block range")
		}
		// Convert before adding one so an inclusive range ending at MaxInt64
		// cannot wrap around the work budget.
		if err := reserveScan(uint64(f.end) - uint64(f.begin) + 1); err != nil {
			return nil, err
		}
	}
	// A range whose begin lies after its end is invalid. An end of "latest"
	// is open: a begin beyond the current head still yields no logs.
	if !endLatest && f.begin > f.end {
		return nil, errInvalidBlockRange
	}

	subCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	logChan, errChan := f.rangeLogsAsync(subCtx)
	var (
		logs       []*types.Log
		totalBytes int
	)
	for {
		select {
		case log, ok := <-logChan:
			if !ok {
				return logs, nil
			}
			if maxResults > 0 && len(logs) >= maxResults {
				cancel()
				for range errChan {
				}
				return nil, limitExceededErr("query returned more than %d results", maxResults)
			}
			if maxBytes > 0 {
				totalBytes += EstimateLogJSONBytes(log)
				if totalBytes > maxBytes {
					cancel()
					for range errChan {
					}
					return nil, limitExceededErr("query response exceeds maximum size of %d bytes", maxBytes)
				}
			}
			if accept != nil {
				if err := accept(log); err != nil {
					cancel()
					for range errChan {
					}
					return nil, err
				}
			}
			logs = append(logs, log)
		case err := <-errChan:
			return logs, err
		}
	}
}

// rangeLogsAsync retrieves block-range logs that match the filter criteria asynchronously,
// it creates and returns two channels: one for delivering log data, and one for reporting errors.
func (f *Filter) rangeLogsAsync(ctx context.Context) (chan *types.Log, chan error) {
	var (
		logChan = make(chan *types.Log)
		errChan = make(chan error)
	)

	go func() {
		defer func() {
			close(errChan)
			close(logChan)
		}()

		// Gather all indexed logs, and finish with non indexed ones
		var (
			end            = uint64(f.end)
			size, sections = f.sys.backend.BloomStatus()
			err            error
		)
		if indexed := sections * size; indexed > uint64(f.begin) {
			if indexed > end {
				indexed = end + 1
			}
			if err = f.indexedLogs(ctx, indexed-1, logChan); err != nil {
				errChan <- err
				return
			}
		}

		if err := f.unindexedLogs(ctx, end, logChan); err != nil {
			errChan <- err
			return
		}

		errChan <- nil
	}()

	return logChan, errChan
}

// indexedLogs returns the logs matching the filter criteria based on the bloom
// bits indexed available locally or via the network.
func (f *Filter) indexedLogs(ctx context.Context, end uint64, logChan chan *types.Log) error {
	// Create a matcher session and request servicing from the backend
	matches := make(chan uint64, 64)

	session, err := f.matcher.Start(ctx, uint64(f.begin), end, matches)
	if err != nil {
		return err
	}
	defer session.Close()

	f.sys.backend.ServiceFilter(ctx, session)

	for {
		select {
		case number, ok := <-matches:
			// Abort if all matches have been fulfilled
			if !ok {
				err := session.Error()
				if err == nil {
					f.begin = int64(end) + 1
				}
				return err
			}
			f.begin = int64(number) + 1

			// Retrieve the suggested block and pull any truly matching logs
			header, err := f.sys.backend.HeaderByNumber(ctx, rpc.BlockNumber(number))
			if header == nil || err != nil {
				return err
			}
			found, err := f.checkMatches(ctx, header)
			if err != nil {
				return err
			}
			for _, log := range found {
				select {
				case logChan <- log:
				case <-ctx.Done():
					return ctx.Err()
				}
			}

		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// unindexedLogs returns the logs matching the filter criteria based on raw block
// iteration and bloom matching.
func (f *Filter) unindexedLogs(ctx context.Context, end uint64, logChan chan *types.Log) error {
	for ; f.begin <= int64(end); f.begin++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := f.sys.backend.HeaderByNumber(ctx, rpc.BlockNumber(f.begin))
		if header == nil || err != nil {
			return err
		}
		found, err := f.blockLogs(ctx, header)
		if err != nil {
			return err
		}
		for _, log := range found {
			select {
			case logChan <- log:
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	return nil
}

// blockLogs returns the logs matching the filter criteria within a single block.
func (f *Filter) blockLogs(ctx context.Context, header *types.Header) ([]*types.Log, error) {
	if bloomFilter(header.Bloom, f.addresses, f.topics) {
		return f.checkMatches(ctx, header)
	}
	return nil, nil
}

// checkMatches checks if the receipts belonging to the given header contain any log events that
// match the filter criteria. This function is called when the bloom filter signals a potential match.
func (f *Filter) checkMatches(ctx context.Context, header *types.Header) ([]*types.Log, error) {
	hash := header.Hash()
	// Logs in cache are partially filled with context data
	// such as tx index, block hash, etc.
	// Notably tx hash is NOT filled in because it needs
	// access to block body data.
	cached, err := f.sys.cachedLogElem(ctx, hash, header.Number.Uint64())
	if err != nil {
		return nil, err
	}
	logs := cached.logs
	if f.txIndex != nil {
		// Cached logs are ordered by transaction index. Select the transaction
		// before copying logs, deriving transaction hashes or applying limits.
		start := sort.Search(len(logs), func(i int) bool { return uint64(logs[i].TxIndex) >= *f.txIndex })
		end := sort.Search(len(logs), func(i int) bool { return uint64(logs[i].TxIndex) > *f.txIndex })
		logs = logs[start:end]
	}
	logs = filterLogs(logs, nil, nil, f.addresses, f.topics)
	if len(logs) == 0 {
		return nil, nil
	}
	// Most backends will deliver un-derived logs, but check nevertheless.
	if len(logs) > 0 && logs[0].TxHash != (common.Hash512{}) {
		return logs, nil
	}

	body, err := f.sys.cachedGetBody(ctx, cached, hash, header.Number.Uint64())
	if err != nil {
		return nil, err
	}
	for i, log := range logs {
		// Copy log not to modify cache elements
		logcopy := *log
		logcopy.TxHash = body.Transactions[logcopy.TxIndex].Hash()
		logs[i] = &logcopy
	}
	return logs, nil
}

// filterLogs creates a slice of logs matching the given criteria.
func filterLogs(logs []*types.Log, fromBlock, toBlock *big.Int, addresses []common.Address, topics [][]common.LogTopic) []*types.Log {
	check := func(log *types.Log) bool {
		if fromBlock != nil && fromBlock.Int64() >= 0 && fromBlock.Uint64() > log.BlockNumber {
			return false
		}
		if toBlock != nil && toBlock.Int64() >= 0 && toBlock.Uint64() < log.BlockNumber {
			return false
		}
		if len(addresses) > 0 && !slices.Contains(addresses, log.Address) {
			return false
		}
		// If the to filtered topics is greater than the amount of topics in logs, skip.
		if len(topics) > len(log.Topics) {
			return false
		}
		for i, sub := range topics {
			if len(sub) == 0 {
				continue // empty rule set == wildcard
			}
			if !slices.Contains(sub, log.Topics[i]) {
				return false
			}
		}
		return true
	}
	var ret []*types.Log
	for _, log := range logs {
		if check(log) {
			ret = append(ret, log)
		}
	}
	return ret
}

func bloomFilter(bloom types.Bloom, addresses []common.Address, topics [][]common.LogTopic) bool {
	if len(addresses) > 0 {
		var included bool
		for _, addr := range addresses {
			if types.BloomLookup(bloom, addr) {
				included = true
				break
			}
		}
		if !included {
			return false
		}
	}

	for _, sub := range topics {
		included := len(sub) == 0 // empty rule set == wildcard
		for _, topic := range sub {
			if types.BloomLookup(bloom, topic) {
				included = true
				break
			}
		}
		if !included {
			return false
		}
	}
	return true
}

// ReceiptWithTx contains a receipt and its corresponding transaction
type ReceiptWithTx struct {
	Receipt     *types.Receipt
	Transaction *types.Transaction
}

// filterReceipts returns the receipts matching the given criteria
// In addition to returning receipts, it also returns the corresponding transactions.
// This is because receipts only contain low-level data, while user-facing data
// may require additional information from the Transaction.
func filterReceipts(txHashes []common.Hash512, ev core.ChainEvent) []*ReceiptWithTx {
	var ret []*ReceiptWithTx

	receipts := ev.Receipts
	txs := ev.Transactions

	if len(receipts) != len(txs) {
		log.Warn("Receipts and transactions length mismatch", "receipts", len(receipts), "transactions", len(txs))
		return ret
	}

	if len(txHashes) == 0 {
		// No filter, send all receipts with their transactions.
		ret = make([]*ReceiptWithTx, len(receipts))
		for i, receipt := range receipts {
			ret[i] = &ReceiptWithTx{
				Receipt:     receipt,
				Transaction: txs[i],
			}
		}
	} else if len(txHashes) == 1 {
		// Filter by single transaction hash.
		// This is a common case, so we distinguish it from filtering by multiple tx hashes and made a small optimization.
		for i, receipt := range receipts {
			if receipt.TxHash == txHashes[0] {
				ret = append(ret, &ReceiptWithTx{
					Receipt:     receipt,
					Transaction: txs[i],
				})
				break
			}
		}
	} else {
		// Filter by multiple transaction hashes.
		txHashMap := make(map[common.Hash512]bool, len(txHashes))
		for _, hash := range txHashes {
			txHashMap[hash] = true
		}

		for i, receipt := range receipts {
			if txHashMap[receipt.TxHash] {
				ret = append(ret, &ReceiptWithTx{
					Receipt:     receipt,
					Transaction: txs[i],
				})

				// Early exit if all receipts are found
				if len(ret) == len(txHashes) {
					break
				}
			}
		}
	}

	return ret
}
