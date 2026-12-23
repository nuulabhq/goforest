package connect

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"time"

	"github.com/nuulabhq/goforest/postgres"
	"github.com/nuulabhq/goforest/workflow"
)

var prefix = []byte("forest-connect-v1\n")

// OpenEncrypted opens an encrypted file or PostgreSQL snapshot. Existing JSON
// files migrate on the next successful mutation.
func OpenEncrypted(path string, db *postgres.Store, key []byte) (*Manager, error) {
	if len(key) != 32 {
		return nil, errors.New("Connect requires a 32-byte encryption key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	m := NewManager()
	m.aead = aead
	m.database = db
	m.storePath = path
	if db != nil {
		m.storePath = ""
	}
	m.refresh()
	return m, m.LoadError()
}
func (m *Manager) decode(data []byte) error {
	if bytes.HasPrefix(data, prefix) {
		if m.aead == nil {
			return errors.New("encrypted Connect store requires a key")
		}
		var err error
		data, err = m.aead.Open(nil, nil, data[len(prefix):], prefix)
		if err != nil {
			return err
		}
	}
	var snap stateSnapshot
	if len(data) > 0 {
		if err := json.Unmarshal(data, &snap); err != nil {
			return err
		}
	}
	m.connectors = orEmpty(snap.Connectors)
	m.installations = orEmpty(snap.Installations)
	m.links = orEmpty(snap.Links)
	m.triggers = orEmpty(snap.Triggers)
	return nil
}
func (m *Manager) encode() ([]byte, error) {
	data, err := json.MarshalIndent(stateSnapshot{Connectors: m.connectors, Installations: m.installations, Links: m.links, Triggers: m.triggers}, "", "  ")
	if err == nil && m.aead != nil {
		data = m.aead.Seal(bytes.Clone(prefix), nil, data, prefix)
	}
	return data, err
}
func (m *Manager) refreshDB() {
	m.mu.Lock()
	defer m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	data, err := m.database.Load(ctx, "snapshot")
	if err == nil || errors.Is(err, workflow.ErrStateNotFound) {
		err = m.decode(data)
	}
	m.loadErr = err
}
