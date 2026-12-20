package provertask

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/scroll-tech/go-ethereum/common/hexutil"
	"github.com/scroll-tech/go-ethereum/crypto"
	"github.com/scroll-tech/go-ethereum/log"
	"github.com/scroll-tech/go-ethereum/rpc"

	"scroll-tech/coordinator/internal/config"
	"scroll-tech/coordinator/internal/orm"
)

// encryptionKey is one entry of l2geth's scroll_getEncryptionKeys.
type encryptionKey struct {
	KeyID    hexutil.Uint64 `json:"keyId"`
	MsgIndex hexutil.Uint64 `json:"msgIndex"`
	Key      hexutil.Bytes  `json:"key"`
}

// decryptionKeys selects the sequencer decryption key of a validium chunk from the key schedule
// that l2geth builds blocks with (scroll_getEncryptionKeys).
type decryptionKeys struct {
	client *rpc.Client
	// private maps a compressed public key (hex) to its private key.
	private map[string][]byte
}

// newDecryptionKeys reads the configured private keys and checks them against l2geth's schedule.
func newDecryptionKeys(cfg *config.Config) (*decryptionKeys, error) {
	if cfg.L2 == nil || cfg.L2.Endpoint == nil {
		return nil, errors.New("validium mode needs the l2geth endpoint")
	}
	if cfg.Sequencer == nil {
		return nil, errors.New("validium mode needs sequencer decryption keys")
	}
	private := map[string][]byte{}
	for i, key := range cfg.Sequencer.DecryptionKeys {
		raw, err := hex.DecodeString(strings.TrimPrefix(key, "0x"))
		if err != nil {
			return nil, fmt.Errorf("decryption key %d: hex: %w", i, err)
		}
		ecdsaKey, err := crypto.ToECDSA(raw)
		if err != nil {
			return nil, fmt.Errorf("decryption key %d: %w", i, err)
		}
		private[hex.EncodeToString(crypto.CompressPubkey(&ecdsaKey.PublicKey))] = raw
	}
	client, err := rpc.Dial(cfg.L2.Endpoint.Url)
	if err != nil {
		return nil, fmt.Errorf("dial l2geth: %w", err)
	}
	k := &decryptionKeys{client: client, private: private}
	keys, err := k.schedule(context.Background())
	if err != nil {
		return nil, err
	}
	log.Info("Validium decryption keys loaded", "configured", k.publicKeys(), "l2geth_keys", len(keys))
	return k, nil
}

// scheduleTimeout bounds each scroll_getEncryptionKeys call: the RPC client has no HTTP timeout,
// and neither the startup context nor the task-assignment context has a deadline.
const scheduleTimeout = 10 * time.Second

// schedule returns l2geth's keys, and fails if any of them has no configured private key.
func (k *decryptionKeys) schedule(ctx context.Context) ([]encryptionKey, error) {
	ctx, cancel := context.WithTimeout(ctx, scheduleTimeout)
	defer cancel()
	var keys []encryptionKey
	if err := k.client.CallContext(ctx, &keys, "scroll_getEncryptionKeys"); err != nil {
		return nil, fmt.Errorf("scroll_getEncryptionKeys: %w", err)
	}
	var missing []encryptionKey
	for _, key := range keys {
		if _, ok := k.private[hex.EncodeToString(key.Key)]; !ok {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return nil, &missingKeysError{missing: missing, total: len(keys), configured: k.publicKeys()}
	}
	return keys, nil
}

// publicKeys lists the configured keys by compressed public key, for error messages.
func (k *decryptionKeys) publicKeys() []string {
	out := make([]string, 0, len(k.private))
	for public := range k.private {
		out = append(out, "0x"+public)
	}
	sort.Strings(out)
	return out
}

// missingKeysError reports encryption keys on l2geth without a configured private key.
type missingKeysError struct {
	missing    []encryptionKey
	total      int
	configured []string
}

func (e *missingKeysError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "sequencer.decryption_keys has no private key for %d of the %d encryption keys that l2geth has synced from L1:", len(e.missing), e.total)
	for _, key := range e.missing {
		fmt.Fprintf(&b, " key %d (public key %s, used from L1 message %d);", uint64(key.KeyID), key.Key, uint64(key.MsgIndex))
	}
	fmt.Fprintf(&b, " configured public keys: [%s]. Add the missing private keys to sequencer.decryption_keys and restart the coordinator", strings.Join(e.configured, ", "))
	return b.String()
}

// forChunk returns the private key in force at the chunk's last L1 message, or at the last L1
// message before it: the key that L1 selects for a bundle ending there. Below the first key's
// index (before the validium activation) that is key 0, as on L1.
func (k *decryptionKeys) forChunk(ctx context.Context, chunk *orm.Chunk) ([]byte, error) {
	keys, err := k.schedule(ctx)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, errors.New("l2geth has no encryption key")
	}
	total := chunk.TotalL1MessagesPoppedBefore + chunk.TotalL1MessagesPoppedInChunk
	return k.private[hex.EncodeToString(keyInForce(keys, total).Key)], nil
}

// keyInForce returns the key for a chunk after which total L1 messages are consumed: the newest
// key whose index is at or below the last of them, else key 0.
func keyInForce(keys []encryptionKey, total uint64) encryptionKey {
	selected := keys[0]
	if total == 0 {
		return selected
	}
	for _, key := range keys {
		if uint64(key.MsgIndex) <= total-1 {
			selected = key
		}
	}
	return selected
}
