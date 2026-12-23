package main

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/flags"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/schedule"
	"github.com/nuulabhq/goforest/storage"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type Listing struct {
	orm.Model
	Title        string `orm:"notNull" json:"title"`
	Location     string `orm:"notNull" json:"location"`
	NightlyCents int64  `orm:"notNull" json:"nightly_cents"`
	InstantBook  bool   `orm:"notNull,default:false" json:"instant_book"`
	CoverKey     string `json:"cover_key,omitempty"`
}

func (Listing) TableName() string { return "listings" }

type Booking struct {
	orm.Model
	ListingID     int64    `orm:"notNull,index,fk:listings(id),onDelete:CASCADE" json:"listing_id"`
	GuestEmail    string   `orm:"notNull,index" json:"guest_email"`
	CheckIn       string   `orm:"notNull,index" json:"check_in"`  // YYYY-MM-DD
	CheckOut      string   `orm:"notNull,index" json:"check_out"` // YYYY-MM-DD
	TotalCents    int64    `orm:"notNull" json:"total_cents"`
	Status        string   `orm:"notNull,index,default:'pending'" json:"status"` // pending | confirmed | expired
	ExpiresAtUnix int64    `orm:"notNull,index" json:"expires_at_unix"`
	Listing       *Listing `orm:"belongsTo,foreignKey:listing_id" json:"listing,omitempty"`
}

func (Booking) TableName() string { return "bookings" }

var (
	ColBookingListingID     = orm.Column[int64]("listing_id")
	ColBookingStatus        = orm.Column[string]("status")
	ColBookingCheckIn       = orm.Column[string]("check_in")
	ColBookingCheckOut      = orm.Column[string]("check_out")
	ColBookingExpiresAtUnix = orm.Column[int64]("expires_at_unix")
)

const ExpireBookingsJobName = "expire-stale-bookings"

/* ───────────────────────── App Config & Bootstrap ───────────────────────── */

type AppConfig struct {
	SQLiteDSN  string
	StorageDir string
	URLSecret  string
}

type CedarStayApp struct {
	App          *forest.App
	Engine       *orm.Engine
	SQLDB        *sql.DB
	Disk         *storage.LocalDisk
	Flags        *flags.Manager
	Scheduler    *schedule.Scheduler
	ExpiredCount *atomic.Int64
	tempDir      string
}

func NewCedarStayApp(ctx context.Context, cfg AppConfig) (*CedarStayApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = "file:cedarstay?mode=memory&cache=shared"
	}
	if cfg.URLSecret == "" {
		cfg.URLSecret = "cedarstay-hmac-signed-url-secret!"
	}
	var ownedTemp string
	if cfg.StorageDir == "" {
		dir, err := os.MkdirTemp("", "cedarstay-storage-*")
		if err != nil {
			return nil, fmt.Errorf("create temp storage dir: %w", err)
		}
		cfg.StorageDir = dir
		ownedTemp = dir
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

	models := []any{Listing{}, Booking{}}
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

	localDisk, err := storage.NewLocalDisk(cfg.StorageDir, "/storage", cfg.URLSecret)
	if err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	storageMgr := storage.NewManager(localDisk)

	flagMgr := flags.NewManager(nil)
	_ = flagMgr.Define(ctx, flags.Rule{Key: "instant-book", Enabled: false})

	listingRepo := orm.NewRepository[Listing](engine)
	bookingRepo := orm.NewRepository[Booking](engine)
	expiredCount := &atomic.Int64{}

	schedMod := schedule.Module(func(s *schedule.Scheduler) error {
		return s.Every(ExpireBookingsJobName, 5*time.Minute, func(jobCtx context.Context) error {
			nowUnix := time.Now().UTC().Unix()
			n, err := bookingRepo.Query().
				Filter(orm.And(
					ColBookingStatus.Eq("pending"),
					ColBookingExpiresAtUnix.Lte(nowUnix),
				)).
				Update(jobCtx, map[string]any{"status": "expired"})
			if err != nil {
				return err
			}
			expiredCount.Add(n)
			return nil
		}, schedule.WithoutOverlapping())
	})

	bookingMod := forest.NewModule("bookings").Controllers(&BookingController{
		engine:    engine,
		listings:  listingRepo,
		bookings:  bookingRepo,
		disk:      localDisk,
		urlSecret: cfg.URLSecret,
	})

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		storage.Module(storageMgr),
		flags.Module(flagMgr),
		schedMod,
		bookingMod,
	},
		forest.WithName("CedarStay"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{
			Type:           forest.VersionURI,
			Prefix:         "v",
			DefaultVersion: "1",
		}),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "CedarStay Property & Appointment Booking API",
			Version:     "1.0.0",
			Description: "Transactional overlap prevention, LocalDisk FileFields uploads with SniffMIME, schedule.Module expiry job, flags.Guard, and HMAC signed confirmation links",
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

	sched := forest.MustResolve[*schedule.Scheduler](app.Container())

	return &CedarStayApp{
		App:          app,
		Engine:       engine,
		SQLDB:        sqlDB,
		Disk:         localDisk,
		Flags:        flagMgr,
		Scheduler:    sched,
		ExpiredCount: expiredCount,
		tempDir:      ownedTemp,
	}, nil
}

func (cs *CedarStayApp) Close(ctx context.Context) error {
	_ = cs.App.Close(ctx)
	err := cs.SQLDB.Close()
	if cs.tempDir != "" {
		_ = os.RemoveAll(cs.tempDir)
	}
	return err
}

/* ───────────────────────── Booking Controller ───────────────────────── */

type CreateListingReq struct {
	Title        string `json:"title" validate:"required,min=2"`
	Location     string `json:"location" validate:"required,min=2"`
	NightlyCents int64  `json:"nightly_cents" validate:"required,min=1"`
	InstantBook  bool   `json:"instant_book"`
}

type CreateBookingReq struct {
	ListingID      int64  `json:"listing_id" validate:"required,min=1"`
	GuestEmail     string `json:"guest_email" validate:"required,email"`
	CheckIn        string `json:"check_in" validate:"required"`
	CheckOut       string `json:"check_out" validate:"required"`
	HoldTTLSeconds int64  `json:"hold_ttl_seconds,omitempty"`
}

type InstantBookReq struct {
	ListingID  int64  `path:"id"`
	GuestEmail string `json:"guest_email" validate:"required,email"`
	CheckIn    string `json:"check_in" validate:"required"`
	CheckOut   string `json:"check_out" validate:"required"`
}

type BookingController struct {
	engine    *orm.Engine
	listings  *orm.Repository[Listing]
	bookings  *orm.Repository[Booking]
	disk      *storage.LocalDisk
	urlSecret string
}

func parseDateRange(checkIn, checkOut string) (int64, error) {
	inDate, err := time.Parse("2006-01-02", strings.TrimSpace(checkIn))
	if err != nil {
		return 0, forest.BadRequest("invalid check_in date (expected YYYY-MM-DD)")
	}
	outDate, err := time.Parse("2006-01-02", strings.TrimSpace(checkOut))
	if err != nil {
		return 0, forest.BadRequest("invalid check_out date (expected YYYY-MM-DD)")
	}
	nights := int64(outDate.Sub(inDate).Hours() / 24)
	if nights < 1 {
		return 0, forest.BadRequest("check_out must be after check_in")
	}
	return nights, nil
}

func (bc *BookingController) createBookingTx(
	ctx context.Context,
	listingID int64,
	guestEmail, checkIn, checkOut, status string,
	expiresAtUnix int64,
) (Booking, error) {
	nights, err := parseDateRange(checkIn, checkOut)
	if err != nil {
		return Booking{}, err
	}
	var bk Booking
	err = bc.engine.Transaction(ctx, func(txCtx context.Context) error {
		listing, err := bc.listings.FindByID(txCtx, listingID)
		if err != nil {
			return forest.NotFound("listing %d not found", listingID)
		}
		// Double-booking / overlap check: existing.check_in < new.check_out AND existing.check_out > new.check_in
		// for any active (pending or confirmed) booking.
		overlap, err := bc.bookings.Query().
			Filter(orm.And(
				ColBookingListingID.Eq(listing.ID),
				ColBookingStatus.In("pending", "confirmed"),
				ColBookingCheckIn.Lt(checkOut),
				ColBookingCheckOut.Gt(checkIn),
			)).
			Limit(1).
			FirstOrNil(txCtx)
		if err != nil {
			return err
		}
		if overlap != nil {
			return forest.Conflict("listing %d is already booked between %s and %s", listing.ID, overlap.CheckIn, overlap.CheckOut)
		}

		bk = Booking{
			ListingID:     listing.ID,
			GuestEmail:    strings.ToLower(strings.TrimSpace(guestEmail)),
			CheckIn:       checkIn,
			CheckOut:      checkOut,
			TotalCents:    listing.NightlyCents * nights,
			Status:        status,
			ExpiresAtUnix: expiresAtUnix,
		}
		return bc.bookings.Create(txCtx, &bk)
	})
	return bk, err
}

func (bc *BookingController) Routes(r *forest.Router) {
	r.POST("/listings", forest.Handle(func(c *forest.Ctx, req CreateListingReq) (Listing, error) {
		l := Listing{
			Title:        strings.TrimSpace(req.Title),
			Location:     strings.TrimSpace(req.Location),
			NightlyCents: req.NightlyCents,
			InstantBook:  req.InstantBook,
		}
		if err := bc.listings.Create(c.Context(), &l); err != nil {
			return Listing{}, err
		}
		return l, nil
	})).Summary("Create bookable property listing").Tags("Listings")

	r.GET("/listings/:id", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		l, err := bc.listings.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("listing not found")
		}
		return c.OK(l)
	}).Summary("Get listing details").Tags("Listings")

	// Multi-field upload via ctx.FileFields with SniffMIME: true stored on storage.LocalDisk
	r.POST("/listings/:id/photos", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		listing, err := bc.listings.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("listing not found")
		}

		fields, err := c.FileFields(
			forest.FileFieldSpec{
				Name:     "cover",
				MaxCount: 1,
				Required: true,
				Config: forest.FileUploadConfig{
					MaxSize:     5 << 20,
					AllowedMIME: []string{"image/png", "image/jpeg", "text/plain"},
					SniffMIME:   true,
				},
			},
			forest.FileFieldSpec{
				Name:     "gallery",
				MaxCount: 4,
				Required: false,
				Config: forest.FileUploadConfig{
					MaxSize:     5 << 20,
					AllowedMIME: []string{"image/png", "image/jpeg", "text/plain"},
					SniffMIME:   true,
				},
			},
		)
		if err != nil {
			return err
		}

		cover := fields["cover"][0]
		rawCover, err := cover.Bytes()
		if err != nil {
			return err
		}
		coverKey := fmt.Sprintf("listings/%d/cover_%s", listing.ID, filepath.Base(cover.Filename))
		if err := bc.disk.PutBytes(c.Context(), coverKey, rawCover, cover.ContentType); err != nil {
			return err
		}
		listing.CoverKey = coverKey
		if err := bc.listings.Update(c.Context(), listing); err != nil {
			return err
		}

		var galleryKeys []string
		for idx, gf := range fields["gallery"] {
			raw, err := gf.Bytes()
			if err != nil {
				return err
			}
			key := fmt.Sprintf("listings/%d/gallery_%d_%s", listing.ID, idx, filepath.Base(gf.Filename))
			if err := bc.disk.PutBytes(c.Context(), key, raw, gf.ContentType); err != nil {
				return err
			}
			galleryKeys = append(galleryKeys, key)
		}

		return c.Created(map[string]any{
			"listing_id":   listing.ID,
			"cover_key":    coverKey,
			"cover_mime":   cover.ContentType,
			"gallery_keys": galleryKeys,
		})
	}).Summary("Upload listing cover/gallery photos via FileFields + SniffMIME + LocalDisk").Tags("Listings")

	// Create pending booking with overlap check inside orm.Transaction + HMAC signed confirmation link
	r.POST("/bookings", forest.Handle(func(c *forest.Ctx, req CreateBookingReq) (map[string]any, error) {
		ttl := req.HoldTTLSeconds
		if ttl == 0 {
			ttl = 900 // default 15 minute hold
		}
		expiresAt := time.Now().UTC().Unix() + ttl
		bk, err := bc.createBookingTx(c.Context(), req.ListingID, req.GuestEmail, req.CheckIn, req.CheckOut, "pending", expiresAt)
		if err != nil {
			return nil, err
		}
		confirmURL, err := forest.TemporarySignedURL(
			fmt.Sprintf("/api/v1/bookings/%d/confirm", bk.ID),
			bc.urlSecret,
			30*time.Minute,
		)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"booking":     bk,
			"confirm_url": confirmURL,
		}, nil
	})).Summary("Create pending booking with overlap check and HMAC confirmation link").Tags("Bookings")

	// Feature-flagged Instant Book endpoint protected by flags.Guard("instant-book")
	r.POST("/listings/:id/instant-book", forest.Handle(func(c *forest.Ctx, req InstantBookReq) (Booking, error) {
		expiresAt := time.Now().UTC().Add(365 * 24 * time.Hour).Unix()
		return bc.createBookingTx(c.Context(), req.ListingID, req.GuestEmail, req.CheckIn, req.CheckOut, "confirmed", expiresAt)
	})).
		Guards(flags.Guard("instant-book")).
		Summary("Feature-flagged instant booking").Tags("Bookings")

	// Confirm pending booking via HMAC TemporarySignedURL
	r.GET("/bookings/:id/confirm", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		bk, err := bc.bookings.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("booking not found")
		}
		if bk.Status == "expired" {
			return forest.Conflict("booking has already expired")
		}
		bk.Status = "confirmed"
		if err := bc.bookings.Update(c.Context(), bk); err != nil {
			return err
		}
		return c.OK(bk)
	}).
		Guards(forest.SignedURLGuard(bc.urlSecret)).
		Summary("Confirm booking via HMAC TemporarySignedURL").Tags("Bookings")

	r.GET("/bookings/:id", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		bk, err := bc.bookings.Query().WhereEq("id", int64(id)).Preload("Listing").First(c.Context())
		if err != nil {
			return forest.NotFound("booking not found")
		}
		return c.OK(bk)
	}).Summary("Get booking status").Tags("Bookings")
}
