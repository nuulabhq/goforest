// Package dbconn opens the three transactional stores supported by Blueprint.
// The driver imports stay out of programs that only parse plans.
package dbconn

import (
	"database/sql"
	"errors"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/go-sql-driver/mysql"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	_ "modernc.org/sqlite"
)

// Open returns a connection pool. The caller owns it. A relative SQLite
// filename is relative to the running application, not the plan.
func Open(database, dsn string) (*sql.DB, error) { return open(database, dsn, false) }

// Inspect opens existing SQLite files without creating them. Use a dedicated
// metadata-only role for network databases as an additional boundary.
func Inspect(database, dsn string) (*sql.DB, error) { return open(database, dsn, true) }

func open(database, dsn string, readOnly bool) (*sql.DB, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("database connection is not configured")
	}
	switch database {
	case "sqlite":
		if readOnly && (dsn == ":memory:" || strings.HasPrefix(dsn, "file::memory:")) {
			return nil, errors.New("inspection needs an existing SQLite file")
		}
		var u *url.URL
		if strings.HasPrefix(dsn, "file:") {
			var err error
			u, err = url.Parse(dsn)
			if err != nil || u.Host != "" {
				return nil, errors.New("invalid SQLite filename")
			}
		} else if dsn == ":memory:" {
			u = &url.URL{Scheme: "file", Opaque: ":memory:"}
		} else {
			name, err := filepath.Abs(dsn)
			if err != nil {
				return nil, errors.New("invalid SQLite filename")
			}
			name = filepath.ToSlash(name)
			if !strings.HasPrefix(name, "/") {
				name = "/" + name
			}
			u = &url.URL{Scheme: "file", Path: name}
		}
		q := u.Query()
		if readOnly {
			q = url.Values{"mode": {"ro"}}
			q.Add("_pragma", "query_only(1)")
		}
		q.Add("_pragma", "foreign_keys(1)")
		q.Add("_pragma", "busy_timeout(5000)")
		u.RawQuery = q.Encode()
		db, err := sql.Open("sqlite", u.String())
		if err != nil {
			return nil, errors.New("cannot open SQLite database")
		}
		db.SetMaxOpenConns(1)
		return db, nil
	case "postgres":
		config, err := pgx.ParseConfig(dsn)
		if err != nil {
			return nil, errors.New("invalid PostgreSQL connection settings")
		}
		if readOnly {
			config.RuntimeParams["default_transaction_read_only"] = "on"
		}
		return stdlib.OpenDB(*config), nil
	case "mysql":
		cfg, err := mysql.ParseDSN(dsn)
		if err != nil {
			return nil, errors.New("invalid MySQL connection settings")
		}
		cfg.AllowAllFiles = false
		cfg.MultiStatements = false
		cfg.ParseTime = true
		if readOnly {
			if cfg.Params == nil {
				cfg.Params = map[string]string{}
			}
			cfg.Params["transaction_read_only"] = "1"
		}
		conn, err := mysql.NewConnector(cfg)
		if err != nil {
			return nil, errors.New("invalid MySQL connection settings")
		}
		return sql.OpenDB(conn), nil
	default:
		return nil, errors.New("database must be sqlite, postgres or mysql")
	}
}
