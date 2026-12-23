package connect

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestEncryptedSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "connect.json")
	key := bytes.Repeat([]byte{42}, 32)
	m, err := OpenEncrypted(path, nil, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = m.CreateConnector("demo", "private", AuthAPIKey); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte("private")) {
		t.Fatal(err)
	}
	if _, err := OpenEncrypted(path, nil, make([]byte, 32)); err == nil {
		t.Fatal("accepted wrong key")
	}
	m, err = OpenEncrypted(path, nil, key)
	if err != nil || len(m.ListConnectors()) != 1 {
		t.Fatal(err)
	}
}
