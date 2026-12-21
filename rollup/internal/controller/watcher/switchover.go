package watcher

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/scroll-tech/go-ethereum"
	"github.com/scroll-tech/go-ethereum/common"
	"github.com/scroll-tech/go-ethereum/crypto"
	"github.com/scroll-tech/go-ethereum/ethclient"
	"github.com/scroll-tech/go-ethereum/log"
	"github.com/scroll-tech/go-ethereum/rpc"
	"gorm.io/gorm"

	"scroll-tech/rollup/internal/orm"
	"scroll-tech/rollup/internal/utils"
)

// The rollup-to-validium switchover without downtime.
//
// The operator picks X, the last L2 block that goes to L1 in a rollup batch, after operation 1
// paused the L1 message queue and L2 included every queued message. With last_rollup_block = X,
// the rollup-mode relayer proposes no chunk after X and closes the chunk, batch and bundle that
// end at X at once. The sequencer keeps producing blocks. After operation 2 (the contract
// upgrade, at any time), the relayer restarts in validium mode on the same database and proposes
// from X+1. It waits until l2geth reports the first encryption key, so it never commits a
// validium batch before the upgrade is final on L1.

// CheckRollupBatchesCommitted fails if a batch proposed in rollup mode is not committed yet. The
// validium relayer cannot commit a rollup header, and it commits the oldest batch first, so that
// batch would block every later one.
func CheckRollupBatchesCommitted(ctx context.Context, db *gorm.DB) error {
	batch, err := orm.NewBatch(db).GetOldestUncommittedBatch(ctx)
	if err != nil {
		return err
	}
	return rollupBatchCommitted(batch)
}

func rollupBatchCommitted(batch *orm.Batch) error {
	if batch == nil || len(batch.BatchHeader) == utils.ValidiumBatchHeaderSize {
		return nil
	}
	return fmt.Errorf("batch %d was proposed in rollup mode and is not committed (rollup status %d): run the relayer in rollup mode until L1 finalizes every batch through X", batch.Index, batch.RollupStatus)
}

// CheckLastRollupCut checks that rollup mode closed its work at X (last) before validium mode
// starts: the last rollup batch ends exactly at block X and is the last batch of a bundle. X is
// required once the database holds a rollup batch after its first batch (genesis). It logs the last rollup and the
// first validium chunk, batch and bundle.
func CheckLastRollupCut(ctx context.Context, db *gorm.DB, last uint64) error {
	batch, err := orm.NewBatch(db).GetLastRollupBatch(ctx)
	if err != nil {
		return err
	}
	if batch == nil {
		if last != 0 {
			return fmt.Errorf("last_rollup_block is %d, but the database holds no rollup batch after its first batch", last)
		}
		log.Info("The database holds no rollup batch after its first batch: validium mode needs no last_rollup_block")
		return nil
	}
	chunk, err := orm.NewChunk(db).GetChunkByIndex(ctx, batch.EndChunkIndex)
	if err != nil {
		return err
	}
	var bundle *orm.Bundle
	if batch.BundleHash != "" {
		if bundle, err = orm.NewBundle(db).GetBundleByHash(ctx, batch.BundleHash); err != nil {
			return err
		}
	}
	if err = lastRollupCut(batch, chunk, bundle, last); err != nil {
		return err
	}
	log.Info("Validium mode starts after the last rollup block", "last_rollup_block", last,
		"last_rollup_chunk", chunk.Index, "last_rollup_batch", batch.Index, "last_rollup_bundle", bundle.Index,
		"first_validium_chunk", chunk.Index+1, "first_validium_batch", batch.Index+1, "first_validium_bundle", bundle.Index+1)
	return nil
}

// lastRollupCut checks the last rollup batch, its end chunk and its bundle (nil if none) against X.
func lastRollupCut(batch *orm.Batch, chunk *orm.Chunk, bundle *orm.Bundle, last uint64) error {
	if last == 0 {
		return fmt.Errorf("the database holds rollup batches up to batch %d: set last_rollup_block to X, the block where rollup mode stopped", batch.Index)
	}
	if chunk == nil {
		return fmt.Errorf("the end chunk %d of the last rollup batch %d is not in the database", batch.EndChunkIndex, batch.Index)
	}
	if chunk.EndBlockNumber < last {
		return fmt.Errorf("the last rollup batch %d ends at block %d, before last_rollup_block %d: run the relayer in rollup mode until it closes the batch and bundle at X", batch.Index, chunk.EndBlockNumber, last)
	}
	if chunk.EndBlockNumber > last {
		return fmt.Errorf("the last rollup batch %d ends at block %d, after last_rollup_block %d: last_rollup_block is not the X that rollup mode stopped at", batch.Index, chunk.EndBlockNumber, last)
	}
	if bundle == nil {
		return fmt.Errorf("the last rollup batch %d, which ends at last_rollup_block %d, is not in a bundle: run the relayer in rollup mode until it closes the bundle at X", batch.Index, last)
	}
	if bundle.EndBatchIndex != batch.Index {
		return fmt.Errorf("bundle %d ends at batch %d, not at the last rollup batch %d", bundle.Index, bundle.EndBatchIndex, batch.Index)
	}
	return nil
}

// cutAtBlock returns the number of leading items that end at or before block last, and whether the
// last of them ends exactly at last. endBlock returns the end block of item i; items are in order.
func cutAtBlock(n int, last uint64, endBlock func(i int) uint64) (cut int, reachesLast bool) {
	for i := 0; i < n; i++ {
		end := endBlock(i)
		if end > last {
			return i, false
		}
		if end == last {
			return i + 1, true
		}
	}
	return n, false
}

var (
	selectorMessageQueuePaused          = crypto.Keccak256([]byte("messageQueuePaused()"))[:4]
	selectorNextCrossDomainMessageIndex = crypto.Keccak256([]byte("nextCrossDomainMessageIndex()"))[:4]
	selectorGetLatestEncryptionKey      = crypto.Keccak256([]byte("getLatestEncryptionKey()"))[:4]
)

// RollupContractMigrated reports whether the L1 rollup contract is already ScrollChainValidiumV2:
// only it answers getLatestEncryptionKey, and only after migrate. A rollup-mode relayer must not
// run then: its commits would revert, and its rollup-encoded batches would block validium mode.
func RollupContractMigrated(ctx context.Context, l1 *ethclient.Client, scrollChain common.Address) (bool, error) {
	out, err := l1.CallContract(ctx, ethereum.CallMsg{To: &scrollChain, Data: selectorGetLatestEncryptionKey}, nil)
	return encryptionKeyAnswerMigrated(scrollChain, out, err)
}

func encryptionKeyAnswerMigrated(scrollChain common.Address, out []byte, err error) (bool, error) {
	switch {
	case err == nil && len(out) >= 64:
		return true, nil // an ABI-encoded (uint256, bytes): the validium contract answered
	case err == nil:
		// The rollup contract reverts on this selector; a short answer means no contract here.
		log.Warn("rollup_contract_address is not ScrollChain: getLatestEncryptionKey returned no key", "address", scrollChain, "bytes", len(out))
		return false, nil
	case strings.Contains(err.Error(), "execution reverted"):
		return false, nil // the rollup contract has no such function
	default:
		return false, fmt.Errorf("ScrollChain.getLatestEncryptionKey: %w", err)
	}
}

// CheckLastRollupBlock checks that block last may be the last rollup block: the L1 message queue
// is paused, and L2 includes every queued L1 message at or before block last.
func CheckLastRollupBlock(ctx context.Context, l1 *ethclient.Client, l2 *rpc.Client, queue common.Address, last uint64) error {
	call := func(selector []byte) ([]byte, error) {
		out, err := l1.CallContract(ctx, ethereum.CallMsg{To: &queue, Data: selector}, nil)
		if err == nil && len(out) != 32 {
			err = fmt.Errorf("unexpected return length %d", len(out))
		}
		return out, err
	}

	paused, err := call(selectorMessageQueuePaused)
	if err != nil {
		return fmt.Errorf("L1MessageQueueV2.messageQueuePaused (needs the operation Q implementation): %w", err)
	}
	if new(big.Int).SetBytes(paused).Sign() == 0 {
		return errors.New("the L1 message queue is not paused: execute operation 1 first")
	}

	next, err := call(selectorNextCrossDomainMessageIndex)
	if err != nil {
		return fmt.Errorf("L1MessageQueueV2.nextCrossDomainMessageIndex: %w", err)
	}
	queued := new(big.Int).SetBytes(next)

	header, err := ethclient.NewClient(l2).HeaderByNumber(ctx, new(big.Int).SetUint64(last))
	if err != nil {
		return fmt.Errorf("L2 block %d: %w", last, err)
	}
	// l2geth returns a plain JSON number here, not a hex string.
	var included *uint64
	hash := header.Hash() //nolint:forbidigo // L2 block: the SDK hashes L2 headers correctly
	if err := l2.CallContext(ctx, &included, "scroll_getFirstQueueIndexNotInL2Block", hash); err != nil {
		return fmt.Errorf("scroll_getFirstQueueIndexNotInL2Block(%d): %w", last, err)
	}
	if included == nil {
		return fmt.Errorf("l2geth has no L1 message index for block %d", last)
	}
	if queued.Cmp(new(big.Int).SetUint64(*included)) != 0 {
		return fmt.Errorf("L2 block %d includes L1 messages up to index %d, but L1 queued up to %s: pick a later block", last, *included, queued)
	}
	return nil
}

// WaitForEncryptionKey blocks until l2geth reports at least one encryption key, so that the
// validium-mode relayer starts only after operation 2 is final on L1.
func WaitForEncryptionKey(ctx context.Context, k *KeyRotations, poll time.Duration) error {
	for {
		n, err := k.count(ctx)
		if err != nil {
			return err
		}
		if n > 0 {
			log.Info("l2geth reports the first encryption key: validium mode starts", "keys", n)
			return nil
		}
		log.Info("Waiting for the first encryption key on l2geth: operation 2 is not final on L1 yet")
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(poll):
		}
	}
}
