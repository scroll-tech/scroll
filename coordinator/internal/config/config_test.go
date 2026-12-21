package config

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestConfig(t *testing.T) {
	configTemplate := `{
		"prover_manager": {
			"provers_per_session": 1,
			"session_attempts": 5,
			"external_prover_threshold": 32,
			"bundle_collection_time_sec": 180,
			"batch_collection_time_sec": 180,
			"chunk_collection_time_sec": 180,
			"verifier": {
				"min_prover_version": "v4.4.45",
				"verifiers": [{
					"assets_path": "assets",
					"fork_name": "galileo"
				}]
			},
			"max_verifier_workers": 4
		},
		"db": {
			"driver_name": "postgres",
			"dsn": "postgres://admin:123456@localhost/test?sslmode=disable",
			"maxOpenNum": 200,
			"maxIdleNum": 20
		},
		"l2": {
			"chain_id": 111,
			"validium_mode": false
		},
 		"auth": {
			"secret": "prover secret key",
			"challenge_expire_duration_sec": 3600,
			"login_expire_duration_sec": 3600
  		},
    	"sequencer": {
     		"decryption_keys": ["sequencer decryption key"]
     	}
	}`

	t.Run("Success Case", func(t *testing.T) {
		tmpFile, err := os.CreateTemp("", "example")
		assert.NoError(t, err)
		defer func() {
			assert.NoError(t, tmpFile.Close())
			assert.NoError(t, os.Remove(tmpFile.Name()))
		}()
		_, err = tmpFile.WriteString(configTemplate)
		assert.NoError(t, err)

		cfg, err := NewConfig(tmpFile.Name())
		assert.NoError(t, err)

		data, err := json.Marshal(cfg)
		assert.NoError(t, err)
		tmpJSON := fmt.Sprintf("/tmp/%d_config.json", time.Now().Nanosecond())
		defer func() {
			if _, err = os.Stat(tmpJSON); err == nil {
				assert.NoError(t, os.Remove(tmpJSON))
			}
		}()

		assert.NoError(t, os.WriteFile(tmpJSON, data, 0644))

		cfg2, err := NewConfig(tmpJSON)
		assert.NoError(t, err)
		assert.Equal(t, cfg, cfg2)
	})

	t.Run("File Not Found", func(t *testing.T) {
		_, err := NewConfig("non_existent_file.json")
		assert.ErrorIs(t, err, os.ErrNotExist)
	})

	t.Run("Invalid JSON Content", func(t *testing.T) {
		tmpFile, err := os.CreateTemp("", "invalid_json_config.json")
		assert.NoError(t, err)
		defer func() {
			assert.NoError(t, tmpFile.Close())
			assert.NoError(t, os.Remove(tmpFile.Name()))
		}()

		_, err = tmpFile.WriteString("{ invalid_json: ")
		assert.NoError(t, err)

		_, err = NewConfig(tmpFile.Name())
		assert.Error(t, err)
	})
}

func TestSequencerKeys(t *testing.T) {
	write := func(t *testing.T, sequencer string) string {
		path := t.TempDir() + "/config.json"
		assert.NoError(t, os.WriteFile(path, []byte(`{"sequencer": `+sequencer+`}`), 0o600))
		return path
	}

	t.Run("legacy decryption_key", func(t *testing.T) {
		cfg, err := NewConfig(write(t, `{"decryption_key": "aa"}`))
		assert.NoError(t, err)
		assert.Equal(t, []string{"aa"}, cfg.Sequencer.Keys())
	})

	t.Run("both fields", func(t *testing.T) {
		cfg, err := NewConfig(write(t, `{"decryption_keys": ["aa", "bb"], "decryption_key": "cc"}`))
		assert.NoError(t, err)
		assert.Equal(t, []string{"aa", "bb", "cc"}, cfg.Sequencer.Keys())
	})

	t.Run("env overrides", func(t *testing.T) {
		t.Setenv("SCROLL_COORDINATOR_SEQUENCER_DECRYPTION_KEYS", "aa,bb")
		t.Setenv("SCROLL_COORDINATOR_SEQUENCER_DECRYPTION_KEY", "cc")
		cfg, err := NewConfig(write(t, `{"decryption_keys": ["xx"]}`))
		assert.NoError(t, err)
		assert.Equal(t, []string{"aa", "bb", "cc"}, cfg.Sequencer.Keys())
	})
}
