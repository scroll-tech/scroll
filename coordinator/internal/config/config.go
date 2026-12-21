package config

import (
	"encoding/json"
	"os"
	"path/filepath"

	"scroll-tech/common/database"
	"scroll-tech/common/utils"
)

// ProverManager loads sequencer configuration items.
type ProverManager struct {
	// The amount of provers to pick per proof generation session.
	ProversPerSession uint8 `json:"provers_per_session"`
	// Number of attempts that a session can be retried if previous attempts failed.
	// Currently we only consider proving timeout as failure here.
	SessionAttempts uint8 `json:"session_attempts"`
	// SkipFailedProvers enables filtering based on recent failures of the same task.
	SkipFailedProvers bool `json:"skip_failed_provers"`
	// Threshold for activating the external prover based on unassigned task count.
	ExternalProverThreshold int64 `json:"external_prover_threshold"`
	// Zk verifier config.
	Verifier *VerifierConfig `json:"verifier"`
	// BatchCollectionTimeSec batch Proof collection time (in seconds).
	BatchCollectionTimeSec int `json:"batch_collection_time_sec"`
	// ChunkCollectionTimeSec chunk Proof collection time (in seconds).
	ChunkCollectionTimeSec int `json:"chunk_collection_time_sec"`
	// BundleCollectionTimeSec bundle Proof collection time (in seconds).
	BundleCollectionTimeSec int `json:"bundle_collection_time_sec"`
}

// l2geth client configuration items
type L2Endpoint struct {
	Url string `json:"endpoint"`
}

// L2 loads l2geth configuration items.
type L2 struct {
	// l2geth chain_id.
	ChainID      uint64      `json:"chain_id"`
	Endpoint     *L2Endpoint `json:"l2geth"`
	ValidiumMode bool        `json:"validium_mode"`
}

// Auth provides the auth coordinator
type Auth struct {
	Secret                     string `json:"secret"`
	ChallengeExpireDurationSec int    `json:"challenge_expire_duration_sec"`
	LoginExpireDurationSec     int    `json:"login_expire_duration_sec"`
}

// The sequencer controlled data
type Sequencer struct {
	// DecryptionKeys are the sequencer's private keys (hex). In validium mode every key that l2geth
	// has synced (scroll_getEncryptionKeys) needs its private key here.
	DecryptionKeys []string `json:"decryption_keys"`
	// DecryptionKey is the single-key field of earlier versions. It is still read, as one more key.
	DecryptionKey string `json:"decryption_key"`
}

// Keys returns every configured private key: decryption_keys, then the legacy decryption_key.
func (s *Sequencer) Keys() []string {
	keys := append([]string{}, s.DecryptionKeys...)
	if s.DecryptionKey != "" {
		keys = append(keys, s.DecryptionKey)
	}
	return keys
}

// Config load configuration items.
type Config struct {
	ProverManager *ProverManager   `json:"prover_manager"`
	DB            *database.Config `json:"db"`
	L2            *L2              `json:"l2"`
	Auth          *Auth            `json:"auth"`
	Sequencer     *Sequencer       `json:"sequencer"`
}

// AssetConfig contain assets configurated for each fork, the defaul vkfile name is "OpenVmVk.json".
type AssetConfig struct {
	AssetsPath       string `json:"assets_path"`
	Version          uint8  `json:"version,omitempty"`
	ForkName         string `json:"fork_name"`
	Vkfile           string `json:"vk_file,omitempty"`
	MinProverVersion string `json:"min_prover_version,omitempty"`
	Features         string `json:"features,omitempty"`
}

// VerifierConfig load zk verifier config.
type VerifierConfig struct {
	MinProverVersion string        `json:"min_prover_version"`
	Verifiers        []AssetConfig `json:"verifiers"`
}

// NewConfig returns a new instance of Config.
func NewConfig(file string) (*Config, error) {
	buf, err := os.ReadFile(filepath.Clean(file))
	if err != nil {
		return nil, err
	}

	cfg := &Config{}
	err = json.Unmarshal(buf, cfg)
	if err != nil {
		return nil, err
	}

	// Override config with environment variables
	err = utils.OverrideConfigWithEnv(cfg, "SCROLL_COORDINATOR")
	if err != nil {
		return nil, err
	}

	return cfg, nil
}
