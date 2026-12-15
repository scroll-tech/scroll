package provertask

import (
	"context"
	"encoding/hex"
	"net/http/httptest"
	"testing"

	"github.com/scroll-tech/go-ethereum/crypto"
	"github.com/scroll-tech/go-ethereum/rpc"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestKeyInForce(t *testing.T) {
	// key 0 from the activation at 100, key 1 from 120
	keys := []encryptionKey{{KeyID: 0, MsgIndex: 100}, {KeyID: 1, MsgIndex: 120}}
	for _, c := range []struct {
		total uint64
		want  uint64
	}{
		{0, 0},   // no L1 message yet
		{90, 0},  // before the activation: key 0, as on L1
		{101, 0}, // last message 100
		{120, 0}, // last message 119
		{121, 1}, // last message 120: the rotation
		{500, 1},
	} {
		assert.Equal(t, c.want, uint64(keyInForce(keys, c.total).KeyID), "total %d", c.total)
	}
}

type stubScroll struct{ keys []encryptionKey }

func (s *stubScroll) GetEncryptionKeys() []encryptionKey { return s.keys }

func TestScheduleFailsWithoutPrivateKey(t *testing.T) {
	known, err := crypto.GenerateKey()
	require.NoError(t, err)
	unknown, err := crypto.GenerateKey()
	require.NoError(t, err)

	stub := &stubScroll{keys: []encryptionKey{{KeyID: 0, Key: crypto.CompressPubkey(&known.PublicKey)}}}
	server := rpc.NewServer()
	require.NoError(t, server.RegisterName("scroll", stub))
	httpServer := httptest.NewServer(server)
	defer httpServer.Close()
	client, err := rpc.Dial(httpServer.URL)
	require.NoError(t, err)

	k := &decryptionKeys{client: client, private: map[string][]byte{
		hex.EncodeToString(crypto.CompressPubkey(&known.PublicKey)): crypto.FromECDSA(known),
	}}
	_, err = k.schedule(context.Background())
	require.NoError(t, err)

	stub.keys = append(stub.keys, encryptionKey{KeyID: 1, MsgIndex: 5, Key: crypto.CompressPubkey(&unknown.PublicKey)})
	_, err = k.schedule(context.Background())
	assert.ErrorContains(t, err, "no private key for 1 of the 2 encryption keys")
	assert.ErrorContains(t, err, "key 1 (public key 0x")
	assert.ErrorContains(t, err, "used from L1 message 5")
	t.Log(err)
}
