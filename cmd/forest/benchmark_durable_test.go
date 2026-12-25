package main

import (
	"go/format"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Keep reference implementations out of the CLI binary and the app given to
// the agent. Exercise the starter's actual HTTP adapter in both cases.
func solveDurableBenchmark(t *testing.T, task, app string) {
	t.Helper()
	path := filepath.Join(app, "task.go")
	src, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var at, solution string
	switch task {
	case "migrations":
		at = "func migrateTrails("
		solution = referenceMigration
	case "workflow":
		at = "func enqueue("
		solution = referenceWorkflow
	default:
		t.Fatal("unknown durable benchmark", task)
	}
	before, rest, ok := strings.Cut(string(src), at)
	_, handler, found := strings.Cut(rest, "func handleTask(")
	if !ok || !found {
		t.Fatal("unexpected task template", task)
	}
	if task == "migrations" {
		before = strings.Replace(before, `"encoding/json"`, "\"encoding/json\"\n\"errors\"", 1)
	}
	result, err := format.Source([]byte(before + solution + "\nfunc handleTask(" + handler))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, result, 0644); err != nil {
		t.Fatal(err)
	}
}

const referenceMigration = `func migrateTrails(ctx context.Context, db *sql.DB, verify func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx,nil)
	if err != nil { return err }
	defer tx.Rollback()
	var version int
	if err:=tx.QueryRowContext(ctx,"PRAGMA user_version").Scan(&version); err!=nil {return err}
	switch version {
	case 2: return nil
	case 1:
	default: return errors.New("unknown schema version")
	}
	for _,stmt:=range []string{
		"ALTER TABLE trails RENAME TO legacy_trails",
		"CREATE TABLE parks(code TEXT PRIMARY KEY NOT NULL CHECK(length(code)>0))",
		"INSERT INTO parks(code) SELECT DISTINCT lower(trim(park)) FROM legacy_trails",
		"CREATE TABLE trails(id INTEGER PRIMARY KEY, park_code TEXT NOT NULL REFERENCES parks(code), name TEXT NOT NULL, metres INTEGER NOT NULL CHECK(metres>=0), UNIQUE(park_code,name))",
		"INSERT INTO trails SELECT id,lower(trim(park)),name,km*1000 FROM legacy_trails",
		"DROP TABLE legacy_trails",
		"PRAGMA user_version=2",
	} {
		if _,err:=tx.ExecContext(ctx,stmt);err!=nil{return err}
	}
	if verify!=nil {
		if err:=verify(tx);err!=nil{return err}
	}
	return tx.Commit()
}
`

const referenceWorkflow = `func enqueue(ctx context.Context, src *sql.DB, b booking) error {
	return recordOnce(ctx, src,b, "SELECT seats FROM bookings WHERE id=?", func(tx *sql.Tx) error {
		if _,err:=tx.ExecContext(ctx,"INSERT INTO bookings VALUES(?,?,'pending')",b.ID,b.Seats);err!=nil{return err}
		_,err:=tx.ExecContext(ctx,"INSERT INTO outbox(booking_id) VALUES(?)",b.ID)
		return err
	})
}

func consume(ctx context.Context, dst *sql.DB, b booking) error {
	return recordOnce(ctx, dst,b,"SELECT seats FROM receipts WHERE booking_id=?",func(tx *sql.Tx) error {
		if _,err:=tx.ExecContext(ctx,"INSERT INTO receipts VALUES(?,?)",b.ID,b.Seats);err!=nil{return err}
		_,err:=tx.ExecContext(ctx,"UPDATE inventory SET used=used+? WHERE id=1",b.Seats)
		return err
	})
}

func recordOnce(ctx context.Context,db *sql.DB,b booking,query string,write func(*sql.Tx) error) error {
	tx,err:=db.BeginTx(ctx,nil)
	if err!=nil{return err}
	defer tx.Rollback()
	var seats int
	err=tx.QueryRowContext(ctx,query,b.ID).Scan(&seats)
	if err==nil {
		if seats!=b.Seats{return errConflict}
		return nil
	}
	if err!=sql.ErrNoRows{return err}
	if err:=write(tx);err!=nil{return err}
	return tx.Commit()
}

func dispatch(ctx context.Context,src *sql.DB, deliver func(context.Context,booking)error)(bool,error){
	var b booking
	err:=src.QueryRowContext(ctx,"SELECT b.id,b.seats FROM bookings b JOIN outbox o ON o.booking_id=b.id ORDER BY o.seq LIMIT 1").Scan(&b.ID,&b.Seats)
	if err==sql.ErrNoRows{return false,nil}
	if err!=nil{return false,err}
	if err:=deliver(ctx,b);err!=nil{return true,err}
	tx,err:=src.BeginTx(ctx,nil)
	if err!=nil{return true,err}
	defer tx.Rollback()
	if _,err:=tx.ExecContext(ctx,"UPDATE bookings SET state='sent' WHERE id=?",b.ID);err!=nil{return true,err}
	if _,err:=tx.ExecContext(ctx,"DELETE FROM outbox WHERE booking_id=?",b.ID);err!=nil{return true,err}
	return true,tx.Commit()
}
`
