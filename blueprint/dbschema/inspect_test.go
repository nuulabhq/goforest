package dbschema

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/dbconn"
)

func run(t *testing.T, db *sql.DB, statements ...string) {
	t.Helper()
	for _, q := range statements {
		if _, err := db.ExecContext(t.Context(), q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

func database(t *testing.T, driver string) *sql.DB {
	t.Helper()
	dsn := ":memory:"
	if driver != "sqlite" {
		key := "FOREST_TEST_" + strings.ToUpper(driver) + "_URL"
		dsn = os.Getenv(key)
		if dsn == "" {
			t.Skipf("set %s for disposable database integration tests", key)
		}
	}
	db, err := dbconn.Open(driver, dsn)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	if driver != "sqlite" {
		// Isolate changes even when other suites run against the same server.
		name := fmt.Sprintf("forest_schema_%d", time.Now().UnixNano())
		run(t, db, "CREATE SCHEMA "+name)
		t.Cleanup(func() {
			q := "DROP SCHEMA " + name
			if driver == "postgres" {
				q += " CASCADE"
			}
			if _, err := db.Exec(q); err != nil {
				t.Error(err)
			}
		})
		if driver == "postgres" {
			run(t, db, "SET search_path TO "+name)
		} else {
			run(t, db, "USE "+name)
		}
	}
	return db
}

func example(driver string) *blueprint.Document {
	type field = blueprint.Field
	id := field{Type: "bigint", AutoIncrement: true}
	ref := field{Type: "bigint"}
	foreign := func(field, model string) blueprint.ForeignKey {
		return blueprint.ForeignKey{Fields: []string{field}, Model: model, References: []string{"id"}, OnDelete: "CASCADE"}
	}
	return &blueprint.Document{Name: "team", Version: 1, Database: driver, Models: map[string]blueprint.Model{
		"User": {
			Table: "users", PrimaryKey: []string{"id"}, Fields: map[string]field{
				"id": id, "email": {Type: "string", Unique: true}, "nickname": {Type: "string", Default: "'O''Neil'"},
				"created_at": {Type: "datetime", Default: "CURRENT_TIMESTAMP"}, "budget": {Type: "decimal(12,2)", Default: "0.00"},
				"enabled": {Type: "bool", Default: "TRUE"}, "password_hash": {Type: "string", Nullable: true},
				"state": {Type: "enum", Enum: []string{"pending", "active", "someone's choice", "word, with comma"}, Default: "'pending'"},
			},
		},
		"Team": {Table: "teams", PrimaryKey: []string{"id"}, Fields: map[string]field{"id": id}},
		"Membership": {
			Table: "memberships", Fields: map[string]field{"team_id": ref, "user_id": ref},
			PrimaryKey: []string{"user_id", "team_id"}, ForeignKeys: []blueprint.ForeignKey{foreign("user_id", "User"), foreign("team_id", "Team")},
		},
		"Note": {
			Table: "notes", Fields: map[string]field{"id": id, "team_id": ref, "user_id": ref}, PrimaryKey: []string{"id"},
			ForeignKeys: []blueprint.ForeignKey{{Model: "Membership", Fields: []string{"user_id", "team_id"}, References: []string{"user_id", "team_id"}, OnUpdate: "CASCADE"}},
			Indexes:     []blueprint.Index{{Name: "notes_by_team", Fields: []string{"team_id", "user_id"}}},
		},
		"Profile": {
			Table: "profiles", Fields: map[string]field{"id": id, "user_id": {Type: "bigint", Unique: true}},
			PrimaryKey: []string{"id"}, ForeignKeys: []blueprint.ForeignKey{foreign("user_id", "User")},
		},
	}}
}

func TestInspectRoundTrip(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres", "mysql"} {
		t.Run(driver, func(t *testing.T) {
			db := database(t, driver)
			p, err := Diff(nil, example(driver))
			if err != nil || len(p.Blocked) > 0 {
				t.Fatalf("plan: %v, %v", err, p.Blocked)
			}
			run(t, db, p.Up...)
			run(t, db, "INSERT INTO users(email) VALUES ('private-row@example.test')",
				"INSERT INTO teams(id) VALUES (1)", "INSERT INTO memberships(user_id,team_id) VALUES (1,1)",
				"INSERT INTO notes(user_id,team_id) VALUES (1,1)")
			doc, warnings, err := Inspect(t.Context(), db, driver)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(doc)
			if strings.Contains(string(raw), "private-row") {
				t.Fatal("application data escaped catalog inspection")
			}
			if len(doc.Models) != 5 || len(warnings) != 1 || !strings.Contains(warnings[0], "composite foreign key") {
				t.Fatalf("unexpected metadata: %v %s", warnings, raw)
			}
			user, note, membership := doc.Models["User"], doc.Models["Note"], doc.Models["Membership"]
			if !user.Fields["id"].AutoIncrement || !user.Fields["email"].Unique || !user.Fields["password_hash"].Sensitive ||
				user.Fields["budget"].Type != "decimal(12,2)" || user.Fields["enabled"].Type != "bool" ||
				user.Fields["nickname"].Default != "'O''Neil'" || user.Fields["created_at"].Default != "CURRENT_TIMESTAMP" {
				t.Errorf("unexpected user columns: %+v", user.Fields)
			}
			if !slices.Equal(membership.PrimaryKey, []string{"user_id", "team_id"}) ||
				len(note.ForeignKeys) != 1 || note.ForeignKeys[0].Model != "Membership" || note.ForeignKeys[0].OnUpdate != "CASCADE" ||
				!slices.Equal(note.ForeignKeys[0].Fields, membership.PrimaryKey) || !slices.Equal(note.ForeignKeys[0].References, membership.PrimaryKey) ||
				!slices.ContainsFunc(note.Indexes, func(i blueprint.Index) bool {
					return i.Name == "notes_by_team" && slices.Equal(i.Fields, []string{"team_id", "user_id"})
				}) {
				t.Errorf("composite metadata: %+v, %+v", membership, note)
			}
			if user.Relations["teams"].Kind != "manyToMany" || user.Relations["teams"].Through != "Membership" ||
				user.Relations["teams"].ForeignKey != "user_id" || user.Relations["teams"].JoinKey != "team_id" ||
				user.Relations["memberships"].Kind != "hasMany" || user.Relations["profile"].Kind != "hasOne" ||
				membership.Relations["team"].Kind != "belongsTo" {
				t.Errorf("unexpected relations: %+v %+v", user.Relations, membership.Relations)
			}
			if err := blueprint.Normalize(doc); err != nil {
				t.Fatal(err)
			}
			if err := blueprint.Validate(doc); err != nil {
				t.Fatal(err)
			}
			noop, err := Diff(doc, example(driver))
			if err != nil || len(noop.Up)+len(noop.Down)+len(noop.Blocked) > 0 {
				t.Fatalf("unexpected round-trip drift: %#v %v", noop, err)
			}
			changed := example(driver)
			changed.Models["User"].Fields["state"].Enum[1] = "archived"
			rewrite, err := Diff(doc, changed)
			if err != nil || !rewrite.Destructive || len(rewrite.Blocked) != 1 || len(rewrite.Up) > 0 {
				t.Fatalf("enum rewrite escaped review: %#v %v", rewrite, err)
			}
			run(t, db, p.Down...)
			empty, _, err := Inspect(t.Context(), db, driver)
			if err != nil || len(empty.Models) != 0 {
				t.Fatalf("rollback left tables: %#v %v", empty, err)
			}
		})
	}
}

func TestSDKTablesStayPrivate(t *testing.T) {
	for _, driver := range []string{"sqlite", "postgres", "mysql"} {
		t.Run(driver, func(t *testing.T) {
			db := database(t, driver)
			run(t, db,
				"CREATE TABLE forest_sdk_accounts (id INTEGER PRIMARY KEY, email VARCHAR(254) UNIQUE)",
				"CREATE TABLE forest_sdk_sessions (id INTEGER PRIMARY KEY, payload TEXT)",
				"CREATE TABLE forest_sdk_mail (id INTEGER PRIMARY KEY, payload TEXT)",
				"CREATE INDEX sdk_mail_payload ON forest_sdk_mail (id)",
				"CREATE TABLE forest_sdk_mail_events (id INTEGER PRIMARY KEY, account_id INTEGER, FOREIGN KEY (account_id) REFERENCES forest_sdk_accounts(id))")
			doc, warnings, err := Inspect(t.Context(), db, driver)
			if err != nil {
				t.Fatal(err)
			}
			m := doc.Models["ForestSdkMailEvent"]
			if len(doc.Models) != 1 || m.Table != "forest_sdk_mail_events" || len(m.ForeignKeys)+len(m.Relations) != 0 ||
				len(warnings) != 1 || !strings.Contains(warnings[0], "unavailable table forest_sdk_accounts") {
				t.Fatalf("unexpected catalog: %+v, warnings: %v", doc.Models, warnings)
			}
			if err := blueprint.Validate(doc); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSDKTablesCannotBeAliased(t *testing.T) {
	for _, table := range []string{"forest_sdk_accounts", "Forest_SDK_Mail", "FOREST_SDK_SESSIONS"} {
		d := example("sqlite")
		m := d.Models["User"]
		m.Table = table
		m.Policy = blueprint.Policy{Read: []string{"public"}, Fields: []string{"id"}}
		d.Models["User"] = m
		if err := blueprint.Validate(d); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("expected %q to be reserved in model validation, got %v", table, err)
		}
		if _, err := Diff(nil, d); err == nil || !strings.Contains(err.Error(), "reserved") {
			t.Errorf("expected %q to be reserved in migration planning, got %v", table, err)
		}
	}
}

func TestSQLiteCatalogBoundaries(t *testing.T) {
	db := database(t, "sqlite")
	run(t, db,
		"CREATE TABLE forest_orm_migrations (version INT)",
		"CREATE TABLE forest_blueprint_migrations (version INT)",
		"CREATE TABLE users(id INTEGER PRIMARY KEY, password TEXT DEFAULT 'omitted-sensitive-default')",
		"CREATE TABLE audits(id INTEGER PRIMARY KEY, owner_id INTEGER REFERENCES users, client_id INTEGER REFERENCES users(id), note TEXT, total INTEGER GENERATED ALWAYS AS (length(note)) STORED)",
		"CREATE UNIQUE INDEX sometimes_unique ON audits(owner_id) WHERE client_id IS NULL",
		"CREATE INDEX folded ON audits(lower(note), id)",
		"CREATE TABLE strange (tag TEXT, key BLOB)",
		"CREATE VIEW auditable AS SELECT note FROM audits")
	doc, warnings, err := Inspect(t.Context(), db, "sqlite")
	if err != nil {
		t.Fatal(err)
	}
	if len(doc.Models) != 3 || len(warnings) != 5 {
		t.Fatalf("warnings: %v models: %v", warnings, doc.Models)
	}
	user, audit := doc.Models["User"], doc.Models["Audit"]
	if user.Fields["password"].Default != "" || !audit.Fields["total"].Generated || len(audit.Indexes) != 0 || len(user.Relations) != 2 ||
		audit.Relations["owner"].References != "id" || audit.Relations["client"].Kind != "belongsTo" {
		t.Fatalf("bad catalog: %+v %+v", user, audit)
	}
	for _, r := range user.Relations {
		if r.Kind != "hasMany" {
			t.Fatalf("unsafe inverse: %+v", r)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := Inspect(ctx, db, "sqlite"); err == nil {
		t.Fatal("ignored cancellation")
	}
	if _, _, err := Inspect(t.Context(), db, "unsupported"); err == nil {
		t.Fatal("unsupported database accepted")
	}
}
