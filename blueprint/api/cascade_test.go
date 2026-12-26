package api

import (
	"context"
	"testing"

	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/blueprint/dbconn"
	"github.com/nuulabhq/goforest/blueprint/dbschema"
)

const cascadePlan = `
rest: true
graphql: true
models:
  Team:
    tenant: tenant_id
    fields:
      tenant_id: string
      code: {type: string, unique: true}
      name: string
    policy: {read: [editor], write: [editor], fields: [id, name, code], writable: [name, code]}
  Member:
    tenant: tenant_id
    fields:
      tenant_id: string
      team_code: {type: string, nullable: true, unique: true}
    foreign_keys:
      - {model: Team, fields: [team_code], references: [code], on_delete: CASCADE, on_update: CASCADE}
  Post:
    tenant: tenant_id
    fields:
      tenant_id: string
      team_code: {type: string, nullable: true}
    foreign_keys:
      - {model: Member, fields: [team_code], references: [team_code], on_delete: CASCADE, on_update: CASCADE}
`

func TestCascadeGuards(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		middleScoped, setNull, directOnly bool
	}{
		{"same tenant direct cascade", true, false, true},
		{"scoped intermediate", true, false, false},
		{"unscoped intermediate", false, false, false},
		{"delete becomes update", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := blueprint.Decode([]byte(cascadePlan))
			if err != nil {
				t.Fatal(err)
			}
			member := doc.Models["Member"]
			if !tc.middleScoped {
				member.Tenant = ""
			}
			if tc.setNull {
				member.ForeignKeys[0].OnDelete = "SET NULL"
			}
			if tc.directOnly {
				delete(doc.Models, "Post")
				for k, rel := range member.Relations {
					if rel.Model == "Post" {
						delete(member.Relations, k)
					}
				}
			}
			doc.Models["Member"] = member
			plan, err := dbschema.Diff(nil, doc)
			if err != nil {
				t.Fatal(err)
			}
			db, err := dbconn.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			for _, stmt := range append(plan.Up,
				"INSERT INTO teams (tenant_id,code,name) VALUES ('a','north','Original')",
				"INSERT INTO members (tenant_id,team_code) VALUES ('a','north')",
			) {
				if _, err := db.Exec(stmt); err != nil {
					t.Fatal(err)
				}
			}
			if !tc.directOnly {
				// A legacy relationship outside the caller's scope. First prove the
				// database action really does cross tenants without the API guard.
				if _, err := db.Exec("INSERT INTO posts (tenant_id,team_code) VALUES ('b','north')"); err != nil {
					t.Fatal(err)
				}
				tx, err := db.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback()
				if _, err := tx.Exec("DELETE FROM teams WHERE id=1"); err != nil {
					t.Fatal(err)
				}
				var intact int
				if err := tx.QueryRow("SELECT count(*) FROM posts WHERE team_code='north'").Scan(&intact); err != nil || intact != 0 {
					t.Fatalf("expected a cascading change, got %d intact posts, %v", intact, err)
				}
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
			}
			commits := 0
			app := harness(t, db, *doc, editor, Options{AfterCommit: func(context.Context, Event) { commits++ }})
			// Updating an ordinary column cannot start a cascade.
			call(t, app, "PATCH", "/api/teams/1", `{"name":"Reviewed"}`, 200)
			call(t, app, "PATCH", "/api/teams/1", `{"code":"south"}`, 403)
			if tc.directOnly {
				call(t, app, "DELETE", "/api/teams/1", "", 204)
				var count int
				if err := db.QueryRow("SELECT count(*) FROM members").Scan(&count); err != nil || count != 0 {
					t.Fatalf("direct cascade failed: %v, count %d", err, count)
				}
				return
			}
			call(t, app, "DELETE", "/api/teams/1", "", 403)
			graph(t, app, `mutation { updateTeam(id:1,input:{name:"rollback"}){id} deleteTeam(id:1) }`, nil, 403)
			var name string
			err = db.QueryRow("SELECT teams.name FROM teams JOIN members ON teams.code=members.team_code JOIN posts ON members.team_code=posts.team_code WHERE posts.tenant_id='b' AND posts.team_code='north'").Scan(&name)
			if err != nil || name != "Reviewed" || commits != 1 {
				t.Fatalf("unexpected change: name %q commits %d err %v", name, commits, err)
			}
		})
	}
}
