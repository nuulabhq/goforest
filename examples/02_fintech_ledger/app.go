package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type Account struct {
	orm.Model
	AccountNumber  string `orm:"unique,notNull,index" json:"account_number"`
	OwnerName      string `orm:"notNull" json:"owner_name"`
	Currency       string `orm:"notNull,default:'USD'" json:"currency"`
	BalanceCents   int64  `orm:"notNull,default:0" json:"balance_cents"`
	EncryptedTaxID string `orm:"notNull" json:"-"`
	Version        int64  `orm:"version" json:"version"`
}

func (Account) TableName() string { return "accounts" }

type JournalEntry struct {
	orm.Model
	DebitAccountID  int64  `orm:"notNull,index,fk:accounts(id),onDelete:RESTRICT" json:"debit_account_id"`
	CreditAccountID int64  `orm:"notNull,index,fk:accounts(id),onDelete:RESTRICT" json:"credit_account_id"`
	AmountCents     int64  `orm:"notNull" json:"amount_cents"`
	Memo            string `json:"memo,omitempty"`
	IdempotencyKey  string `orm:"unique,notNull,index" json:"idempotency_key"`
}

func (JournalEntry) TableName() string { return "journal_entries" }

var (
	ColAccountNumber     = orm.Column[string]("account_number")
	ColJournalIdempKey   = orm.Column[string]("idempotency_key")
	ColJournalDebitAcct  = orm.Column[int64]("debit_account_id")
	ColJournalCreditAcct = orm.Column[int64]("credit_account_id")
)

type LedgerUser struct {
	Subject string   `json:"subject"`
	Roles   []string `json:"roles"`
}

func (u LedgerUser) ToPrincipal() *auth.Principal {
	return &auth.Principal{Subject: u.Subject, Roles: u.Roles}
}

/* ───────────────────────── Rotatable Cipher Vault ───────────────────────── */

type CipherVault struct {
	mu     sync.RWMutex
	cipher *auth.Cipher
	keys   [][]byte // keys[0] = primary, keys[1:] = fallbacks
}

func NewCipherVault(primaryKey []byte) (*CipherVault, error) {
	c, err := auth.NewCipher(primaryKey)
	if err != nil {
		return nil, err
	}
	kCopy := append([]byte(nil), primaryKey...)
	return &CipherVault{cipher: c, keys: [][]byte{kCopy}}, nil
}

// Rotate installs newPrimaryKey as the primary encryption key while preserving all
// previous keys as fallback decryption keys for zero-downtime key rotation.
func (v *CipherVault) Rotate(newPrimaryKey []byte) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	c, err := auth.NewCipher(newPrimaryKey, v.keys...)
	if err != nil {
		return err
	}
	v.cipher = c
	v.keys = append([][]byte{append([]byte(nil), newPrimaryKey...)}, v.keys...)
	return nil
}

func (v *CipherVault) EncryptString(s string, aad ...[]byte) (string, error) {
	v.mu.RLock()
	c := v.cipher
	v.mu.RUnlock()
	return c.EncryptString(s, aad...)
}

func (v *CipherVault) DecryptString(enc string, aad ...[]byte) (string, error) {
	v.mu.RLock()
	c := v.cipher
	v.mu.RUnlock()
	return c.DecryptString(enc, aad...)
}

/* ───────────────────────── App Config & Bootstrap ───────────────────────── */

type AppConfig struct {
	SQLiteDSN      string
	EncryptionKey  []byte // 32-byte AES-256 key
	Ed25519Private ed25519.PrivateKey
}

type OakLedgerApp struct {
	App    *forest.App
	Engine *orm.Engine
	SQLDB  *sql.DB
	EdJWT  *auth.EdDSAJWT
	Vault  *CipherVault
}

func NewOakLedgerApp(ctx context.Context, cfg AppConfig) (*OakLedgerApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = "file:oakledger?mode=memory&cache=shared"
	}
	if len(cfg.EncryptionKey) == 0 {
		cfg.EncryptionKey = make([]byte, 32)
		if _, err := rand.Read(cfg.EncryptionKey); err != nil {
			return nil, err
		}
	}
	var pub ed25519.PublicKey
	priv := cfg.Ed25519Private
	if len(priv) == 0 {
		var err error
		pub, priv, err = ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
	} else {
		pub = priv.Public().(ed25519.PublicKey)
	}

	edJWT, err := auth.NewEdDSAJWT(pub, priv, "oakledger", time.Hour)
	if err != nil {
		return nil, err
	}
	vault, err := NewCipherVault(cfg.EncryptionKey)
	if err != nil {
		return nil, err
	}

	sqlDB, err := sql.Open("sqlite", cfg.SQLiteDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("enable foreign_keys: %w", err)
	}

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{}, orm.WithSlowQueryThreshold(200*time.Millisecond)).Use(
		orm.LintMiddleware(orm.LintConfig{
			DisallowUnboundedSelect: true,
			DisallowUnscopedWrite:   true,
			DisallowSelectStar:      true,
			Strict:                  true,
		}),
	)

	models := []any{Account{}, JournalEntry{}}
	if err := engine.AutoMigrate(ctx, models...); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	report, err := engine.VerifyModels(ctx, models...)
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("verify models: %w", err)
	}
	if err := report.Err(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	// Passport JWTStrategy backed by Asymmetric Ed25519 (EdDSA) verifier!
	jwtStrat := auth.NewJWTStrategy(auth.JWTStrategyConfig{
		Verifier:  edJWT,
		Extractor: auth.FromBearer(),
		Validate: func(_ *forest.Ctx, claims *auth.Claims) (any, error) {
			if claims.Subject == "" {
				return nil, fmt.Errorf("missing subject")
			}
			return LedgerUser{Subject: claims.Subject, Roles: claims.Roles}, nil
		},
	})

	accountRepo := orm.NewRepository[Account](engine)
	journalRepo := orm.NewRepository[JournalEntry](engine)

	ledgerMod := forest.NewModule("ledger").Controllers(&LedgerController{
		engine:   engine,
		accounts: accountRepo,
		journals: journalRepo,
		edJWT:    edJWT,
		vault:    vault,
	})

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		auth.PassportModule(jwtStrat),
		ledgerMod,
	},
		forest.WithName("OakLedger"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{
			Type:           forest.VersionURI,
			Prefix:         "v",
			DefaultVersion: "1",
		}),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "OakLedger Double-Entry Banking API",
			Version:     "1.0.0",
			Description: "Ed25519 JWT auth, AES-256-GCM PII vault with key rotation, atomic double-entry ledger, and NDJSON streaming",
		}),
		forest.WithHealthChecks(observe.ORMHealthCheck("sqlite", engine)),
	)

	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
		forest.Helmet(),
	)

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &OakLedgerApp{
		App:    app,
		Engine: engine,
		SQLDB:  sqlDB,
		EdJWT:  edJWT,
		Vault:  vault,
	}, nil
}

func (ol *OakLedgerApp) Close(ctx context.Context) error {
	_ = ol.App.Close(ctx)
	return ol.SQLDB.Close()
}

/* ───────────────────────── Ledger Controller ───────────────────────── */

type MintTokenReq struct {
	Subject string   `json:"subject" validate:"required"`
	Roles   []string `json:"roles"`
}

type CreateAccountReq struct {
	AccountNumber       string `json:"account_number" validate:"required,min=4"`
	OwnerName           string `json:"owner_name" validate:"required,min=2"`
	Currency            string `json:"currency" validate:"omitempty,len=3"`
	InitialBalanceCents int64  `json:"initial_balance_cents" validate:"min=0"`
	TaxID               string `json:"tax_id" validate:"required,min=4"`
}

type TransferReq struct {
	DebitAccountID  int64  `json:"debit_account_id" validate:"required,min=1"`
	CreditAccountID int64  `json:"credit_account_id" validate:"required,min=1"`
	AmountCents     int64  `json:"amount_cents" validate:"required,min=1"`
	Memo            string `json:"memo"`
	IdempotencyKey  string `json:"idempotency_key" validate:"required,min=4"`
}

type LedgerController struct {
	engine   *orm.Engine
	accounts *orm.Repository[Account]
	journals *orm.Repository[JournalEntry]
	edJWT    *auth.EdDSAJWT
	vault    *CipherVault
}

func (lc *LedgerController) Routes(r *forest.Router) {
	// Mint an Ed25519 EdDSA JWT
	r.POST("/auth/token", forest.Handle(func(_ *forest.Ctx, req MintTokenReq) (map[string]any, error) {
		roles := req.Roles
		if len(roles) == 0 {
			roles = []string{"treasury"}
		}
		tok, err := lc.edJWT.Sign(auth.Claims{
			Subject: req.Subject,
			Roles:   roles,
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"access_token": tok, "alg": "EdDSA"}, nil
	})).Summary("Mint Ed25519 EdDSA JWT").Tags("Auth")

	r.POST("/accounts", forest.Handle(func(c *forest.Ctx, req CreateAccountReq) (Account, error) {
		currency := strings.ToUpper(strings.TrimSpace(req.Currency))
		if currency == "" {
			currency = "USD"
		}
		acctNum := strings.ToUpper(strings.TrimSpace(req.AccountNumber))
		encTax, err := lc.vault.EncryptString(req.TaxID, []byte(acctNum))
		if err != nil {
			return Account{}, err
		}
		acct := Account{
			AccountNumber:  acctNum,
			OwnerName:      strings.TrimSpace(req.OwnerName),
			Currency:       currency,
			BalanceCents:   req.InitialBalanceCents,
			EncryptedTaxID: encTax,
		}
		if err := lc.accounts.Create(c.Context(), &acct); err != nil {
			return Account{}, forest.Conflict("account number already exists: %v", err)
		}
		return acct, nil
	})).
		Guards(auth.AuthGuard("jwt")).
		Summary("Create ledger account with AES-256-GCM encrypted Tax ID").Tags("Accounts")

	r.GET("/accounts/:id", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		acct, err := lc.accounts.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("account not found")
		}
		return c.OK(acct)
	}).
		Guards(auth.AuthGuard("jwt")).
		Summary("Get account balance and version").Tags("Accounts")

	r.GET("/accounts/:id/pii", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		acct, err := lc.accounts.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("account not found")
		}
		plainTaxID, err := lc.vault.DecryptString(acct.EncryptedTaxID, []byte(acct.AccountNumber))
		if err != nil {
			return forest.InternalServerError("failed to decrypt PII: %v", err)
		}
		return c.OK(map[string]any{
			"account_id":     acct.ID,
			"account_number": acct.AccountNumber,
			"owner_name":     acct.OwnerName,
			"tax_id":         plainTaxID,
		})
	}).
		Guards(auth.AuthGuard("jwt"), auth.RolesGuard("compliance", "treasury")).
		Summary("Decrypt account PII using rotatable AES-256-GCM Cipher").Tags("Accounts")

	r.POST("/transfers", func(c *forest.Ctx) error {
		var req TransferReq
		if err := c.BindJSON(&req); err != nil {
			return err
		}
		if req.DebitAccountID == req.CreditAccountID {
			return forest.BadRequest("debit and credit accounts must be different")
		}

		// Fast-path idempotency check
		if existing, err := lc.journals.Query().Filter(ColJournalIdempKey.Eq(req.IdempotencyKey)).FirstOrNil(c.Context()); err == nil && existing != nil {
			return c.OK(map[string]any{
				"entry":      existing,
				"idempotent": true,
			})
		}

		var entry JournalEntry
		var debitBal, creditBal int64
		var idempotent bool

		err := lc.engine.Transaction(c.Context(), func(txCtx context.Context) error {
			// Re-check idempotency inside transaction
			if existing, err := lc.journals.Query().Filter(ColJournalIdempKey.Eq(req.IdempotencyKey)).FirstOrNil(txCtx); err == nil && existing != nil {
				entry = *existing
				idempotent = true
				return nil
			}

			debit, err := lc.accounts.FindByID(txCtx, req.DebitAccountID)
			if err != nil {
				return forest.NotFound("debit account %d not found", req.DebitAccountID)
			}
			credit, err := lc.accounts.FindByID(txCtx, req.CreditAccountID)
			if err != nil {
				return forest.NotFound("credit account %d not found", req.CreditAccountID)
			}
			if debit.Currency != credit.Currency {
				return forest.UnprocessableEntity("currency mismatch: %s vs %s", debit.Currency, credit.Currency)
			}
			if debit.BalanceCents < req.AmountCents {
				return forest.UnprocessableEntity("insufficient funds: available %d, requested %d", debit.BalanceCents, req.AmountCents)
			}

			debit.BalanceCents -= req.AmountCents
			credit.BalanceCents += req.AmountCents

			if err := lc.accounts.Update(txCtx, debit); err != nil {
				if errors.Is(err, orm.ErrOptimisticLock) {
					return forest.Conflict("concurrent update on debit account")
				}
				return err
			}
			if err := lc.accounts.Update(txCtx, credit); err != nil {
				if errors.Is(err, orm.ErrOptimisticLock) {
					return forest.Conflict("concurrent update on credit account")
				}
				return err
			}

			entry = JournalEntry{
				DebitAccountID:  debit.ID,
				CreditAccountID: credit.ID,
				AmountCents:     req.AmountCents,
				Memo:            req.Memo,
				IdempotencyKey:  req.IdempotencyKey,
			}
			if err := lc.journals.Create(txCtx, &entry); err != nil {
				return forest.Conflict("duplicate idempotency key: %v", err)
			}
			debitBal = debit.BalanceCents
			creditBal = credit.BalanceCents
			return nil
		})
		if err != nil {
			return err
		}
		if idempotent {
			return c.OK(map[string]any{"entry": entry, "idempotent": true})
		}
		return c.Created(map[string]any{
			"entry":                entry,
			"idempotent":           false,
			"debit_balance_cents":  debitBal,
			"credit_balance_cents": creditBal,
		})
	}).
		Guards(auth.AuthGuard("jwt")).
		Summary("Atomic double-entry transfer with optimistic locking & idempotency").Tags("Transfers")

	// Zero-buffer NDJSON statement streaming via ORM Stream(ctx) -> ctx.StreamNDJSON
	r.GET("/ledger/statement", func(c *forest.Ctx) error {
		acctID, err := c.QueryInt("account_id", 0)
		if err != nil {
			return err
		}
		qb := lc.journals.Query().OrderBy("id", orm.Asc).Limit(10000)
		if acctID > 0 {
			qb = qb.Filter(orm.Or(
				ColJournalDebitAcct.Eq(int64(acctID)),
				ColJournalCreditAcct.Eq(int64(acctID)),
			))
		}
		return c.StreamNDJSON(func(emit func(v any) error) error {
			for je, err := range qb.Stream(c.Context()) {
				if err != nil {
					return err
				}
				if err := emit(je); err != nil {
					return err
				}
			}
			return nil
		})
	}).
		Guards(auth.AuthGuard("jwt")).
		Summary("Stream double-entry ledger statement as NDJSON").Tags("Ledger")
}
