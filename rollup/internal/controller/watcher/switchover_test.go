package watcher

import (
	"errors"
	"testing"

	"github.com/scroll-tech/go-ethereum/common"
	"github.com/stretchr/testify/assert"

	"scroll-tech/common/types"

	"scroll-tech/rollup/internal/orm"
	"scroll-tech/rollup/internal/utils"
)

func TestCutAtBlock(t *testing.T) {
	cut := func(last uint64, ends ...uint64) (int, bool) {
		return cutAtBlock(len(ends), last, func(i int) uint64 { return ends[i] })
	}
	check := func(wantCut int, wantReached bool, last uint64, ends ...uint64) {
		t.Helper()
		gotCut, gotReached := cut(last, ends...)
		assert.Equal(t, wantCut, gotCut)
		assert.Equal(t, wantReached, gotReached)
	}

	// every item ends before X: keep all, wait for more
	check(3, false, 100, 10, 20, 30)
	// an item ends exactly at X: keep up to it, propose now
	check(2, true, 20, 10, 20, 30)
	check(1, true, 10, 10)
	// the next item ends after X (it crosses X): keep the items before it, do not force
	check(1, false, 15, 10, 20)
	// the first item is already after X: keep nothing
	check(0, false, 5, 10, 20)
	// nothing to cut
	check(0, false, 5)
}

func TestRollupBatchCommitted(t *testing.T) {
	assert.NoError(t, rollupBatchCommitted(nil))
	assert.NoError(t, rollupBatchCommitted(&orm.Batch{Index: 5, BatchHeader: make([]byte, utils.ValidiumBatchHeaderSize)}))
	err := rollupBatchCommitted(&orm.Batch{Index: 5, BatchHeader: make([]byte, 73), RollupStatus: int16(types.RollupPending)})
	assert.ErrorContains(t, err, "batch 5 was proposed in rollup mode")
}

func TestEncryptionKeyAnswerMigrated(t *testing.T) {
	addr := common.HexToAddress("0x1")

	migrated, err := encryptionKeyAnswerMigrated(addr, make([]byte, 96), nil)
	assert.NoError(t, err)
	assert.True(t, migrated)

	migrated, err = encryptionKeyAnswerMigrated(addr, nil, errors.New("execution reverted"))
	assert.NoError(t, err)
	assert.False(t, migrated)

	migrated, err = encryptionKeyAnswerMigrated(addr, nil, nil)
	assert.NoError(t, err)
	assert.False(t, migrated)

	_, err = encryptionKeyAnswerMigrated(addr, nil, errors.New("connection refused"))
	assert.ErrorContains(t, err, "connection refused")
}

func TestLastRollupCut(t *testing.T) {
	batch := &orm.Batch{Index: 7, EndChunkIndex: 20}
	chunk := &orm.Chunk{Index: 20, EndBlockNumber: 100}
	bundle := &orm.Bundle{Index: 3, EndBatchIndex: 7}

	assert.NoError(t, lastRollupCut(batch, chunk, bundle, 100))
	assert.ErrorContains(t, lastRollupCut(batch, chunk, bundle, 0), "set last_rollup_block")
	assert.ErrorContains(t, lastRollupCut(batch, nil, bundle, 100), "not in the database")
	assert.ErrorContains(t, lastRollupCut(batch, chunk, bundle, 101), "before last_rollup_block")
	assert.ErrorContains(t, lastRollupCut(batch, chunk, bundle, 99), "after last_rollup_block")
	assert.ErrorContains(t, lastRollupCut(batch, chunk, nil, 100), "is not in a bundle")
	assert.ErrorContains(t, lastRollupCut(batch, chunk, &orm.Bundle{Index: 3, EndBatchIndex: 8}, 100), "not at the last rollup batch")
}
