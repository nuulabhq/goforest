package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/cqrs"
	"github.com/nuulabhq/goforest/mail"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/webhook"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type Product struct {
	orm.Model
	SKU        string `orm:"unique,notNull,index" json:"sku"`
	Vendor     string `orm:"notNull,index" json:"vendor"`
	Name       string `orm:"notNull" json:"name"`
	PriceCents int64  `orm:"notNull" json:"price_cents"`
	Stock      int64  `orm:"notNull" json:"stock"`
	Version    int64  `orm:"version" json:"version"`
}

func (Product) TableName() string { return "products" }

type Order struct {
	orm.Model
	CustomerEmail string      `orm:"notNull,index" json:"customer_email"`
	Status        string      `orm:"notNull,index,default:'pending'" json:"status"` // pending | paid | cancelled
	TotalCents    int64       `orm:"notNull" json:"total_cents"`
	DiscountCents int64       `orm:"notNull,default:0" json:"discount_cents"`
	PaymentRef    string      `json:"payment_ref,omitempty"`
	Items         []OrderItem `orm:"hasMany,foreignKey:order_id" json:"items,omitempty"`
}

func (Order) TableName() string { return "orders" }

type OrderItem struct {
	orm.Model
	OrderID   int64  `orm:"notNull,index,fk:orders(id),onDelete:CASCADE" json:"order_id"`
	ProductID int64  `orm:"notNull,index,fk:products(id),onDelete:CASCADE" json:"product_id"`
	SKU       string `orm:"notNull" json:"sku"`
	Quantity  int64  `orm:"notNull" json:"quantity"`
	UnitCents int64  `orm:"notNull" json:"unit_cents"`
}

func (OrderItem) TableName() string { return "order_items" }

var (
	ColProductSKU = orm.Column[string]("sku")
	ColProductID  = orm.Column[int64]("id")
	ColOrderID    = orm.Column[int64]("id")
)

const catalogCacheKey = "timbercart:hot_catalog"

/* ───────────────────────── CQRS Checkout Command ───────────────────────── */

type CheckoutLine struct {
	SKU             string `json:"sku" validate:"required"`
	Quantity        int64  `json:"quantity" validate:"required,min=1"`
	ExpectedVersion int64  `json:"expected_version,omitempty"`
}

type CheckoutCmd struct {
	CustomerEmail string
	PromoCode     string
	Items         []CheckoutLine
}

type CheckoutResult struct {
	Order      Order  `json:"order"`
	ReceiptURL string `json:"receipt_url"`
	PromoNote  string `json:"promo_note,omitempty"`
}

/* ───────────────────────── App Config & Bootstrap ───────────────────────── */

type AppConfig struct {
	SQLiteDSN     string
	URLSecret     string
	WebhookSecret string
	MailDriver    mail.Driver
}

type TimberCartApp struct {
	App          *forest.App
	Engine       *orm.Engine
	SQLDB        *sql.DB
	Cache        *cache.MemoryStore
	FakeMail     *mail.FakeDriver
	WebhookSec   string
	CatalogLoads *atomic.Int64
}

func NewTimberCartApp(ctx context.Context, cfg AppConfig) (*TimberCartApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = "file:timbercart?mode=memory&cache=shared"
	}
	if cfg.URLSecret == "" {
		cfg.URLSecret = "timbercart-signed-url-secret-key!"
	}
	if cfg.WebhookSecret == "" {
		cfg.WebhookSecret = "whsec_dGltYmVyY2FydC1wYXltZW50LXNlY3JldA=="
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

	models := []any{Product{}, Order{}, OrderItem{}}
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

	cacheStore := cache.NewMemory(cache.MemoryConfig{MaxEntries: 1024})
	var fakeMail *mail.FakeDriver
	mailDriver := cfg.MailDriver
	if mailDriver == nil {
		fakeMail = mail.NewFakeDriver()
		mailDriver = fakeMail
	}
	mailer := mail.New(mailDriver, "orders@timbercart.dev")

	productRepo := orm.NewRepository[Product](engine)
	orderRepo := orm.NewRepository[Order](engine)
	itemRepo := orm.NewRepository[OrderItem](engine)
	catalogLoads := &atomic.Int64{}

	storefrontMod := forest.NewModule("storefront").Controllers(func(cmdBus *cqrs.CommandBus) forest.Controller {
		return &StorefrontController{
			engine:       engine,
			products:     productRepo,
			orders:       orderRepo,
			cacheStore:   cacheStore,
			cmdBus:       cmdBus,
			urlSecret:    cfg.URLSecret,
			catalogLoads: catalogLoads,
		}
	})

	paymentsMod := forest.NewModule("payments").SkipGlobalPrefix().Controllers(&PaymentsWebhookController{
		engine:        engine,
		orders:        orderRepo,
		mailer:        mailer,
		webhookSecret: cfg.WebhookSecret,
		dedupe:        webhook.NewMemoryDedupeStore(),
	})

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		cache.Module(cacheStore),
		cqrs.Module(),
		mail.Module(mailer),
		storefrontMod,
		paymentsMod,
	},
		forest.WithName("TimberCart"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{
			Type:           forest.VersionURI,
			Prefix:         "v",
			DefaultVersion: "1",
		}),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "TimberCart Multi-Vendor E-Commerce API",
			Version:     "1.0.0",
			Description: "Multi-vendor catalog, CQRS checkout with optimistic locking & savepoints, and Standard Webhooks",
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

	cmdBus := forest.MustResolve[*cqrs.CommandBus](app.Container())
	wireCheckoutCQRS(cmdBus, engine, productRepo, orderRepo, itemRepo, cacheStore, mailer, cfg.URLSecret)

	return &TimberCartApp{
		App:          app,
		Engine:       engine,
		SQLDB:        sqlDB,
		Cache:        cacheStore,
		FakeMail:     fakeMail,
		WebhookSec:   cfg.WebhookSecret,
		CatalogLoads: catalogLoads,
	}, nil
}

func (tc *TimberCartApp) Close(ctx context.Context) error {
	_ = tc.App.Close(ctx)
	return tc.SQLDB.Close()
}

/* ───────────────────────── CQRS Checkout Handler (Transaction + SAVEPOINT) ───────────────────────── */

func wireCheckoutCQRS(
	cmdBus *cqrs.CommandBus,
	engine *orm.Engine,
	products *orm.Repository[Product],
	orders *orm.Repository[Order],
	items *orm.Repository[OrderItem],
	cacheStore cache.Store,
	mailer *mail.Mailer,
	urlSecret string,
) {
	cqrs.RegisterCommand(cmdBus, func(ctx context.Context, cmd CheckoutCmd) (CheckoutResult, error) {
		if len(cmd.Items) == 0 {
			return CheckoutResult{}, forest.BadRequest("checkout requires at least one item")
		}

		var order Order
		var orderItems []OrderItem
		var promoNote string

		err := engine.Transaction(ctx, func(txCtx context.Context) error {
			order = Order{
				CustomerEmail: strings.ToLower(strings.TrimSpace(cmd.CustomerEmail)),
				Status:        "pending",
				TotalCents:    0,
			}
			if err := orders.Create(txCtx, &order); err != nil {
				return err
			}

			var subtotal int64
			for _, line := range cmd.Items {
				// Reserve each item inside a nested Transaction (real SQL SAVEPOINT!)
				var reserved OrderItem
				err := engine.Transaction(txCtx, func(spCtx context.Context) error {
					prod, err := products.Query().Filter(ColProductSKU.Eq(line.SKU)).First(spCtx)
					if err != nil {
						return forest.NotFound("product SKU %q not found", line.SKU)
					}
					if line.ExpectedVersion > 0 && prod.Version != line.ExpectedVersion {
						return forest.Conflict("stale product version for %s: expected %d, actual %d", prod.SKU, line.ExpectedVersion, prod.Version)
					}
					if prod.Stock < line.Quantity {
						return forest.Conflict("insufficient stock for %s: requested %d, available %d", prod.SKU, line.Quantity, prod.Stock)
					}
					prod.Stock -= line.Quantity
					if err := products.Update(spCtx, prod); err != nil {
						if errors.Is(err, orm.ErrOptimisticLock) {
							return forest.Conflict("concurrent stock update for %s", prod.SKU)
						}
						return err
					}
					reserved = OrderItem{
						OrderID:   order.ID,
						ProductID: prod.ID,
						SKU:       prod.SKU,
						Quantity:  line.Quantity,
						UnitCents: prod.PriceCents,
					}
					return items.Create(spCtx, &reserved)
				})
				if err != nil {
					return err
				}
				subtotal += reserved.UnitCents * reserved.Quantity
				orderItems = append(orderItems, reserved)
			}

			// Optional promo code application inside a nested SAVEPOINT so an invalid
			// promo rolls back only its sub-transaction without aborting valid checkout!
			var discount int64
			if strings.TrimSpace(cmd.PromoCode) != "" {
				promoErr := engine.Transaction(txCtx, func(spCtx context.Context) error {
					if strings.EqualFold(strings.TrimSpace(cmd.PromoCode), "FOREST10") {
						discount = subtotal / 10
						promoNote = "FOREST10 applied (10% off)"
						return nil
					}
					return fmt.Errorf("invalid promo code %q", cmd.PromoCode)
				})
				if promoErr != nil {
					promoNote = "promo ignored: " + promoErr.Error()
				}
			}

			order.DiscountCents = discount
			order.TotalCents = subtotal - discount
			if err := orders.Update(txCtx, &order); err != nil {
				return err
			}
			order.Items = orderItems
			return nil
		})
		if err != nil {
			return CheckoutResult{}, err
		}

		// Invalidate hot catalog cache after stock changes
		_ = cacheStore.Delete(ctx, catalogCacheKey)

		receiptURL, err := forest.TemporarySignedURL(
			fmt.Sprintf("/api/v1/orders/%d/receipt", order.ID),
			urlSecret,
			30*time.Minute,
		)
		if err != nil {
			return CheckoutResult{}, err
		}

		_ = mailer.Send(ctx, mail.Message{
			To:      []string{order.CustomerEmail},
			Subject: fmt.Sprintf("TimberCart Order #%d Confirmed", order.ID),
			Text:    fmt.Sprintf("Thank you for your order #%d (total: %d cents). Receipt: %s", order.ID, order.TotalCents, receiptURL),
		})

		return CheckoutResult{
			Order:      order,
			ReceiptURL: receiptURL,
			PromoNote:  promoNote,
		}, nil
	})
}

/* ───────────────────────── Storefront & Orders Controller ───────────────────────── */

type CreateProductReq struct {
	SKU        string `json:"sku" validate:"required,min=2"`
	Vendor     string `json:"vendor" validate:"required,min=2"`
	Name       string `json:"name" validate:"required,min=2"`
	PriceCents int64  `json:"price_cents" validate:"required,min=1"`
	Stock      int64  `json:"stock" validate:"min=0"`
}

type CheckoutReq struct {
	CustomerEmail string         `json:"customer_email" validate:"required,email"`
	PromoCode     string         `json:"promo_code,omitempty"`
	Items         []CheckoutLine `json:"items" validate:"required,min=1"`
}

type StorefrontController struct {
	engine       *orm.Engine
	products     *orm.Repository[Product]
	orders       *orm.Repository[Order]
	cacheStore   cache.Store
	cmdBus       *cqrs.CommandBus
	urlSecret    string
	catalogLoads *atomic.Int64
}

func (sc *StorefrontController) Routes(r *forest.Router) {
	r.POST("/products", forest.Handle(func(c *forest.Ctx, req CreateProductReq) (Product, error) {
		p := Product{
			SKU:        strings.ToUpper(strings.TrimSpace(req.SKU)),
			Vendor:     strings.TrimSpace(req.Vendor),
			Name:       strings.TrimSpace(req.Name),
			PriceCents: req.PriceCents,
			Stock:      req.Stock,
		}
		if err := sc.products.Create(c.Context(), &p); err != nil {
			return Product{}, forest.Conflict("product SKU already exists: %v", err)
		}
		_ = sc.cacheStore.Delete(c.Context(), catalogCacheKey)
		return p, nil
	})).Summary("Create vendor product").Tags("Catalog")

	// Hot catalog cached with cache.Remember (singleflight stampede protection)
	r.GET("/catalog", func(c *forest.Ctx) error {
		prods, err := cache.Remember(c.Context(), sc.cacheStore, catalogCacheKey, 30*time.Second, func(ctx context.Context) ([]Product, error) {
			sc.catalogLoads.Add(1)
			return sc.products.Query().OrderBy("id", orm.Asc).Limit(200).All(ctx)
		})
		if err != nil {
			return err
		}
		return c.OK(map[string]any{
			"products":     prods,
			"loader_calls": sc.catalogLoads.Load(),
		})
	}).Summary("Browse hot catalog via cache.Remember").Tags("Catalog")

	r.POST("/orders/checkout", forest.Handle(func(c *forest.Ctx, req CheckoutReq) (CheckoutResult, error) {
		return cqrs.Execute[CheckoutCmd, CheckoutResult](c.Context(), sc.cmdBus, CheckoutCmd{
			CustomerEmail: req.CustomerEmail,
			PromoCode:     req.PromoCode,
			Items:         req.Items,
		})
	})).Summary("CQRS checkout reserving stock with optimistic locking + SAVEPOINT").Tags("Orders")

	r.GET("/orders/:id", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		ord, err := sc.orders.Query().Filter(ColOrderID.Eq(int64(id))).Preload("Items").First(c.Context())
		if err != nil {
			return forest.NotFound("order not found")
		}
		return c.OK(ord)
	}).Summary("Get order with items").Tags("Orders")

	r.GET("/orders/:id/receipt", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		ord, err := sc.orders.Query().Filter(ColOrderID.Eq(int64(id))).Preload("Items").First(c.Context())
		if err != nil {
			return forest.NotFound("order not found")
		}
		var b strings.Builder
		fmt.Fprintf(&b, "TIMBERCART RECEIPT #%d\n", ord.ID)
		fmt.Fprintf(&b, "Customer: %s\n", ord.CustomerEmail)
		fmt.Fprintf(&b, "Status: %s\n", ord.Status)
		if ord.PaymentRef != "" {
			fmt.Fprintf(&b, "PaymentRef: %s\n", ord.PaymentRef)
		}
		b.WriteString("Items:\n")
		for _, it := range ord.Items {
			fmt.Fprintf(&b, "  - %s x%d @ %d cents\n", it.SKU, it.Quantity, it.UnitCents)
		}
		fmt.Fprintf(&b, "Total: %d cents\n", ord.TotalCents)

		return c.SendStream(forest.NewStreamableBytes(
			[]byte(b.String()),
			forest.WithStreamType("text/plain; charset=utf-8"),
			forest.WithStreamFilename(fmt.Sprintf("receipt-%d.txt", ord.ID)),
		))
	}).
		Guards(forest.SignedURLGuard(sc.urlSecret)).
		Summary("Stream signed order receipt").Tags("Orders")
}

/* ───────────────────────── Payments Standard Webhook Controller ───────────────────────── */

type PaymentWebhookPayload struct {
	OrderID    int64  `json:"order_id" validate:"required,min=1"`
	PaymentRef string `json:"payment_ref" validate:"required"`
	PaidCents  int64  `json:"paid_cents" validate:"required,min=1"`
}

type PaymentsWebhookController struct {
	engine        *orm.Engine
	orders        *orm.Repository[Order]
	mailer        *mail.Mailer
	webhookSecret string
	dedupe        webhook.DedupeStore
}

func (pc *PaymentsWebhookController) Routes(r *forest.Router) {
	r.POST("/webhooks/payments", forest.Handle(func(c *forest.Ctx, req PaymentWebhookPayload) (map[string]any, error) {
		var ord *Order
		err := pc.engine.Transaction(c.Context(), func(txCtx context.Context) error {
			var err error
			ord, err = pc.orders.FindByID(txCtx, req.OrderID)
			if err != nil {
				return forest.NotFound("order %d not found", req.OrderID)
			}
			if req.PaidCents < ord.TotalCents {
				return forest.UnprocessableEntity("underpayment: got %d, want %d", req.PaidCents, ord.TotalCents)
			}
			ord.Status = "paid"
			ord.PaymentRef = req.PaymentRef
			return pc.orders.Update(txCtx, ord)
		})
		if err != nil {
			return nil, err
		}

		_ = pc.mailer.Send(c.Context(), mail.Message{
			To:      []string{ord.CustomerEmail},
			Subject: fmt.Sprintf("Payment Received for Order #%d", ord.ID),
			Text:    fmt.Sprintf("Your payment %s (%d cents) has been confirmed.", ord.PaymentRef, req.PaidCents),
		})

		return map[string]any{
			"order_id":    ord.ID,
			"status":      ord.Status,
			"payment_ref": ord.PaymentRef,
		}, nil
	})).
		Version(forest.VersionNeutral).
		Use(forest.RawBody(1 << 20)).
		Interceptors(webhook.VerifyInterceptor(webhook.VerifyConfig{
			Secrets:   []string{pc.webhookSecret},
			Tolerance: 5 * time.Minute,
			Dedupe:    pc.dedupe,
		})).
		Summary("Standard Webhooks payment confirmation with deduplication").Tags("Payments")
}
