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

package core

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/big"
	"path/filepath"
	"reflect"
	"strings"

	"github.com/theQRL/go-qrl/common"
	"github.com/theQRL/go-qrl/common/hexutil"
	"github.com/theQRL/go-qrl/common/math"
	"github.com/theQRL/go-qrl/core/rawdb"
	"github.com/theQRL/go-qrl/core/state"
	"github.com/theQRL/go-qrl/core/types"
	"github.com/theQRL/go-qrl/log"
	"github.com/theQRL/go-qrl/params"
	"github.com/theQRL/go-qrl/qrldb"
	"github.com/theQRL/go-qrl/rlp"
	"github.com/theQRL/go-qrl/trie"
	"github.com/theQRL/go-qrl/triedb"
)

//go:generate go run github.com/fjl/gencodec -type Genesis -field-override genesisSpecMarshaling -out gen_genesis.go
//go:generate go run github.com/fjl/gencodec -type GenesisAccount -field-override genesisAccountMarshaling -out gen_genesis_account.go

var errGenesisNoConfig = errors.New("genesis has no chain configuration")
var errGenesisSupply = errors.New("genesis allocation exceeds 105000000 quanta")

// Genesis balances are in planck. Neither the limit nor a running total fits
// in uint64. Check each balance before adding it to prevent negative offsets.
var maxGenesisSupply = new(big.Int).Mul(big.NewInt(105_000_000), big.NewInt(params.Quanta))

func addGenesisBalance(total, balance *big.Int) error {
	if balance == nil {
		return nil // In-memory code-only accounts have zero balance.
	}
	if balance.Sign() < 0 {
		return errors.New("negative genesis balance")
	}
	if total.Add(total, balance).Cmp(maxGenesisSupply) > 0 {
		return errGenesisSupply
	}
	return nil
}

// Genesis specifies the header fields, state of a genesis block. It also defines hard
// fork switch-over blocks through the chain configuration.
type Genesis struct {
	Config    *params.ChainConfig `json:"config"`
	Timestamp uint64              `json:"timestamp"`
	ExtraData []byte              `json:"extraData"`
	GasLimit  uint64              `json:"gasLimit"   gencodec:"required"`
	Mixhash   common.Hash512      `json:"mixHash"`
	Coinbase  common.Address      `json:"coinbase"`
	Alloc     GenesisAlloc        `json:"alloc"      gencodec:"required"`

	// These fields are used for consensus tests. Please don't use them
	// in actual genesis blocks.
	Number     uint64         `json:"number"`
	GasUsed    uint64         `json:"gasUsed"`
	ParentHash common.Hash512 `json:"parentHash"`
	BaseFee    *big.Int       `json:"baseFeePerGas"`

	// Used only during a streamed import; Alloc remains nil in that path.
	stream *streamedGenesis

	// Only the built-in --dev constructor sets this, never JSON or chain ID.
	devFaucet *common.Address
}

func (g *Genesis) validateSupply() error {
	if g.devFaucet != nil && reflect.DeepEqual(g, DeveloperGenesisBlock(g.GasLimit, *g.devFaucet)) {
		return nil
	}
	var total big.Int
	for _, account := range g.Alloc {
		if err := addGenesisBalance(&total, account.Balance); err != nil {
			return err
		}
	}
	return nil
}

func ReadGenesis(db qrldb.Database) (*Genesis, error) {
	var genesis Genesis
	stored := rawdb.ReadCanonicalHash(db, 0)
	if (stored == common.Hash512{}) {
		return nil, fmt.Errorf("invalid genesis hash in database: %x", stored)
	}
	source, err := rawdb.OpenGenesisJSON(db, stored)
	if err != nil {
		return nil, err
	}
	if source != nil {
		// This API returns an in-memory Genesis. The init and state-recovery
		// paths use the streaming importer instead.
		d := json.NewDecoder(source)
		if err := d.Decode(&genesis); err != nil {
			return nil, err
		}
		if _, err := d.Token(); err != io.EOF {
			return nil, fmt.Errorf("invalid stored genesis ending: %v", err)
		}
	} else {
		blob := rawdb.ReadGenesisStateSpec(db, stored)
		if blob == nil {
			return nil, errors.New("genesis state missing from db")
		}
		if len(blob) != 0 {
			if err := genesis.Alloc.UnmarshalJSON(blob); err != nil {
				return nil, fmt.Errorf("could not unmarshal genesis state json: %s", err)
			}
		}
	}
	genesis.Config = rawdb.ReadChainConfig(db, stored)
	if genesis.Config == nil {
		return nil, errors.New("genesis config missing from db")
	}
	genesisBlock := rawdb.ReadBlock(db, stored, 0)
	if genesisBlock == nil {
		return nil, errors.New("genesis block missing from db")
	}
	genesisHeader := genesisBlock.Header()
	genesis.Timestamp = genesisHeader.Time
	genesis.ExtraData = genesisHeader.Extra
	genesis.GasLimit = genesisHeader.GasLimit
	genesis.Mixhash = genesisHeader.Random
	genesis.Coinbase = genesisHeader.Coinbase
	genesis.BaseFee = genesisHeader.BaseFee

	return &genesis, nil
}

// GenesisAlloc specifies the initial state that is part of the genesis block.
type GenesisAlloc map[common.Address]GenesisAccount

func (ga *GenesisAlloc) UnmarshalJSON(data []byte) error {
	m := make(map[common.Address]GenesisAccount)
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	*ga = make(GenesisAlloc)
	maps.Copy((*ga), m)
	return nil
}

// deriveHash computes the state root according to the genesis specification.
func (ga *GenesisAlloc) deriveHash() (common.Hash512, error) {
	// Create an ephemeral in-memory database for computing hash,
	// all the derived states will be discarded to not pollute disk.
	db := state.NewDatabase(rawdb.NewMemoryDatabase())
	statedb, err := state.New(types.EmptyRootHash, db, nil)
	if err != nil {
		return common.Hash512{}, err
	}
	for addr, account := range *ga {
		if account.Balance != nil {
			statedb.AddBalance(addr, account.Balance)
		}
		statedb.SetCode(addr, account.Code)
		statedb.SetNonce(addr, account.Nonce)
		for key, value := range account.Storage {
			statedb.SetState(addr, key, value)
		}
	}
	return statedb.Commit(0, false)
}

// flush is very similar with deriveHash, but the main difference is
// all the generated states will be persisted into the given database.
// Also, the genesis state specification will be flushed as well.
func (ga *GenesisAlloc) flush(db qrldb.Database, triedb *triedb.Database, blockhash common.Hash512) error {
	statedb, err := state.New(types.EmptyRootHash, state.NewDatabaseWithNodeDB(db, triedb), nil)
	if err != nil {
		return err
	}
	for addr, account := range *ga {
		if account.Balance != nil {
			statedb.AddBalance(addr, account.Balance)
		}
		statedb.SetCode(addr, account.Code)
		statedb.SetNonce(addr, account.Nonce)
		for key, value := range account.Storage {
			statedb.SetState(addr, key, value)
		}
	}
	root, err := statedb.Commit(0, false)
	if err != nil {
		return err
	}
	// Commit newly generated states into disk if it's not empty.
	if root != types.EmptyRootHash {
		if err := triedb.Commit(root, true); err != nil {
			return err
		}
	}
	// Marshal the genesis state specification and persist.
	blob, err := json.Marshal(ga)
	if err != nil {
		return err
	}
	rawdb.WriteGenesisStateSpec(db, blockhash, blob)
	return nil
}

// CommitGenesisState loads the stored genesis state with the given block
// hash and commits it into the provided trie database.
func CommitGenesisState(db qrldb.Database, triedb *triedb.Database, blockhash common.Hash512) error {
	source, err := rawdb.OpenGenesisJSON(db, blockhash)
	if err != nil {
		return err
	}
	if source != nil {
		var workDir string
		if ancient, err := db.AncientDatadir(); err == nil && ancient != "" {
			workDir = filepath.Dir(ancient)
		}
		g, err := prepareGenesisJSON(source, workDir, triedb.Scheme(), triedb.PreimagesEnabled())
		if err != nil {
			return err
		}
		defer g.stream.close()
		if hash := g.ToBlock().Hash(); hash != blockhash {
			return &GenesisMismatchError{Stored: blockhash, New: hash}
		}
		return g.stream.flush(db, triedb, blockhash)
	}
	var alloc GenesisAlloc
	blob := rawdb.ReadGenesisStateSpec(db, blockhash)
	if len(blob) != 0 {
		if err := alloc.UnmarshalJSON(blob); err != nil {
			return err
		}
	} else {
		// Genesis allocation is missing and there are several possibilities:
		// the node is legacy which doesn't persist the genesis allocation or
		// the persisted allocation is just lost.
		// - supported networks(mainnet, testnets), recover with defined allocations
		// - private network, can't recover
		var genesis *Genesis
		switch blockhash {
		case params.MainnetGenesisHash:
			genesis = DefaultGenesisBlock()
		case params.BetaNetGenesisHash:
			genesis = DefaultBetaNetGenesisBlock()
		}
		if genesis != nil {
			alloc = genesis.Alloc
		} else {
			return errors.New("not found")
		}
	}
	if err := (&Genesis{Alloc: alloc}).validateSupply(); err != nil && !storedDeveloperGenesis(db, blockhash, alloc) {
		return err
	}
	return alloc.flush(db, triedb, blockhash)
}

// The private faucet marker isn't serialized. On database recovery require
// the exact built-in allocation and header, including the original gas limit.
func storedDeveloperGenesis(db qrldb.Database, hash common.Hash512, alloc GenesisAlloc) bool {
	cfg := rawdb.ReadChainConfig(db, hash)
	if !reflect.DeepEqual(cfg, params.AllDevChainProtocolChanges) {
		return false
	}
	header := rawdb.ReadHeader(db, hash, 0)
	if header == nil {
		return false
	}
	for addr, account := range alloc {
		if account.Balance != nil && account.Balance.Cmp(maxGenesisSupply) > 0 {
			dev := DeveloperGenesisBlock(header.GasLimit, addr)
			return reflect.DeepEqual(dev.Alloc, alloc) && dev.ToBlock().Hash() == hash
		}
	}
	return false
}

// GenesisAccount is an account in the state of the genesis block.
type GenesisAccount struct {
	Code    []byte                                   `json:"code,omitempty"`
	Storage map[common.Hash512]common.StorageValue64 `json:"storage,omitempty"`
	Balance *big.Int                                 `json:"balance" gencodec:"required"`
	Nonce   uint64                                   `json:"nonce,omitempty"`
	Seed    []byte                                   `json:"seed,omitempty"` // for tests
}

// field type overrides for gencodec
type genesisSpecMarshaling struct {
	Timestamp math.HexOrDecimal64
	ExtraData hexutil.Bytes
	GasLimit  math.HexOrDecimal64
	GasUsed   math.HexOrDecimal64
	Number    math.HexOrDecimal64
	Alloc     map[common.Address]GenesisAccount
	BaseFee   *math.HexOrDecimal256
}

type genesisAccountMarshaling struct {
	Code    hexutil.Bytes
	Balance *math.HexOrDecimal256
	Nonce   math.HexOrDecimal64
	Storage map[storageJSON]storageValue64JSON
	Seed    hexutil.Bytes
}

// storageJSON represents a 512-bit byte array (storage key) that allows less
// than 512 bits when unmarshaling from hex.
type storageJSON common.StorageKey

func (h *storageJSON) UnmarshalText(text []byte) error {
	text = bytes.TrimPrefix(text, []byte("0x"))
	if len(text) > 128 {
		return fmt.Errorf("too many hex characters in storage key %q", text)
	}
	offset := len(h) - len(text)/2 // pad on the left
	if _, err := hex.Decode(h[offset:], text); err != nil {
		return fmt.Errorf("invalid hex storage key %q", text)
	}
	return nil
}

func (h storageJSON) MarshalText() ([]byte, error) {
	return hexutil.Bytes(h[:]).MarshalText()
}

// storageValue64JSON represents a 512-bit byte array (storage value) that
// allows less than 512 bits when unmarshaling from hex.
type storageValue64JSON common.StorageValue64

func (v *storageValue64JSON) UnmarshalText(text []byte) error {
	text = bytes.TrimPrefix(text, []byte("0x"))
	if len(text) > 128 {
		return fmt.Errorf("too many hex characters in storage value %q", text)
	}
	offset := len(v) - len(text)/2 // pad on the left
	if _, err := hex.Decode(v[offset:], text); err != nil {
		return fmt.Errorf("invalid hex storage value %q", text)
	}
	return nil
}

func (v storageValue64JSON) MarshalText() ([]byte, error) {
	return hexutil.Bytes(v[:]).MarshalText()
}

// GenesisMismatchError is raised when trying to overwrite an existing
// genesis block with an incompatible one.
type GenesisMismatchError struct {
	Stored, New common.Hash512
}

func (e *GenesisMismatchError) Error() string {
	return fmt.Sprintf("database contains incompatible genesis (have %x, new %x)", e.Stored, e.New)
}

// SetupGenesisBlock writes or updates the genesis block in db.
// The block that will be used is:
//
//	                     genesis == nil       genesis != nil
//	                  +------------------------------------------
//	db has no genesis |  main-net default  |  genesis
//	db has genesis    |  from DB           |  genesis (if compatible)
//
// The stored chain configuration will be updated if it is compatible (i.e. does not
// specify a fork block below the local head block). In case of a conflict, the
// error is a *params.ConfigCompatError and the new, unwritten config is returned.
//
// The returned chain configuration is never nil.
func SetupGenesisBlock(db qrldb.Database, triedb *triedb.Database, genesis *Genesis) (*params.ChainConfig, common.Hash512, error) {
	return SetupGenesisBlockWithOverride(db, triedb, genesis)
}

// CheckStateFormat rejects databases that are not in the fresh-genesis 512-bit
// state and block hash format. Database versions restarted at 1 with that
// format, so a version above BlockChainVersion is either left over from the
// earlier numbering or was written by a newer release. Neither can be upgraded
// by changing the database version tag.
func CheckStateFormat(db qrldb.Database) error {
	if version := rawdb.ReadDatabaseVersion(db); version != nil && *version > BlockChainVersion {
		return fmt.Errorf("database version %d is not supported, want at most %d; 512-bit state and block hashes require a fresh genesis and chain database", *version, BlockChainVersion)
	}
	if genesis := rawdb.ReadCanonicalHash(db, 0); genesis != (common.Hash512{}) && rawdb.ReadHeader(db, genesis, 0) == nil {
		return errors.New("genesis header is incompatible or corrupt; 512-bit state and block hashes require a fresh genesis and chain database")
	}
	return nil
}

func SetupGenesisBlockWithOverride(db qrldb.Database, triedb *triedb.Database, genesis *Genesis) (*params.ChainConfig, common.Hash512, error) {
	if genesis != nil && genesis.Config == nil {
		return params.AllBeaconProtocolChanges, common.Hash512{}, errGenesisNoConfig
	}
	if err := CheckStateFormat(db); err != nil {
		return params.AllBeaconProtocolChanges, common.Hash512{}, err
	}
	// Just commit the new block if there is no stored genesis block.
	stored := rawdb.ReadCanonicalHash(db, 0)
	if (stored == common.Hash512{}) {
		if genesis == nil {
			log.Info("Writing default main-net genesis block")
			genesis = DefaultGenesisBlock()
		} else {
			log.Info("Writing custom genesis block")
		}
		block, err := genesis.Commit(db, triedb)
		if err != nil {
			return genesis.Config, common.Hash512{}, err
		}
		return genesis.Config, block.Hash(), nil
	}
	if genesis != nil {
		if err := genesis.validateSupply(); err != nil {
			return genesis.Config, common.Hash512{}, err
		}
	}
	// The genesis block is present(perhaps in ancient database) while the
	// state database is not initialized yet. It can happen that the node
	// is initialized with an external ancient store. Commit genesis state
	// in this case.
	header := rawdb.ReadHeader(db, stored, 0)
	if header.Root != types.EmptyRootHash && !triedb.Initialized(header.Root) {
		if genesis == nil {
			genesis = DefaultGenesisBlock()
		}
		// Ensure the stored genesis matches with the given one.
		hash := genesis.ToBlock().Hash()
		if hash != stored {
			return genesis.Config, hash, &GenesisMismatchError{stored, hash}
		}
		block, err := genesis.Commit(db, triedb)
		if err != nil {
			return genesis.Config, hash, err
		}
		return genesis.Config, block.Hash(), nil
	}
	// Check whether the genesis block is already written.
	if genesis != nil {
		hash := genesis.ToBlock().Hash()
		if hash != stored {
			return genesis.Config, hash, &GenesisMismatchError{stored, hash}
		}
	}
	// Get the existing chain configuration.
	newcfg := genesis.configOrDefault(stored)
	if err := newcfg.CheckConfigForkOrder(); err != nil {
		return newcfg, common.Hash512{}, err
	}
	storedcfg := rawdb.ReadChainConfig(db, stored)
	if storedcfg == nil {
		log.Warn("Found genesis block without chain config")
		rawdb.WriteChainConfig(db, stored, newcfg)
		return newcfg, stored, nil
	}
	storedData, _ := json.Marshal(storedcfg)
	// Special case: if a private network is being used (no genesis and also no
	// mainnet hash in the database), we must not apply the `configOrDefault`
	// chain config as that would be AllProtocolChanges (applying any new fork
	// on top of an existing private network genesis block). In that case, only
	// apply the overrides.
	if genesis == nil && stored != params.MainnetGenesisHash {
		newcfg = storedcfg
	}
	// Check config compatibility and write the config. Compatibility errors
	// are returned to the caller unless we're already at block zero.
	head := rawdb.ReadHeadHeader(db)
	if head == nil {
		return newcfg, stored, errors.New("missing head header")
	}
	compatErr := storedcfg.CheckCompatible(newcfg, head.Number.Uint64(), head.Time)
	if compatErr != nil && ((head.Number.Uint64() != 0 && compatErr.RewindToBlock != 0) || (head.Time != 0 && compatErr.RewindToTime != 0)) {
		return newcfg, stored, compatErr
	}
	// Don't overwrite if the old is identical to the new
	if newData, _ := json.Marshal(newcfg); !bytes.Equal(storedData, newData) {
		rawdb.WriteChainConfig(db, stored, newcfg)
	}
	return newcfg, stored, nil
}

// LoadChainConfig loads the stored chain config if it is already present in
// database, otherwise, return the config in the provided genesis specification.
func LoadChainConfig(db qrldb.Database, genesis *Genesis) (*params.ChainConfig, error) {
	// Load the stored chain config from the database. It can be nil
	// in case the database is empty. Notably, we only care about the
	// chain config corresponds to the canonical chain.
	stored := rawdb.ReadCanonicalHash(db, 0)
	if stored != (common.Hash512{}) {
		storedcfg := rawdb.ReadChainConfig(db, stored)
		if storedcfg != nil {
			return storedcfg, nil
		}
	}
	// Load the config from the provided genesis specification
	if genesis != nil {
		// Reject invalid genesis spec without valid chain config
		if genesis.Config == nil {
			return nil, errGenesisNoConfig
		}
		// If the canonical genesis header is present, but the chain
		// config is missing(initialize the empty leveldb with an
		// external ancient chain segment), ensure the provided genesis
		// is matched.
		if stored != (common.Hash512{}) && genesis.ToBlock().Hash() != stored {
			return nil, &GenesisMismatchError{stored, genesis.ToBlock().Hash()}
		}
		return genesis.Config, nil
	}
	// There is no stored chain config and no new config provided,
	// In this case the default chain config(mainnet) will be used
	return params.MainnetChainConfig, nil
}

func (g *Genesis) configOrDefault(ghash common.Hash512) *params.ChainConfig {
	switch {
	case g != nil:
		return g.Config
	case ghash == params.MainnetGenesisHash:
		return params.MainnetChainConfig
	default:
		return params.AllBeaconProtocolChanges
	}
}

// ToBlock returns the genesis block according to genesis specification.
func (g *Genesis) ToBlock() *types.Block {
	var root common.Hash512
	if g.stream != nil {
		root = g.stream.root
	} else {
		var err error
		root, err = g.Alloc.deriveHash()
		if err != nil {
			panic(err)
		}
	}
	head := &types.Header{
		Number:     new(big.Int).SetUint64(g.Number),
		Time:       g.Timestamp,
		ParentHash: g.ParentHash,
		Extra:      g.ExtraData,
		GasLimit:   g.GasLimit,
		GasUsed:    g.GasUsed,
		BaseFee:    g.BaseFee,
		Random:     g.Mixhash,
		Coinbase:   g.Coinbase,
		Root:       root,
	}
	if g.GasLimit == 0 {
		head.GasLimit = params.GenesisGasLimit
	}
	if g.Config != nil {
		if g.BaseFee != nil {
			head.BaseFee = g.BaseFee
		} else {
			head.BaseFee = new(big.Int).SetUint64(params.InitialBaseFee)
		}
	}
	var withdrawals []*types.Withdrawal
	if conf := g.Config; conf != nil {
		head.WithdrawalsHash = types.EmptyWithdrawalsHash
		withdrawals = make([]*types.Withdrawal, 0)
	}
	return types.NewBlock(head, &types.Body{Withdrawals: withdrawals}, nil, trie.NewStackTrie(nil))
}

// Commit writes the block and state of a genesis specification to the database.
// The block is committed as the canonical head block.
func (g *Genesis) Commit(db qrldb.Database, triedb *triedb.Database) (*types.Block, error) {
	if err := g.validateSupply(); err != nil {
		return nil, err
	}
	block := g.ToBlock()
	if block.Number().Sign() != 0 {
		return nil, errors.New("can't commit genesis block with number > 0")
	}
	config := g.Config
	if config == nil {
		config = params.AllBeaconProtocolChanges
	}
	if err := config.CheckConfigForkOrder(); err != nil {
		return nil, err
	}
	// All the checks has passed, flush the states derived from the genesis
	// specification as well as the specification itself into the provided
	// database.
	if g.stream != nil {
		if err := g.stream.flush(db, triedb, block.Hash()); err != nil {
			return nil, err
		}
	} else {
		if err := g.Alloc.flush(db, triedb, block.Hash()); err != nil {
			return nil, err
		}
	}
	// Publish the block, heads and configuration together only after state and
	// the complete recovery source have been written successfully.
	batch := db.NewBatch()
	rawdb.WriteBlock(batch, block)
	rawdb.WriteReceipts(batch, block.Hash(), block.NumberU64(), nil)
	rawdb.WriteCanonicalHash(batch, block.Hash(), block.NumberU64())
	rawdb.WriteHeadBlockHash(batch, block.Hash())
	rawdb.WriteHeadFastBlockHash(batch, block.Hash())
	rawdb.WriteHeadHeaderHash(batch, block.Hash())
	rawdb.WriteChainConfig(batch, block.Hash(), config)
	if err := batch.Write(); err != nil {
		return nil, err
	}
	return block, nil
}

// MustCommit writes the genesis block and state to db, panicking on error.
// The block is committed as the canonical head block.
func (g *Genesis) MustCommit(db qrldb.Database, triedb *triedb.Database) *types.Block {
	block, err := g.Commit(db, triedb)
	if err != nil {
		panic(err)
	}
	return block
}

// TODO(now.youtrack.cloud/issue/TGZ-16)
// DefaultGenesisBlock returns the QRL main net genesis block.
func DefaultGenesisBlock() *Genesis {
	return &Genesis{
		Config:    params.MainnetChainConfig,
		ExtraData: hexutil.MustDecode("0x11bbe8db4e347b4e8c937c1c8370e4b5ed33adb3db69cbdb7a38e1e50b1b82fa"),
		GasLimit:  5000,
		Alloc:     decodePrealloc(mainnetAllocData),
	}
}

// DefaultBetaNetGenesisBlock returns the BetaNet network genesis block.
func DefaultBetaNetGenesisBlock() *Genesis {
	return &Genesis{
		Config:    params.BetaNetChainConfig,
		ExtraData: []byte("BetaNet, Zond, XMSS, Dilithium!!"),
		GasLimit:  0x1c9c380,
		Timestamp: 1705841668,
		Alloc:     decodePreallocWithContractCode(betaNetAllocData),
	}
}

// DefaultTestnetGenesisBlock returns the BetaNet network genesis block.
func DefaultTestnetGenesisBlock() *Genesis {
	return &Genesis{
		Config:    params.TestnetChainConfig,
		ExtraData: hexutil.MustDecode("0x0000000000000000000000000000000000000000000000000000000000000000"),
		GasLimit:  0x1312d00,
		Timestamp: 1775003316,
		Alloc:     decodePrealloc(testnetAllocData),
	}
}

// DeveloperGenesisBlock returns the 'gqrl --dev' genesis block.
func DeveloperGenesisBlock(gasLimit uint64, faucet common.Address) *Genesis {
	// Override the default period to the user requested one
	config := *params.AllDevChainProtocolChanges

	// Assemble and return the genesis with the precompiles and faucet pre-funded
	return &Genesis{
		devFaucet: &faucet,
		Config:    &config,
		GasLimit:  gasLimit,
		BaseFee:   big.NewInt(params.InitialBaseFee),
		Alloc: map[common.Address]GenesisAccount{
			common.BytesToAddress([]byte{1}): {Balance: big.NewInt(1)}, // DepositRoot
			common.BytesToAddress([]byte{2}): {Balance: big.NewInt(1)}, // SHA256
			common.BytesToAddress([]byte{3}): {Balance: big.NewInt(1)}, // MLDSA87Verify
			common.BytesToAddress([]byte{4}): {Balance: big.NewInt(1)}, // Identity
			common.BytesToAddress([]byte{5}): {Balance: big.NewInt(1)}, // ModExp
			common.BytesToAddress([]byte{6}): {Balance: big.NewInt(1)}, // SHAKE256
			common.BytesToAddress([]byte{7}): {Balance: big.NewInt(1)}, // XMSSVerify
			common.BytesToAddress([]byte{8}): {Balance: big.NewInt(1)}, // SHA512
			faucet:                           {Balance: new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(9))},
		},
	}
}

func decodePrealloc(data string) GenesisAlloc {
	// Prealloc data was encoded with 32-byte storage values; decode into
	// byte slices and zero-extend to the 64-byte StorageValue64 width.
	var p []struct {
		Addr    *big.Int
		Balance *big.Int
		Misc    *struct {
			Nonce uint64
			Code  []byte
			Slots []struct {
				Key common.StorageKey
				Val []byte
			}
		} `rlp:"optional"`
	}
	if err := rlp.NewStream(strings.NewReader(data), 0).Decode(&p); err != nil {
		panic(err)
	}
	ga := make(GenesisAlloc, len(p))
	for _, account := range p {
		acc := GenesisAccount{Balance: account.Balance}
		if account.Misc != nil {
			acc.Nonce = account.Misc.Nonce
			acc.Code = account.Misc.Code

			acc.Storage = make(map[common.StorageKey]common.StorageValue64)
			for _, slot := range account.Misc.Slots {
				acc.Storage[slot.Key] = common.BytesToStorageValue64(slot.Val)
			}
		}
		ga[common.BigToAddress(account.Addr)] = acc
	}
	return ga
}

func decodePreallocWithContractCode(data string) GenesisAlloc {
	var p []struct {
		Addr, Balance *big.Int
		Code          []byte
	}
	if err := rlp.NewStream(strings.NewReader(data), 0).Decode(&p); err != nil {
		panic(err)
	}
	ga := make(GenesisAlloc, len(p))
	for _, account := range p {
		ga[common.BigToAddress(account.Addr)] = GenesisAccount{Balance: account.Balance, Code: account.Code}
	}
	return ga
}
