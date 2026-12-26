package generate

import (
	"fmt"
	"strings"

	"github.com/nuulabhq/goforest/blueprint"
	"github.com/nuulabhq/goforest/orm"
)

// A fixture may only refer to values we actually have. Never fill a required
// credential with placeholder text, guess a generated key or break an FK cycle.
func ready(m blueprint.Model, staged map[string]map[string]string) bool {
	for col, f := range m.Fields {
		if !f.Nullable && !f.Generated && !f.AutoIncrement && f.Default == "" && (f.Sensitive || blueprint.IsSensitive(col)) {
			return false
		}
	}
	for _, fk := range m.ForeignKeys {
		for i, col := range fk.Fields {
			if !m.Fields[col].Nullable && staged[fk.Model][fk.References[i]] == "" {
				return false
			}
		}
	}
	return true
}

func (p project) seed() string {
	var d orm.Dialect
	switch p.Doc.Database {
	case "mysql":
		d = orm.MySQLDialect{}
	case "postgres":
		d = orm.PostgresDialect{}
	default:
		d = orm.SQLiteDialect{}
	}
	staged := map[string]map[string]string{}
	var body strings.Builder
	needModels := false
	for {
		count := len(staged)
		for _, name := range p.Names {
			m := p.Doc.Models[name]
			if staged[name] != nil || !ready(m, staged) {
				continue
			}
			row := "row" + name
			names := goNames(m)
			values := map[string]string{}
			auto := ""
			for _, col := range keys(m.Fields) {
				f := m.Fields[col]
				if f.AutoIncrement {
					auto = col
					continue
				}
				if f.Default != "" || fixture(col, f) == "" {
					continue
				}
				values[col] = row + "." + names[col]
				if kind(f) == "json" {
					values[col] = "string(" + values[col] + ")"
				}
			}
			for _, fk := range m.ForeignKeys {
				for i, col := range fk.Fields {
					if f := m.Fields[col]; !f.Nullable && !f.Generated {
						values[col] = staged[fk.Model][fk.References[i]]
					}
				}
			}
			table := d.QuoteIdent(m.Table)
			stmt := "INSERT INTO " + table + " DEFAULT VALUES"
			if p.Doc.Database == "mysql" {
				stmt = "INSERT INTO " + table + " () VALUES ()"
			}
			var cols, args, params []string
			for _, col := range keys(values) {
				cols = append(cols, d.QuoteIdent(col))
				args = append(args, values[col])
				params = append(params, d.Placeholder(len(params)+1))
			}
			if len(cols) > 0 {
				stmt = "INSERT INTO " + table + " (" + strings.Join(cols, ", ") + ") VALUES (" + strings.Join(params, ", ") + ")"
			}
			arglist := strings.Join(args, ", ")
			if auto != "" || strings.Contains(arglist, row+".") {
				needModels = true
				fmt.Fprintf(&body, "%s:=(models.%s{}).Factory(nil).Make()\n", row, name)
			}
			if arglist != "" {
				arglist = ", " + arglist
			}
			body.WriteString("{\n")
			if auto == "" {
				fmt.Fprintf(&body, "_, err:=tx.ExecContext(ctx,%q%s)\n", stmt, arglist)
			} else {
				id := row + "." + names[auto]
				values[auto] = id
				if d.SupportsReturning() {
					fmt.Fprintf(&body, "err:=tx.QueryRowContext(ctx,%q%s).Scan(&%s)\n", stmt+" RETURNING "+d.QuoteIdent(auto), arglist, id)
				} else {
					fmt.Fprintf(&body, "res,err:=tx.ExecContext(ctx,%q%s)\nif err==nil{%s,err=res.LastInsertId()}\n", stmt, arglist, id)
				}
			}
			fmt.Fprintf(&body, "if err!=nil{return fmt.Errorf(%q,err)}\n}\n", "seed "+name+": %w")
			staged[name] = values
		}
		if count == len(staged) {
			break
		}
	}
	var out strings.Builder
	out.WriteString(generated + "package forestgen\nimport(\"context\"\n\"database/sql\"\n\"fmt\"\n")
	if needModels {
		fmt.Fprintf(&out, "%q\n", p.Module+"/internal/forestgen/models")
	}
	out.WriteString(")\n// SkippedSeeds lists models requiring custom credentials, generated references or cyclic fixtures.\nvar SkippedSeeds=[]string{")
	for _, name := range p.Names {
		if staged[name] == nil {
			fmt.Fprintf(&out, "%q,", name)
		}
	}
	out.WriteString("}\n// Seed inserts one fixture per eligible model in dependency order.\nfunc Seed(ctx context.Context,db *sql.DB)error{\n")
	if len(staged) == 0 {
		out.WriteString("return fmt.Errorf(\"no models accept automatic fixtures\")\n}\n")
		return out.String()
	}
	out.WriteString("tx,err:=db.BeginTx(ctx,nil)\nif err!=nil{return err}\ndefer tx.Rollback()\n")
	for _, name := range keys(staged) {
		table := p.Doc.Models[name].Table
		fmt.Fprintf(&out, "{var n int; if err:=tx.QueryRowContext(ctx,%q).Scan(&n);err!=sql.ErrNoRows{if err!=nil{return err};return fmt.Errorf(%q)}}\n", "SELECT 1 FROM "+d.QuoteIdent(table)+" LIMIT 1", "refusing to seed non-empty table "+table)
	}
	return out.String() + body.String() + "return tx.Commit()\n}\n"
}
