package dbconn

import (
	"os"
	"path/filepath"
	"testing"
)

func TestInspectSQLite(t *testing.T) {
	name := filepath.Join(t.TempDir(), "shop #1.db")
	db, err := Inspect("sqlite", name)
	if err != nil {
		t.Fatal(err)
	}
	if err = db.Ping(); err == nil {
		t.Fatal("inspection created a missing database")
	}
	db.Close()
	if _, err := os.Stat(name); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	db, err = Open("sqlite", name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("CREATE TABLE shop(id INTEGER PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Inspect("sqlite", name)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err = db.QueryRow("SELECT count(*) FROM sqlite_schema WHERE name = 'shop'").Scan(&count); err != nil || count != 1 {
		t.Fatal(err, count)
	}
	if _, err = db.Exec("INSERT INTO shop VALUES (1)"); err == nil {
		t.Fatal("inspection permitted writes")
	}
}
