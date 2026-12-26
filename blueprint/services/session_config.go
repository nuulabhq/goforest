package services

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/blueprint/dbconn"
	"github.com/nuulabhq/goforest/mail"
	"github.com/redis/go-redis/v9"
)

// AuthBackend owns the resources opened from the environment. Schema changes
// are explicit. Generated applications use FromEnv, which closes these pools.
type AuthBackend struct {
	Sessions  SessionStore
	Accounts  *SQLAccounts
	Mail      *AccountMail
	resources []io.Closer
	once      sync.Once
}

func (b *AuthBackend) Close() error {
	var err error
	b.once.Do(func() {
		for _, c := range b.resources {
			err = errors.Join(err, c.Close())
		}
	})
	return err
}
func (b *AuthBackend) database(prefix, defaultDialect string) (*sql.DB, string, error) {
	dialect := os.Getenv(prefix + "_DATABASE")
	if dialect == "" {
		dialect = defaultDialect
	}
	dsn := os.Getenv(prefix + "_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("DATABASE_URL")
	}
	db, err := dbconn.Open(dialect, dsn)
	if err != nil {
		return nil, "", errors.New("check " + prefix + "_DATABASE and " + prefix + "_DATABASE_URL")
	}
	db.SetMaxOpenConns(10)
	if dialect == "sqlite" {
		db.SetMaxOpenConns(1)
	}
	b.resources = append(b.resources, db)
	return db, dialect, nil
}

// OpenAuthBackend reads server-side configuration. The returned pools are
// owned by the caller. The default dialect comes from the application plan.
func OpenAuthBackend(defaultDialect string) (out *AuthBackend, err error) {
	b := &AuthBackend{}
	defer func() {
		if err != nil {
			_ = b.Close()
		}
	}()
	ns := os.Getenv("FOREST_SESSION_NAMESPACE")
	driver := os.Getenv("FOREST_SESSION_DRIVER")
	accounts := os.Getenv("FOREST_SDK_ACCOUNTS")
	if driver == "" && (os.Getenv("FOREST_SESSION_REDIS_URL") != "" || os.Getenv("FOREST_SESSION_DATABASE_URL") != "" || ns != "") {
		return nil, errors.New("set FOREST_SESSION_DRIVER to redis or sql")
	}
	switch driver {
	case "", "memory":
		if accounts != "" || strings.EqualFold(os.Getenv("FOREST_ENV"), "production") {
			return nil, errors.New("configure FOREST_SESSION_DRIVER=redis or sql for production or shared accounts")
		}
		b.Sessions = NewMemorySessionStore()
	case "redis":
		opts, parseErr := redis.ParseURL(os.Getenv("FOREST_SESSION_REDIS_URL"))
		if parseErr != nil {
			return nil, errors.New("invalid FOREST_SESSION_REDIS_URL")
		}
		opts.ContextTimeoutEnabled = true
		opts.MaxRetries = -1
		client := redis.NewClient(opts)
		b.resources = append(b.resources, client)
		b.Sessions, err = NewRedisSessionStore(client, ns)
		if err != nil {
			return nil, err
		}
	case "sql":
		db, dialect, e := b.database("FOREST_SESSION", defaultDialect)
		if e != nil {
			return nil, e
		}
		b.Sessions, err = NewSQLSessionStore(db, dialect, ns)
		if err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("FOREST_SESSION_DRIVER must be redis, sql or memory")
	}
	if accounts == "" {
		return b, nil
	}
	if accounts != "sql" {
		return nil, errors.New("FOREST_SDK_ACCOUNTS must be sql or unset")
	}
	db, dialect, e := b.database("FOREST_ACCOUNT", defaultDialect)
	if e != nil {
		return nil, e
	}
	cipher, e := mailCipher()
	if e != nil {
		return nil, e
	}
	sender, e := mail.FromEnv()
	if e != nil {
		return nil, e
	}
	b.Mail, err = NewAccountMail(db, dialect, ns, b.Sessions, cipher, sender, os.Getenv("FOREST_APP_NAME"))
	if err != nil {
		return nil, err
	}
	b.Accounts, err = NewSQLAccounts(db, dialect, b.Mail.Enqueue)
	if err != nil {
		return nil, err
	}
	return b, nil
}

func mailCipher() (*auth.Cipher, error) {
	var keys [][]byte
	for _, encoded := range strings.Split(os.Getenv("FOREST_ACCOUNT_MAIL_KEY"), ",") {
		raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(encoded))
		if err != nil || len(raw) != 32 {
			return nil, errors.New("FOREST_ACCOUNT_MAIL_KEY requires a base64-encoded 32-byte secret")
		}
		keys = append(keys, raw)
	}
	return auth.NewCipher(keys[0], keys[1:]...)
}

// AutoMigrate creates only the selected SDK authentication tables.
func (b *AuthBackend) AutoMigrate(ctx context.Context) error {
	if db, ok := b.Sessions.(*SQLSessionStore); ok {
		if err := db.AutoMigrate(ctx); err != nil {
			return err
		}
	}
	if b.Accounts != nil {
		if err := b.Accounts.AutoMigrate(ctx); err != nil {
			return err
		}
		if err := b.Mail.AutoMigrate(ctx); err != nil {
			return err
		}
	}
	return b.Ping(ctx)
}

// Ping exercises the session store and verifies account schemas. It never
// delivers mail or contacts an external identity provider.
func (b *AuthBackend) Ping(ctx context.Context) error {
	if err := b.Sessions.Ping(ctx); err != nil {
		return err
	}
	return b.checkAccounts(ctx)
}
func (b *AuthBackend) checkAccounts(ctx context.Context) error {
	if b.Accounts == nil {
		return nil
	}
	if err := b.Accounts.Ping(ctx); err != nil {
		return err
	}
	return b.Mail.Ping(ctx)
}
func (b *AuthBackend) serve(opts *Options, configure []func(*Options) error) (*Server, error) {
	opts.Sessions = b.Sessions
	ctx, stop := context.WithTimeout(context.Background(), 5*time.Second)
	defer stop()
	if err := b.checkAccounts(ctx); err != nil {
		return nil, err
	}
	if b.Accounts != nil {
		if err := b.Accounts.ConfigureServices(opts); err != nil {
			return nil, err
		}
	}
	for _, apply := range configure {
		if err := apply(opts); err != nil {
			return nil, err
		}
	}
	if b.Accounts != nil && opts.Sessions != b.Sessions {
		return nil, errors.New("do not override the session store bound to SQL account mail")
	}
	srv, err := New(*opts)
	if err != nil {
		return nil, err
	}
	var workers sync.WaitGroup
	if b.Mail != nil {
		workers.Go(func() { b.Mail.Run(srv.ctx) })
	}
	srv.closeStore = func() error { workers.Wait(); return b.Close() }
	return srv, nil
}
