package config

import (
	"github.com/scroll-tech/go-ethereum/rpc"

	"github.com/scroll-tech/go-ethereum/common"
)

// L2Config loads l2geth configuration items.
type L2Config struct {
	// Confirmations block height confirmations number.
	Confirmations rpc.BlockNumber `json:"confirmations"`
	// l2geth node url.
	Endpoint string `json:"endpoint"`
	// The L2MessageQueue contract address deployed on layer 2 chain.
	L2MessageQueueAddress common.Address `json:"l2_message_queue_address"`
	// The WithdrawTrieRootSlot in L2MessageQueue contract.
	WithdrawTrieRootSlot common.Hash `json:"withdraw_trie_root_slot,omitempty"`
	// DisableL2Watcher disables the L2 watcher loop that fetches missing blocks.
	// Useful for shadow-fork testing where the l2_block table is imported/empty and a
	// genesis crawl is undesirable. Defaults to false (watcher enabled).
	DisableL2Watcher bool `json:"disable_l2_watcher"`
	// The relayer config
	RelayerConfig *RelayerConfig `json:"relayer_config"`
	// The chunk_proposer config
	ChunkProposerConfig *ChunkProposerConfig `json:"chunk_proposer_config"`
	// The batch_proposer config
	BatchProposerConfig *BatchProposerConfig `json:"batch_proposer_config"`
	// The bundle_proposer config
	BundleProposerConfig *BundleProposerConfig `json:"bundle_proposer_config"`
	// The blob_uploader config
	BlobUploaderConfig *BlobUploaderConfig `json:"blob_uploader_config"`
	// LastRollupBlock is X, the last L2 block that goes to L1 in a rollup batch (0: none). In
	// rollup mode, the relayer proposes nothing after X and closes the chunk, batch and bundle that
	// end at X at once, while the sequencer keeps producing blocks. After the contract upgrade,
	// restart in validium mode with the same X: the relayer checks that the last rollup batch ends
	// at X in a bundle, then continues from X+1. Validium mode requires X once the database holds
	// a rollup batch after its first batch (genesis).
	LastRollupBlock uint64 `json:"last_rollup_block,omitempty"`
}

// ChunkProposerConfig loads chunk_proposer configuration items.
type ChunkProposerConfig struct {
	ProposeIntervalMilliseconds   uint64 `json:"propose_interval_milliseconds"`
	MaxL2GasPerChunk              uint64 `json:"max_l2_gas_per_chunk"`
	ChunkTimeoutSec               uint64 `json:"chunk_timeout_sec"`
	MaxUncompressedBatchBytesSize uint64 `json:"max_uncompressed_batch_bytes_size"`
	Disable                       bool   `json:"disable"`
}

// BatchProposerConfig loads batch_proposer configuration items.
type BatchProposerConfig struct {
	ProposeIntervalMilliseconds   uint64 `json:"propose_interval_milliseconds"`
	BatchTimeoutSec               uint64 `json:"batch_timeout_sec"`
	MaxChunksPerBatch             int    `json:"max_chunks_per_batch"`
	MaxUncompressedBatchBytesSize uint64 `json:"max_uncompressed_batch_bytes_size"`
	Disable                       bool   `json:"disable"`
}

// BundleProposerConfig loads bundle_proposer configuration items.
type BundleProposerConfig struct {
	MaxBatchNumPerBundle     uint64 `json:"max_batch_num_per_bundle"`
	BundleTimeoutSec         uint64 `json:"bundle_timeout_sec"`
	BundleProposeCooldownSec uint64 `json:"bundle_propose_cooldown_sec"`
	Disable                  bool   `json:"disable"`
}

// BlobUploaderConfig loads blob_uploader configuration items.
type BlobUploaderConfig struct {
	StartBatch  uint64       `json:"start_batch"`
	AWSS3Config *AWSS3Config `json:"aws_s3_config"`
}

// AWSS3Config loads s3_uploader configuration items.
type AWSS3Config struct {
	Bucket    string `json:"bucket"`
	Region    string `json:"region"`
	AccessKey string `json:"access_key"`
	SecretKey string `json:"secret_key"`
}
