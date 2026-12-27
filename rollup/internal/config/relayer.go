package config

import (
	"github.com/scroll-tech/go-ethereum/common"
	"github.com/scroll-tech/go-ethereum/rpc"
)

// SenderConfig The config for transaction sender
type SenderConfig struct {
	// The RPC endpoint of the ethereum or scroll public node (for backward compatibility).
	// If WriteEndpoints is specified, this endpoint will be used only for reading.
	// If WriteEndpoints is empty, this endpoint will be used for both reading and writing.
	Endpoint string `json:"endpoint"`
	// The RPC endpoints to send transactions to (optional).
	// If specified, transactions will be sent to all these endpoints in parallel.
	// If empty, transactions will be sent to the Endpoint.
	WriteEndpoints []string `json:"write_endpoints,omitempty"`
	// The time to trigger check pending txs in sender.
	CheckPendingTime uint64 `json:"check_pending_time"`
	// The number of blocks to wait to escalate increase gas price of the transaction.
	EscalateBlocks uint64 `json:"escalate_blocks"`
	// The gap number between a block be confirmed and the latest block.
	Confirmations rpc.BlockNumber `json:"confirmations"`
	// The numerator of gas price escalate multiple.
	EscalateMultipleNum uint64 `json:"escalate_multiple_num"`
	// The denominator of gas price escalate multiple.
	EscalateMultipleDen uint64 `json:"escalate_multiple_den"`
	// The maximum gas price can be used to send transaction.
	MaxGasPrice uint64 `json:"max_gas_price"`
	// The minimum gas tip can be used to send transaction.
	MinGasTip uint64 `json:"min_gas_tip"`
	// The maximum blob gas price can be used to send transaction.
	MaxBlobGasPrice uint64 `json:"max_blob_gas_price"`
	// The transaction type to use: LegacyTx, DynamicFeeTx, BlobTx
	TxType string `json:"tx_type"`
	// The maximum number of pending blob-carrying transactions
	MaxPendingBlobTxs int64 `json:"max_pending_blob_txs"`
	// The timestamp of the Ethereum Fusaka upgrade in seconds since epoch.
	FusakaTimestamp uint64 `json:"fusaka_timestamp"`
	// ChainNonceOnly initializes the sender nonce from the chain pending nonce only,
	// ignoring stale pending_transaction rows in the database.
	// Useful for shadow-fork testing against a DB imported from production.
	// Defaults to false (nonce = max(db nonce + 1, chain pending nonce)).
	ChainNonceOnly bool `json:"chain_nonce_only"`
}

type BatchSubmission struct {
	// The minimum number of batches to submit in a single transaction.
	MinBatches int `json:"min_batches"`
	// The maximum number of batches to submit in a single transaction.
	MaxBatches int `json:"max_batches"`
	// The time in seconds after which a batch is considered stale and should be submitted ignoring the min batch count.
	TimeoutSec int64 `json:"timeout"`
	// The maximum number of pending batches to keep in the backlog.
	BacklogMax int64 `json:"backlog_max"`
	// BlobFeeTolerance is the absolute tolerance (in wei) added to the target blob fee.
	// If the current fee is below target + tolerance, we proceed with submission.
	// This prevents skipping submission when the price difference is negligible.
	BlobFeeTolerance uint64 `json:"blob_fee_tolerance"`
}

// ChainMonitor this config is used to get batch status from chain_monitor API.
type ChainMonitor struct {
	Enabled  bool   `json:"enabled"`
	TimeOut  int    `json:"timeout"`
	TryTimes int    `json:"try_times"`
	BaseURL  string `json:"base_url"`
}

// RelayerConfig loads relayer configuration items.
// What we need to pay attention to is that
type RelayerConfig struct {
	// ValidiumMode indicates if the relayer is in validium mode.
	// A validium chain is an existing rollup chain whose rollup contract has been migrated to
	// ScrollChainValidiumV2 at some batch height. Enable this flag only after the on-chain
	// migration: all batches proposed from then on are committed and finalized via the validium
	// contract methods, while pre-migration batches (including genesis) keep the rollup encoding.
	// TODO: once the migration is complete and stable, validium becomes the only mode, so this
	// flag and the rollup-only code paths can be removed.
	ValidiumMode bool `json:"validium_mode"`
	// RollupContractAddress store the rollup contract address.
	RollupContractAddress common.Address `json:"rollup_contract_address,omitempty"`
	// GasPriceOracleContractAddress store the scroll messenger contract address.
	GasPriceOracleContractAddress common.Address `json:"gas_price_oracle_contract_address"`
	// sender config
	SenderConfig *SenderConfig `json:"sender_config"`
	// Config for batch submission
	BatchSubmission *BatchSubmission `json:"batch_submission"`
	// gas oracle config
	GasOracleConfig *GasOracleConfig `json:"gas_oracle_config"`
	// ChainMonitor config of monitoring service
	ChainMonitor *ChainMonitor `json:"chain_monitor"`

	// Configs of transaction signers (GasOracle, Commit, Finalize)
	GasOracleSenderSignerConfig *SignerConfig `json:"gas_oracle_sender_signer_config"`
	CommitSenderSignerConfig    *SignerConfig `json:"commit_sender_signer_config"`
	FinalizeSenderSignerConfig  *SignerConfig `json:"finalize_sender_signer_config"`

	// Indicates if bypass features specific to testing environments are enabled.
	EnableTestEnvBypassFeatures bool `json:"enable_test_env_bypass_features"`
	// The timeout in seconds for finalizing a bundle without proof, only used when EnableTestEnvBypassFeatures is true.
	FinalizeBundleWithoutProofTimeoutSec uint64 `json:"finalize_bundle_without_proof_timeout_sec"`
}

// AlternativeGasTokenConfig The configuration for handling token exchange rates when updating the gas price oracle.
type AlternativeGasTokenConfig struct {
	Enabled           bool    `json:"enabled"`
	Mode              string  `json:"mode"`
	FixedExchangeRate float64 `json:"fixed_exchange_rate"` // fixed exchange rate of L2 gas token / L1 gas token
	TokenSymbolPair   string  `json:"token_symbol_pair"`   // The pair should be L2 gas token symbol + L1 gas token symbol
}

// GasOracleConfig The config for updating gas price oracle.
type GasOracleConfig struct {
	// MinGasPrice store the minimum gas price to set.
	MinGasPrice uint64 `json:"min_gas_price"`
	// GasPriceDiff is the minimum percentage of gas price difference to update gas oracle.
	GasPriceDiff uint64 `json:"gas_price_diff"`
	// AlternativeGasTokenConfig The configuration for handling token exchange rates when updating the gas price oracle.
	AlternativeGasTokenConfig *AlternativeGasTokenConfig `json:"alternative_gas_token_config"`

	// CheckCommittedBatchesWindowMinutes the time frame to check if we committed batches to decide to update gas oracle or not in minutes
	CheckCommittedBatchesWindowMinutes int    `json:"check_committed_batches_window_minutes"`
	L1BaseFeeDefault                   uint64 `json:"l1_base_fee_default"`
	L1BlobBaseFeeDefault               uint64 `json:"l1_blob_base_fee_default"`

	// Upper limit values for gas oracle updates
	L1BaseFeeLimit     uint64 `json:"l1_base_fee_limit"`
	L1BlobBaseFeeLimit uint64 `json:"l1_blob_base_fee_limit"`

	// L1BlobBaseFeeThreshold the threshold of L1 blob base fee to enter the default gas price mode
	L1BlobBaseFeeThreshold uint64 `json:"l1_blob_base_fee_threshold"`
}

// SignerConfig - config of signer, contains type and config corresponding to type
type SignerConfig struct {
	SignerType             string                  `json:"signer_type"` // type of signer can be PrivateKey, RemoteSigner or AWSKMS
	PrivateKeySignerConfig *PrivateKeySignerConfig `json:"private_key_signer_config"`
	RemoteSignerConfig     *RemoteSignerConfig     `json:"remote_signer_config"`
	AWSKMSSignerConfig     *AWSKMSSignerConfig     `json:"aws_kms_signer_config"`
}

// PrivateKeySignerConfig - config of private signer, contains private key
type PrivateKeySignerConfig struct {
	PrivateKey string `json:"private_key"` // private key of signer in case of PrivateKey signerType
}

// RemoteSignerConfig - config of private signer, contains address and remote URL
type RemoteSignerConfig struct {
	RemoteSignerUrl string `json:"remote_signer_url"` // remote signer url (web3signer) in case of RemoteSigner signerType
	SignerAddress   string `json:"signer_address"`    // address of signer
}

// AWSKMSSignerConfig - config of an AWS KMS backed signer. The private key never
// leaves KMS; the service only requests signatures over transaction hashes.
type AWSKMSSignerConfig struct {
	// KeyID is the KMS key id, alias or ARN of an asymmetric ECC_SECG_P256K1 / SIGN_VERIFY key.
	KeyID string `json:"key_id"`
	// Region is the AWS region of the key. Optional; falls back to the ambient AWS config
	// (AWS_REGION, shared config, instance/IRSA role) when empty, and startup fails if
	// no region resolves from either.
	Region string `json:"region"`
	// SignerAddress is the expected Ethereum address of the key. Required: it is validated
	// against the address derived from the KMS public key at startup so a misconfigured
	// key id fails fast instead of signing from an unexpected account.
	SignerAddress string `json:"signer_address"`
}
