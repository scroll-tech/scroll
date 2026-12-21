package watcher

import (
	"context"
	"fmt"
	"time"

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

type encryptionKeyEntry struct {
	KeyID    hexutil.Uint64 `json:"keyId"`
	MsgIndex hexutil.Uint64 `json:"msgIndex"`
}

// keysTimeout bounds each scroll_getEncryptionKeys call: the RPC client has no HTTP timeout.
const keysTimeout = 10 * time.Second

func (k *KeyRotations) keys(ctx context.Context) ([]encryptionKeyEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, keysTimeout)
	defer cancel()
	var keys []encryptionKeyEntry
	if err := k.client.CallContext(ctx, &keys, "scroll_getEncryptionKeys"); err != nil {
		return nil, fmt.Errorf("scroll_getEncryptionKeys: %w", err)
	}
	return keys, nil
}

// count returns the number of encryption keys that l2geth has synced from L1.
func (k *KeyRotations) count(ctx context.Context) (int, error) {
	keys, err := k.keys(ctx)
	return len(keys), err
}

// Boundaries returns the first L1 message index of each key after key 0.
func (k *KeyRotations) Boundaries(ctx context.Context) ([]uint64, error) {
	keys, err := k.keys(ctx)
	if err != nil {
		return nil, err
	}
	var boundaries []uint64
	for _, key := range keys {
		if key.KeyID > 0 {
			boundaries = append(boundaries, uint64(key.MsgIndex))
		}
	}
	return boundaries, nil
}

// keyCut returns the number of leading items that may share one chunk, batch or bundle: only
// the first item may consume the first L1 message under a new key (a rotation index).
// consumed returns the L1 messages that item i consumes: indices before to after-1.
//
// Why this is enough. The coordinator gives a chunk the key in force at its last consumed
// message, and the prover needs one key per chunk, per batch and per bundle. An item's key
// changes only where it consumes a rotation index. With the rotation only in the first item,
// every later item, empty or not, keeps the key of the group. In a chunk, the items are blocks,
// and l2geth never puts messages from both sides of a rotation in one block (see
// blockConsumed): so a chunk never holds both sides either.
func keyCut(n int, rotations []uint64, consumed func(i int) (before, after uint64)) int {
	for i := 1; i < n; i++ {
		before, after := consumed(i)
		for _, r := range rotations {
			if before <= r && r < after {
				return i
			}
		}
	}
	return n
}

// blocksConsumed returns the L1 messages that each block consumes, as [before, after]. It checks
// every block, the first one too: keyCut never inspects the first item.
func blocksConsumed(blocks []*encoding.Block, rotations []uint64) ([][2]uint64, error) {
	out := make([][2]uint64, len(blocks))
	for i, b := range blocks {
		before, after, err := blockConsumed(b, rotations)
		if err != nil {
			return nil, err
		}
		out[i] = [2]uint64{before, after}
	}
	return out, nil
}

// blockConsumed returns the L1 messages that a block consumes. It fails if the block holds
// messages from both sides of a rotation, which l2geth never builds.
func blockConsumed(b *encoding.Block, rotations []uint64) (before, after uint64, err error) {
	first, ok := uint64(0), false
	var last uint64
	for _, tx := range b.Transactions {
		if tx.Type != types.L1MessageTxType {
			continue
		}
		if !ok {
			first, ok = tx.Nonce, true
		}
		last = tx.Nonce
	}
	if !ok {
		return 0, 0, nil
	}
	for _, r := range rotations {
		if first < r && r <= last {
			return 0, 0, fmt.Errorf("block %d holds L1 messages %d to %d, across the key rotation at %d", b.Header.Number.Uint64(), first, last, r)
		}
	}
	return first, last + 1, nil
}

// chunkConsumed returns the L1 messages that a chunk consumes.
func chunkConsumed(c *orm.Chunk) (before, after uint64) {
	return c.TotalL1MessagesPoppedBefore, c.TotalL1MessagesPoppedBefore + c.TotalL1MessagesPoppedInChunk
}
