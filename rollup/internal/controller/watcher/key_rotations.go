package watcher

import (
	"context"
	"fmt"

	"github.com/scroll-tech/da-codec/encoding"
	"github.com/scroll-tech/go-ethereum/common/hexutil"
	"github.com/scroll-tech/go-ethereum/core/types"
	"github.com/scroll-tech/go-ethereum/rpc"

	"scroll-tech/rollup/internal/orm"
)

// KeyRotations reads the encryption key rotations from l2geth (scroll_getEncryptionKeys): the key
// schedule l2geth builds blocks with.
//
// The prover proves a chunk with one key, and every chunk of a bundle with the same key: the
// key in force at the bundle's last L1 message. So in validium mode no chunk, batch or bundle
// may hold L1 messages from both sides of a rotation (VALIDIUM.md, Keys).
type KeyRotations struct {
	client *rpc.Client
}

// NewKeyRotations reads rotations through an l2geth RPC client.
func NewKeyRotations(client *rpc.Client) *KeyRotations {
	return &KeyRotations{client: client}
}

// Boundaries returns the first L1 message index of each key after key 0.
func (k *KeyRotations) Boundaries(ctx context.Context) ([]uint64, error) {
	var keys []struct {
		KeyID    hexutil.Uint64 `json:"keyId"`
		MsgIndex hexutil.Uint64 `json:"msgIndex"`
	}
	if err := k.client.CallContext(ctx, &keys, "scroll_getEncryptionKeys"); err != nil {
		return nil, fmt.Errorf("scroll_getEncryptionKeys: %w", err)
	}
	var boundaries []uint64
	for _, key := range keys {
		if key.KeyID > 0 {
			boundaries = append(boundaries, uint64(key.MsgIndex))
		}
	}
	return boundaries, nil
}

// messageRange is the span of L1 message indices in a group of blocks, chunks or batches.
type messageRange struct {
	set         bool
	first, last uint64
}

// add returns the range extended by the messages first..last (count > 0).
func (r messageRange) add(first, last uint64) messageRange {
	if !r.set {
		return messageRange{set: true, first: first, last: last}
	}
	return messageRange{set: true, first: min(r.first, first), last: max(r.last, last)}
}

// crosses reports whether the range holds messages on both sides of a rotation.
func (r messageRange) crosses(boundaries []uint64) bool {
	if !r.set {
		return false
	}
	for _, b := range boundaries {
		if r.first < b && b <= r.last {
			return true
		}
	}
	return false
}

// rotationCut returns the number of leading items whose L1 messages stay on one side of every
// rotation. span returns an item's messages; ok is false for an item without messages.
func rotationCut(n int, boundaries []uint64, span func(i int) (first, last uint64, ok bool)) int {
	var r messageRange
	for i := 0; i < n; i++ {
		first, last, ok := span(i)
		if !ok {
			continue
		}
		next := r.add(first, last)
		if next.crosses(boundaries) {
			return i
		}
		r = next
	}
	return n
}

// blockMessages returns the first and last L1 message index in a block.
func blockMessages(b *encoding.Block) (first, last uint64, ok bool) {
	for _, tx := range b.Transactions {
		if tx.Type != types.L1MessageTxType {
			continue
		}
		if !ok {
			first, ok = tx.Nonce, true
		}
		last = tx.Nonce
	}
	return first, last, ok
}

// chunkMessages returns the first and last L1 message index in a chunk.
func chunkMessages(c *orm.Chunk) (first, last uint64, ok bool) {
	if c.TotalL1MessagesPoppedInChunk == 0 {
		return 0, 0, false
	}
	return c.TotalL1MessagesPoppedBefore, c.TotalL1MessagesPoppedBefore + uint64(c.TotalL1MessagesPoppedInChunk) - 1, true
}
