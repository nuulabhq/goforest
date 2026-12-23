package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/graphql"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type Company struct {
	orm.Model
	Name     string `orm:"notNull,index" json:"name"`
	Industry string `orm:"notNull" json:"industry"`
	Domain   string `orm:"unique,notNull" json:"domain"`
}

func (Company) TableName() string { return "companies" }

type Contact struct {
	orm.Model
	CompanyID int64    `orm:"notNull,index,fk:companies(id),onDelete:CASCADE" json:"company_id"`
	Name      string   `orm:"notNull" json:"name"`
	Email     string   `orm:"unique,notNull" json:"email"`
	Title     string   `json:"title,omitempty"`
	Company   *Company `orm:"belongsTo,foreignKey:company_id" json:"company,omitempty"`
}

func (Contact) TableName() string { return "contacts" }

type Deal struct {
	orm.Model
	CompanyID   int64    `orm:"notNull,index,fk:companies(id),onDelete:CASCADE" json:"company_id"`
	Title       string   `orm:"notNull,index" json:"title"`
	Stage       string   `orm:"notNull,index,default:'lead'" json:"stage"` // lead | qualified | proposal | won | lost
	AmountCents int64    `orm:"notNull,index" json:"amount_cents"`
	OwnerEmail  string   `orm:"notNull,index" json:"owner_email"`
	Company     *Company `orm:"belongsTo,foreignKey:company_id" json:"company,omitempty"`
}

func (Deal) TableName() string { return "deals" }

/* ───────────────────────── Drizzle-Style Typed Columns ───────────────────────── */

var (
	ColCompanyID     = orm.Column[int64]("id")
	ColDealTitle     = orm.Column[string]("title")
	ColDealStage     = orm.Column[string]("stage")
	ColDealAmount    = orm.Column[int64]("amount_cents")
	ColDealOwner     = orm.Column[string]("owner_email")
	ColContactCompID = orm.Column[int64]("company_id")
)

type CRMUser struct {
	Email string
	Role  string // "rep" | "manager"
}

func (u CRMUser) ToPrincipal() *auth.Principal {
	return &auth.Principal{
		Subject: u.Email,
		Roles:   []string{u.Role},
	}
}

/* ───────────────────────── App Config & Bootstrap ───────────────────────── */

type AppConfig struct {
	SQLiteDSN string
	JWTSecret string
}

type PineCRMApp struct {
	App              *forest.App
	Engine           *orm.Engine
	SQLDB            *sql.DB
	JWT              *auth.JWT
	Ability          *auth.Ability
	DataLoaderBatchN *atomic.Int64
}

func NewPineCRMApp(ctx context.Context, cfg AppConfig) (*PineCRMApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = "file:pinecrm?mode=memory&cache=shared"
	}
	if cfg.JWTSecret == "" {
		cfg.JWTSecret = "pinecrm-jwt-secret-32-bytes-ok!!"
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

	models := []any{Company{}, Contact{}, Deal{}}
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

	jwtSvc, err := auth.NewJWT(auth.JWTConfig{
		Secret: cfg.JWTSecret,
		Issuer: "pinecrm",
		TTL:    time.Hour,
	})
	if err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	jwtStrat := auth.NewJWTStrategy(auth.JWTStrategyConfig{
		Verifier:  jwtSvc,
		Extractor: auth.FromBearer(),
		Validate: func(_ *forest.Ctx, claims *auth.Claims) (any, error) {
			role := "rep"
			if len(claims.Roles) > 0 {
				role = claims.Roles[0]
			}
			return CRMUser{Email: claims.Subject, Role: role}, nil
		},
	})

	// CASL-style RBAC + ABAC Ability rules:
	// - Managers can update any deal.
	// - Sales reps can only update deals where OwnerEmail == principal.Subject.
	ability := auth.NewAbility().
		Allow("manager", "update", "deal").
		Allow("rep", "update", "deal", func(p *auth.Principal, target any) bool {
			d, ok := target.(*Deal)
			if !ok || d == nil {
				return false
			}
			return strings.EqualFold(d.OwnerEmail, p.Subject)
		})

	companyRepo := orm.NewRepository[Company](engine)
	contactRepo := orm.NewRepository[Contact](engine)
	dealRepo := orm.NewRepository[Deal](engine)
	dlBatches := &atomic.Int64{}

	crmMod := forest.NewModule("crm").Controllers(&CRMController{
		companies: companyRepo,
		contacts:  contactRepo,
		deals:     dealRepo,
		jwtSvc:    jwtSvc,
		ability:   ability,
	})

	gqlMod := graphql.Module(graphql.ModuleOptions{
		Path:               "/graphql",
		UseHTTPStatusCodes: true,
		Plugins:            []graphql.Plugin{graphql.TimingPlugin{}},
		Resolvers: []any{
			&PineCRMGraphQLResolver{
				companies: companyRepo,
				deals:     dealRepo,
				batches:   dlBatches,
			},
		},
	})

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		auth.PassportModule(jwtStrat),
		crmMod,
		gqlMod,
	},
		forest.WithName("PineCRM"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{
			Type:           forest.VersionURI,
			Prefix:         "v",
			DefaultVersion: "1",
		}),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "PineCRM B2B Sales Pipeline API",
			Version:     "1.0.0",
			Description: "Drizzle Col[T] filtering, CursorPaginate + Paginate, CASL Ability/PolicyGuard, GraphQL DataLoader, and CSV export",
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

	return &PineCRMApp{
		App:              app,
		Engine:           engine,
		SQLDB:            sqlDB,
		JWT:              jwtSvc,
		Ability:          ability,
		DataLoaderBatchN: dlBatches,
	}, nil
}

func (p *PineCRMApp) Close(ctx context.Context) error {
	_ = p.App.Close(ctx)
	return p.SQLDB.Close()
}

/* ───────────────────────── REST Controller ───────────────────────── */

type MintTokenReq struct {
	Email string `json:"email" validate:"required,email"`
	Role  string `json:"role" validate:"required,oneof=rep manager"`
}

type CreateCompanyReq struct {
	Name     string `json:"name" validate:"required,min=2"`
	Industry string `json:"industry" validate:"required,min=2"`
	Domain   string `json:"domain" validate:"required,min=3"`
}

type CreateContactReq struct {
	CompanyID int64  `json:"company_id" validate:"required,min=1"`
	Name      string `json:"name" validate:"required,min=2"`
	Email     string `json:"email" validate:"required,email"`
	Title     string `json:"title"`
}

type CreateDealReq struct {
	CompanyID   int64  `json:"company_id" validate:"required,min=1"`
	Title       string `json:"title" validate:"required,min=2"`
	Stage       string `json:"stage" validate:"omitempty,oneof=lead qualified proposal won lost"`
	AmountCents int64  `json:"amount_cents" validate:"required,min=1"`
	OwnerEmail  string `json:"owner_email" validate:"omitempty,email"`
}

type UpdateDealReq struct {
	ID          int64  `path:"id"`
	Title       string `json:"title"`
	Stage       string `json:"stage" validate:"omitempty,oneof=lead qualified proposal won lost"`
	AmountCents int64  `json:"amount_cents" validate:"omitempty,min=1"`
}

type CRMController struct {
	companies *orm.Repository[Company]
	contacts  *orm.Repository[Contact]
	deals     *orm.Repository[Deal]
	jwtSvc    *auth.JWT
	ability   *auth.Ability
}

func (cc *CRMController) Routes(r *forest.Router) {
	r.POST("/auth/token", forest.Handle(func(_ *forest.Ctx, req MintTokenReq) (map[string]any, error) {
		tok, err := cc.jwtSvc.Sign(auth.Claims{
			Subject: strings.ToLower(strings.TrimSpace(req.Email)),
			Roles:   []string{req.Role},
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{"access_token": tok}, nil
	})).Summary("Mint CRM rep/manager JWT").Tags("Auth")

	r.POST("/companies", forest.Handle(func(c *forest.Ctx, req CreateCompanyReq) (Company, error) {
		comp := Company{
			Name:     strings.TrimSpace(req.Name),
			Industry: strings.TrimSpace(req.Industry),
			Domain:   strings.ToLower(strings.TrimSpace(req.Domain)),
		}
		if err := cc.companies.Create(c.Context(), &comp); err != nil {
			return Company{}, forest.Conflict("company domain already exists: %v", err)
		}
		return comp, nil
	})).Guards(auth.AuthGuard("jwt")).Summary("Create company").Tags("Companies")

	r.POST("/contacts", forest.Handle(func(c *forest.Ctx, req CreateContactReq) (Contact, error) {
		ct := Contact{
			CompanyID: req.CompanyID,
			Name:      strings.TrimSpace(req.Name),
			Email:     strings.ToLower(strings.TrimSpace(req.Email)),
			Title:     strings.TrimSpace(req.Title),
		}
		if err := cc.contacts.Create(c.Context(), &ct); err != nil {
			return Contact{}, forest.Conflict("failed to create contact: %v", err)
		}
		loaded, err := cc.contacts.Query().WhereEq("id", ct.ID).Preload("Company").First(c.Context())
		if err != nil {
			return ct, nil
		}
		return *loaded, nil
	})).Guards(auth.AuthGuard("jwt")).Summary("Create contact with company relation").Tags("Contacts")

	r.POST("/deals", forest.Handle(func(c *forest.Ctx, req CreateDealReq) (Deal, error) {
		p, _ := auth.PrincipalFromCtx(c)
		owner := strings.ToLower(strings.TrimSpace(req.OwnerEmail))
		if owner == "" && p != nil {
			owner = p.Subject
		}
		stage := req.Stage
		if stage == "" {
			stage = "lead"
		}
		d := Deal{
			CompanyID:   req.CompanyID,
			Title:       strings.TrimSpace(req.Title),
			Stage:       stage,
			AmountCents: req.AmountCents,
			OwnerEmail:  owner,
		}
		if err := cc.deals.Create(c.Context(), &d); err != nil {
			return Deal{}, err
		}
		return d, nil
	})).Guards(auth.AuthGuard("jwt")).Summary("Create deal").Tags("Deals")

	// Drizzle Col[T] filtering (And + Between + ILike) + Offset Paginate
	r.GET("/deals", func(c *forest.Ctx) error {
		page, err := c.QueryInt("page", 1)
		if err != nil {
			return err
		}
		perPage, err := c.QueryInt("per_page", 20)
		if err != nil {
			return err
		}
		minAmt, err := c.QueryInt("min_amount", 0)
		if err != nil {
			return err
		}
		maxAmt, err := c.QueryInt("max_amount", 0)
		if err != nil {
			return err
		}
		q := strings.TrimSpace(c.Query("q"))
		stage := strings.TrimSpace(c.Query("stage"))

		var exprs []orm.Expr
		if q != "" {
			exprs = append(exprs, ColDealTitle.ILike("%"+q+"%"))
		}
		if minAmt > 0 && maxAmt > 0 {
			exprs = append(exprs, ColDealAmount.Between(int64(minAmt), int64(maxAmt)))
		} else if minAmt > 0 {
			exprs = append(exprs, ColDealAmount.Gte(int64(minAmt)))
		} else if maxAmt > 0 {
			exprs = append(exprs, ColDealAmount.Lte(int64(maxAmt)))
		}
		if stage != "" {
			exprs = append(exprs, ColDealStage.Eq(stage))
		}

		qb := cc.deals.Query().Preload("Company").OrderBy("id", orm.Asc)
		if len(exprs) > 0 {
			qb = qb.Filter(orm.And(exprs...))
		}
		res, err := qb.Paginate(c.Context(), page, perPage)
		if err != nil {
			return err
		}
		return c.OK(res)
	}).Guards(auth.AuthGuard("jwt")).Summary("Filter & paginate deals via Drizzle Col[T]").Tags("Deals")

	// Keyset / Cursor pagination via CursorPaginate
	r.GET("/deals/cursor", func(c *forest.Ctx) error {
		limit, err := c.QueryInt("limit", 2)
		if err != nil {
			return err
		}
		var afterCursor any
		if raw := strings.TrimSpace(c.Query("after")); raw != "" {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return forest.BadRequest("invalid after cursor")
			}
			afterCursor = n
		}
		cp, err := cc.deals.Query().Preload("Company").CursorPaginate(c.Context(), "id", afterCursor, limit)
		if err != nil {
			return err
		}
		return c.OK(cp)
	}).Guards(auth.AuthGuard("jwt")).Summary("Cursor-paginate deals").Tags("Deals")

	// CSV StreamableFile export
	r.GET("/deals/export.csv", func(c *forest.Ctx) error {
		deals, err := cc.deals.Query().Preload("Company").OrderBy("id", orm.Asc).Limit(5000).All(c.Context())
		if err != nil {
			return err
		}
		var buf bytes.Buffer
		w := csv.NewWriter(&buf)
		_ = w.Write([]string{"id", "title", "stage", "amount_cents", "owner_email", "company"})
		for _, d := range deals {
			compName := ""
			if d.Company != nil {
				compName = d.Company.Name
			}
			_ = w.Write([]string{
				strconv.FormatInt(d.ID, 10),
				d.Title,
				d.Stage,
				strconv.FormatInt(d.AmountCents, 10),
				d.OwnerEmail,
				compName,
			})
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return err
		}
		return c.SendStream(forest.NewStreamableBytes(
			buf.Bytes(),
			forest.WithStreamType("text/csv; charset=utf-8"),
			forest.WithStreamFilename("deals.csv"),
		))
	}).Guards(auth.AuthGuard("jwt")).Summary("Export deals pipeline as CSV StreamableFile").Tags("Deals")

	// Update deal protected by CASL Ability + PolicyGuard (rep owns deal OR manager)
	r.PATCH("/deals/:id", forest.Handle(func(c *forest.Ctx, req UpdateDealReq) (*Deal, error) {
		deal, ok := forest.GetAs[*Deal](c, "policy_deal")
		if !ok || deal == nil {
			var err error
			deal, err = cc.deals.FindByID(c.Context(), req.ID)
			if err != nil {
				return nil, forest.NotFound("deal not found")
			}
		}
		if req.Title != "" {
			deal.Title = strings.TrimSpace(req.Title)
		}
		if req.Stage != "" {
			deal.Stage = req.Stage
		}
		if req.AmountCents > 0 {
			deal.AmountCents = req.AmountCents
		}
		if err := cc.deals.Update(c.Context(), deal); err != nil {
			return nil, err
		}
		return deal, nil
	})).
		Guards(
			auth.AuthGuard("jwt"),
			auth.PolicyGuard(func(c *forest.Ctx, p *auth.Principal) (bool, error) {
				id, err := c.ParamInt("id")
				if err != nil {
					return false, err
				}
				deal, err := cc.deals.FindByID(c.Context(), int64(id))
				if err != nil {
					return false, forest.NotFound("deal not found")
				}
				c.Set("policy_deal", deal)
				return cc.ability.Can(p, "update", "deal", deal), nil
			}),
		).
		Summary("Update deal (CASL Ability + PolicyGuard)").Tags("Deals")
}

/* ───────────────────────── GraphQL Resolver (Query + Mutation + DataLoader) ───────────────────────── */

type GQLDeal struct {
	ID          int64  `json:"id"`
	CompanyID   int64  `json:"companyId"`
	Title       string `json:"title"`
	Stage       string `json:"stage"`
	AmountCents int64  `json:"amountCents"`
	OwnerEmail  string `json:"ownerEmail"`
}

type GQLCreateDealArgs struct {
	CompanyID   int64  `json:"companyId"`
	Title       string `json:"title"`
	Stage       string `json:"stage"`
	AmountCents int64  `json:"amountCents"`
}

type PineCRMGraphQLResolver struct {
	companies *orm.Repository[Company]
	deals     *orm.Repository[Deal]
	batches   *atomic.Int64
}

func (res *PineCRMGraphQLResolver) Register(s *graphql.Schema) {
	graphql.Query(s, "deals", func(c *forest.Ctx, _ graphql.NoArgs) ([]GQLDeal, error) {
		list, err := res.deals.Query().OrderBy("id", orm.Asc).Limit(100).All(c.Context())
		if err != nil {
			return nil, err
		}
		out := make([]GQLDeal, len(list))
		for i, d := range list {
			out[i] = GQLDeal{
				ID:          d.ID,
				CompanyID:   d.CompanyID,
				Title:       d.Title,
				Stage:       d.Stage,
				AmountCents: d.AmountCents,
				OwnerEmail:  d.OwnerEmail,
			}
		}
		return out, nil
	}, graphql.WithGuards(auth.AuthGuard("jwt")), graphql.WithDescription("List CRM deals"))

	graphql.Mutation(s, "createDeal", func(c *forest.Ctx, args GQLCreateDealArgs) (GQLDeal, error) {
		p, _ := auth.PrincipalFromCtx(c)
		stage := args.Stage
		if stage == "" {
			stage = "lead"
		}
		owner := "gql@pinecrm.dev"
		if p != nil && p.Subject != "" {
			owner = p.Subject
		}
		d := Deal{
			CompanyID:   args.CompanyID,
			Title:       args.Title,
			Stage:       stage,
			AmountCents: args.AmountCents,
			OwnerEmail:  owner,
		}
		if err := res.deals.Create(c.Context(), &d); err != nil {
			return GQLDeal{}, err
		}
		return GQLDeal{
			ID:          d.ID,
			CompanyID:   d.CompanyID,
			Title:       d.Title,
			Stage:       d.Stage,
			AmountCents: d.AmountCents,
			OwnerEmail:  d.OwnerEmail,
		}, nil
	}, graphql.WithGuards(auth.AuthGuard("jwt")), graphql.WithDescription("Create a new CRM deal"))

	graphql.FieldResolver(s, "companyName", func(c *forest.Ctx, parent GQLDeal, _ graphql.NoArgs) (string, error) {
		loader := graphql.UseDataLoader(c, "company_names", func(ctx context.Context, ids []int64) (map[int64]string, error) {
			res.batches.Add(1)
			comps, err := res.companies.Query().Filter(ColCompanyID.In(ids...)).Limit(len(ids)).All(ctx)
			if err != nil {
				return nil, err
			}
			out := make(map[int64]string, len(comps))
			for _, comp := range comps {
				out[comp.ID] = comp.Name
			}
			return out, nil
		})
		return loader.Load(c.Context(), parent.CompanyID)
	})
}
