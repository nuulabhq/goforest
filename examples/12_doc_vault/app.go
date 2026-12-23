package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/storage"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type VaultFile struct {
	ID           int64     `orm:"primaryKey,autoIncrement" json:"id"`
	CreatedAt    time.Time `orm:"createdAt" json:"created_at"`
	UpdatedAt    time.Time `orm:"updatedAt" json:"updated_at"`
	Owner        string    `orm:"notNull,index" json:"owner"`
	Filename     string    `orm:"notNull" json:"filename"`
	Disk         string    `orm:"notNull,default:'local'" json:"disk"`
	StorageKey   string    `orm:"unique,notNull" json:"storage_key"`
	ContentType  string    `orm:"notNull" json:"content_type"`
	Size         int64     `orm:"notNull" json:"size"`
	EncryptedDEK string    `orm:"notNull" json:"encrypted_dek" serialize:"-"`
	Downloads    int64     `orm:"notNull,default:0" json:"downloads"`
}

func (VaultFile) TableName() string { return "vault_files" }

/* ───────────────────────── App Config & Bootstrap ───────────────────────── */

type AppConfig struct {
	SQLiteDSN    string
	LocalDir     string
	MasterSecret string
	URLSecret    string
	S3Config     *storage.S3Config
}

type RedwoodVaultApp struct {
	App          *forest.App
	Engine       *orm.Engine
	SQLDB        *sql.DB
	StorageMgr   *storage.Manager
	LocalDir     string
	MasterCipher *auth.Cipher
	Files        *orm.Repository[VaultFile]
}

func NewRedwoodVaultApp(ctx context.Context, cfg AppConfig) (*RedwoodVaultApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = "file:redwoodvault?mode=memory&cache=shared"
	}
	if cfg.LocalDir == "" {
		cfg.LocalDir = "./data/redwood_vault"
	}
	if cfg.MasterSecret == "" {
		cfg.MasterSecret = "redwood-vault-master-kek-secret-32b!"
	}
	if cfg.URLSecret == "" {
		cfg.URLSecret = "redwood-vault-signed-url-secret-key!"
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

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{})
	models := []any{VaultFile{}}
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

	masterCipher, err := auth.NewCipherFromSecret(cfg.MasterSecret)
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("master cipher: %w", err)
	}

	localDisk, err := storage.NewLocalDisk(cfg.LocalDir, "/api/files/download", cfg.URLSecret)
	if err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("local disk: %w", err)
	}
	storageMgr := storage.NewManager(localDisk).Register("local", localDisk).Default("local")
	if cfg.S3Config != nil {
		s3Disk := storage.NewS3Disk(*cfg.S3Config)
		storageMgr.Register("s3", s3Disk)
	}

	fileRepo := orm.NewRepository[VaultFile](engine)

	vaultMod := forest.NewModule("vault").Controllers(&VaultController{
		files:        fileRepo,
		storageMgr:   storageMgr,
		masterCipher: masterCipher,
		urlSecret:    cfg.URLSecret,
	})

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		storage.Module(storageMgr),
		vaultMod,
	},
		forest.WithName("RedwoodVault"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "RedwoodVault Encrypted Document API",
			Version:     "1.0.0",
			Description: "AES-256-GCM Encrypted Document Vault with Local & S3 multi-disk storage",
		}),
	)

	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
	)

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &RedwoodVaultApp{
		App:          app,
		Engine:       engine,
		SQLDB:        sqlDB,
		StorageMgr:   storageMgr,
		LocalDir:     cfg.LocalDir,
		MasterCipher: masterCipher,
		Files:        fileRepo,
	}, nil
}

func (rv *RedwoodVaultApp) Close(ctx context.Context) error {
	_ = rv.App.Close(ctx)
	return rv.SQLDB.Close()
}

/* ───────────────────────── Vault Controller ───────────────────────── */

type ShareLinkReq struct {
	TTLSeconds int `json:"ttl_seconds" validate:"omitempty,gt=0,lte=86400"`
}

type VaultController struct {
	files        *orm.Repository[VaultFile]
	storageMgr   *storage.Manager
	masterCipher *auth.Cipher
	urlSecret    string
}

func (vc *VaultController) Prefix() string { return "/files" }

func (vc *VaultController) Routes(r *forest.Router) {
	// Zero-buffer streaming multipart upload with per-file AES-256-GCM envelope encryption.
	r.POST("", func(c *forest.Ctx) error {
		owner := strings.TrimSpace(c.Header("X-Vault-Owner"))
		if owner == "" {
			owner = strings.TrimSpace(c.QueryDefault("owner", "anonymous@vault.local"))
		}
		diskName := strings.TrimSpace(c.QueryDefault("disk", "local"))
		disk := vc.storageMgr.Disk(diskName)
		if disk == nil {
			return forest.BadRequest("unknown storage disk %q", diskName)
		}

		var uploaded []*VaultFile
		err := c.StreamFiles(func(part *forest.StreamedPart) error {
			plaintext, err := io.ReadAll(io.LimitReader(part.Reader, 32<<20))
			if err != nil {
				return forest.BadRequest("failed reading uploaded stream: %v", err)
			}
			ct := part.ContentType
			if ct == "" {
				ct = http.DetectContentType(plaintext)
			}

			// Generate fresh 256-bit per-file Data Encryption Key (DEK)
			dek := make([]byte, 32)
			if _, err := rand.Read(dek); err != nil {
				return err
			}
			fileCipher, err := auth.NewCipher(dek)
			if err != nil {
				return err
			}

			var randID [12]byte
			_, _ = rand.Read(randID[:])
			safeName := filepath.Base(part.Filename)
			storageKey := fmt.Sprintf("vault/%s-%s.enc", hex.EncodeToString(randID[:]), safeName)

			// Encrypt file bytes with AES-256-GCM bound to storageKey AAD
			ciphertext, err := fileCipher.Encrypt(plaintext, []byte(storageKey))
			if err != nil {
				return err
			}
			// Wrap DEK using the master KEK cipher
			wrappedDEK, err := vc.masterCipher.EncryptString(base64.RawStdEncoding.EncodeToString(dek), []byte(storageKey))
			if err != nil {
				return err
			}

			if err := disk.PutBytes(c.Context(), storageKey, ciphertext, "application/octet-stream"); err != nil {
				return forest.InternalServerError("storage put failed: %v", err)
			}

			rec := &VaultFile{
				Owner:        owner,
				Filename:     safeName,
				Disk:         diskName,
				StorageKey:   storageKey,
				ContentType:  ct,
				Size:         int64(len(plaintext)),
				EncryptedDEK: wrappedDEK,
			}
			if err := vc.files.Create(c.Context(), rec); err != nil {
				_ = disk.Delete(c.Context(), storageKey)
				return err
			}
			uploaded = append(uploaded, rec)
			return nil
		})
		if err != nil {
			return err
		}
		if len(uploaded) == 0 {
			return forest.BadRequest("no file part found in multipart stream")
		}
		if len(uploaded) == 1 {
			return c.Created(uploaded[0])
		}
		return c.Created(map[string]any{"files": uploaded})
	}).Interceptors(forest.SerializeInterceptor()).Summary("Stream upload and encrypt file at rest").Tags("Vault")

	r.GET("", func(c *forest.Ctx) error {
		list, err := vc.files.Query().OrderBy("id", orm.Desc).Limit(50).All(c.Context())
		if err != nil {
			return err
		}
		return c.OK(map[string]any{"files": list})
	}).Interceptors(forest.SerializeInterceptor()).Summary("List vault files (redacting encrypted_dek)").Tags("Vault")

	r.GET("/:id", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		rec, err := vc.files.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("vault file not found")
		}
		return c.OK(rec)
	}).Interceptors(forest.SerializeInterceptor()).Summary("Get vault file metadata").Tags("Vault")

	r.POST("/:id/share", forest.Handle(func(c *forest.Ctx, req ShareLinkReq) (map[string]any, error) {
		id, err := c.ParamInt("id")
		if err != nil {
			return nil, err
		}
		rec, err := vc.files.FindByID(c.Context(), int64(id))
		if err != nil {
			return nil, forest.NotFound("vault file not found")
		}
		ttl := 15 * time.Minute
		if req.TTLSeconds > 0 {
			ttl = time.Duration(req.TTLSeconds) * time.Second
		}
		signedURL, err := forest.TemporarySignedURL(fmt.Sprintf("/api/files/%d/download", rec.ID), vc.urlSecret, ttl)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"file_id":    rec.ID,
			"share_url":  signedURL,
			"expires_in": int(ttl.Seconds()),
		}, nil
	})).Summary("Create expiring signed share link").Tags("Vault")

	r.GET("/:id/download", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		rec, err := vc.files.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("vault file not found")
		}
		disk := vc.storageMgr.Disk(rec.Disk)
		if disk == nil {
			return forest.InternalServerError("disk %q unavailable", rec.Disk)
		}
		ciphertext, err := disk.GetBytes(c.Context(), rec.StorageKey)
		if err != nil {
			return forest.NotFound("encrypted blob missing from storage")
		}
		dekB64, err := vc.masterCipher.DecryptString(rec.EncryptedDEK, []byte(rec.StorageKey))
		if err != nil {
			return forest.InternalServerError("DEK unwrap failed")
		}
		dek, err := base64.RawStdEncoding.DecodeString(dekB64)
		if err != nil {
			return forest.InternalServerError("DEK decode failed")
		}
		fileCipher, err := auth.NewCipher(dek)
		if err != nil {
			return forest.InternalServerError("file cipher init failed")
		}
		plaintext, err := fileCipher.Decrypt(ciphertext, []byte(rec.StorageKey))
		if err != nil {
			return forest.InternalServerError("file decryption failed")
		}

		_ = vc.files.Increment(c.Context(), rec.ID, "downloads", 1)
		return c.SendStream(forest.NewStreamableBytes(
			plaintext,
			forest.WithStreamType(rec.ContentType),
			forest.WithStreamFilename(rec.Filename),
		))
	}).Guards(forest.SignedURLGuard(vc.urlSecret)).Summary("Download decrypted file via expiring signed link").Tags("Vault")
}
