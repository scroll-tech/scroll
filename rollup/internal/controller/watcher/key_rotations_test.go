package watcher

import (
	"math/big"
	"testing"

	"github.com/scroll-tech/da-codec/encoding"
	"github.com/scroll-tech/go-ethereum/core/types"
	"github.com/stretchr/testify/assert"
)

func TestKeyCut(t *testing.T) {
	// consumed: messages before to after-1; before == after for an item without messages
	type consumed struct{ before, after uint64 }
	cut := func(rotations []uint64, items ...consumed) int {
		return keyCut(len(items), rotations, func(i int) (uint64, uint64) { return items[i].before, items[i].after })
	}
	empty := func(at uint64) consumed { return consumed{at, at} }

	// no rotation: keep everything
	assert.Equal(t, 3, cut(nil, consumed{0, 5}, empty(5), consumed{5, 9}))
	// messages 10..12 under the old key, then 13.. under the new one: cut before the second item
	assert.Equal(t, 1, cut([]uint64{13}, consumed{10, 13}, consumed{13, 15}))
	// an empty item after the old key's last message keeps the old key: it stays with the items before
	assert.Equal(t, 2, cut([]uint64{13}, consumed{10, 13}, empty(13), consumed{13, 14}, empty(14)))
	// the phase 3 case: key 1 registered at 13 while the queue was paused. Items without messages
	// before the first deposit use the old key and must not share a group with it.
	assert.Equal(t, 2, cut([]uint64{13}, empty(13), empty(13), consumed{13, 20}))
	// the first item may consume the rotation; later items, empty or not, keep its key
	assert.Equal(t, 3, cut([]uint64{13}, consumed{13, 14}, empty(14), consumed{14, 20}))
	// a later rotation after the group, or one before it: no cut
	assert.Equal(t, 2, cut([]uint64{5, 40}, consumed{10, 13}, consumed{13, 31}))
	// two rotations at the same index: one cut
	assert.Equal(t, 1, cut([]uint64{13, 13}, consumed{10, 13}, consumed{13, 14}))
	// a single item always stays, even if it consumes a rotation
	assert.Equal(t, 1, cut([]uint64{13}, consumed{13, 14}))
}

func TestBlockConsumed(t *testing.T) {
	block := func(indices ...uint64) *encoding.Block {
		b := &encoding.Block{Header: &types.Header{Number: big.NewInt(7)}}
		b.Transactions = append(b.Transactions, &types.TransactionData{Type: types.DynamicFeeTxType})
		for _, i := range indices {
			b.Transactions = append(b.Transactions, &types.TransactionData{Type: types.L1MessageTxType, Nonce: i})
		}
		return b
	}
	rotations := []uint64{13}

	before, after, err := blockConsumed(block(), rotations)
	assert.NoError(t, err)
	assert.Equal(t, before, after, "a block without L1 messages consumes nothing")

	before, after, err = blockConsumed(block(10, 11, 12), rotations)
	assert.NoError(t, err)
	assert.Equal(t, [2]uint64{10, 13}, [2]uint64{before, after})

	before, after, err = blockConsumed(block(13, 14), rotations)
	assert.NoError(t, err)
	assert.Equal(t, [2]uint64{13, 15}, [2]uint64{before, after})

	// l2geth never builds this block: fail loudly
	_, _, err = blockConsumed(block(12, 13), rotations)
	assert.ErrorContains(t, err, "across the key rotation at 13")
}

// TestBlocksConsumedChecksFirstBlock: keyCut never inspects the first item, so the check of a block
// that crosses a rotation must not depend on it.
func TestBlocksConsumedChecksFirstBlock(t *testing.T) {
	block := func(indices ...uint64) *encoding.Block {
		b := &encoding.Block{Header: &types.Header{Number: big.NewInt(7)}}
		for _, i := range indices {
			b.Transactions = append(b.Transactions, &types.TransactionData{Type: types.L1MessageTxType, Nonce: i})
		}
		return b
	}
	rotations := []uint64{13}

	_, err := blocksConsumed([]*encoding.Block{block(12, 13)}, rotations)
	assert.ErrorContains(t, err, "across the key rotation at 13")
	_, err = blocksConsumed([]*encoding.Block{block(12, 13), block(14)}, rotations)
	assert.ErrorContains(t, err, "across the key rotation at 13")

	consumed, err := blocksConsumed([]*encoding.Block{block(10, 12), block(), block(13)}, rotations)
	assert.NoError(t, err)
	assert.Equal(t, [][2]uint64{{10, 13}, {0, 0}, {13, 14}}, consumed)
}
