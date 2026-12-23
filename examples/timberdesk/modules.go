package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/cache"
	"github.com/nuulabhq/goforest/cqrs"
	"github.com/nuulabhq/goforest/events"
	"github.com/nuulabhq/goforest/flags"
	"github.com/nuulabhq/goforest/graphql"
	"github.com/nuulabhq/goforest/i18n"
	"github.com/nuulabhq/goforest/mail"
	"github.com/nuulabhq/goforest/notify"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/storage"
	"github.com/nuulabhq/goforest/webhook"
)

/* ───────────────────────── CQRS Commands, Queries & Domain Events ───────────────────────── */

type CreateTicketCmd struct {
	TenantID int64
	AuthorID int64
	Title    string
	Body     string
	Priority string
	Tags     []string
}

type TicketCreatedEvent struct {
	Ticket   Ticket
	TenantID int64
	Author   *User
}

type ListTicketsQuery struct {
	TenantID int64
	Status   string
	Page     int
	PerPage  int
}

type ticketAggregate struct {
	cqrs.AggregateRoot
	ticket Ticket
}

/* ───────────────────────── 1. Auth Module (Passport + Refresh Rotation + Signed Verify URL) ───────────────────────── */

type RegisterReq struct {
	TenantName string `json:"tenant_name" validate:"required,min=2"`
	TenantSlug string `json:"tenant_slug" validate:"required,min=2"`
	Name       string `json:"name" validate:"required,min=2"`
	Email      string `json:"email" validate:"required,email"`
	Password   string `json:"password" validate:"required,min=8"`
}

type RefreshReq struct {
	RefreshToken string `json:"refresh_token" validate:"required"`
}

type AuthController struct {
	engine      *orm.Engine
	tenants     *orm.Repository[Tenant]
	users       *orm.Repository[User]
	jwtSvc      *auth.JWT
	refreshMgr  *auth.RefreshTokenManager
	mailer      *mail.Mailer
	urlSecret   string
}

func (ac *AuthController) Prefix() string { return "/auth" }

func (ac *AuthController) Routes(r *forest.Router) {
	r.POST("/register", forest.Handle(func(c *forest.Ctx, req RegisterReq) (map[string]any, error) {
		hash, err := auth.HashPassword(req.Password)
		if err != nil {
			return nil, err
		}
		var rnd [12]byte
		_, _ = rand.Read(rnd[:])
		apiKey := "td_" + hex.EncodeToString(rnd[:])

		var tenant Tenant
		var user User
		err = ac.engine.Transaction(c.Context(), func(txCtx context.Context) error {
			tenant = Tenant{
				Name:   req.TenantName,
				Slug:   strings.ToLower(strings.TrimSpace(req.TenantSlug)),
				Plan:   "free",
				APIKey: apiKey,
			}
			if err := ac.tenants.Create(txCtx, &tenant); err != nil {
				return forest.Conflict("tenant slug already exists: %v", err)
			}
			user = User{
				TenantID:     tenant.ID,
				Email:        strings.ToLower(strings.TrimSpace(req.Email)),
				Name:         req.Name,
				PasswordHash: hash,
				Role:         "admin",
				Verified:     false,
			}
			if err := ac.users.Create(txCtx, &user); err != nil {
				return forest.Conflict("email already registered: %v", err)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}

		verifyURL, err := forest.TemporarySignedURL(
			fmt.Sprintf("/api/v1/auth/verify?uid=%d", user.ID),
			ac.urlSecret,
			24*time.Hour,
		)
		if err != nil {
			return nil, err
		}
		_ = ac.mailer.Send(c.Context(), mail.Message{
			To:      []string{user.Email},
			Subject: "Verify your TimberDesk account",
			Text:    "Verify here: " + verifyURL,
			HTML:    fmt.Sprintf(`<p>Welcome %s! <a href="%s">Verify email</a></p>`, user.Name, verifyURL),
		})

		accessTok, err := ac.jwtSvc.Sign(auth.Claims{
			Subject: user.Email,
			Roles:   []string{user.Role},
			Meta:    map[string]any{"user_id": user.ID, "tenant_id": tenant.ID},
		})
		if err != nil {
			return nil, err
		}
		refreshTok, _, err := ac.refreshMgr.Issue(c.Context(), user.Email, map[string]any{"user_id": user.ID, "tenant_id": tenant.ID})
		if err != nil {
			return nil, err
		}

		return map[string]any{
			"tenant":        tenant,
			"user":          forest.Serialize(user),
			"api_key":       apiKey,
			"access_token":  accessTok,
			"refresh_token": refreshTok,
			"verify_url":    verifyURL,
		}, nil
	})).Summary("Register new tenant + admin user").Tags("Auth")

	r.GET("/verify", func(c *forest.Ctx) error {
		uid, err := c.QueryInt("uid", 0)
		if err != nil || uid <= 0 {
			return forest.BadRequest("missing uid")
		}
		u, err := ac.users.FindByID(c.Context(), int64(uid))
		if err != nil {
			return forest.NotFound("user not found")
		}
		u.Verified = true
		if err := ac.users.Update(c.Context(), u); err != nil {
			return err
		}
		return c.OK(map[string]any{"verified": true, "email": u.Email})
	}).Guards(forest.SignedURLGuard(ac.urlSecret)).Summary("Verify email via signed URL").Tags("Auth")

	r.POST("/login", func(c *forest.Ctx) error {
		u, ok := auth.User[User](c)
		if !ok {
			return forest.Unauthorized("login failed")
		}
		accessTok, err := ac.jwtSvc.Sign(auth.Claims{
			Subject: u.Email,
			Roles:   []string{u.Role},
			Meta:    map[string]any{"user_id": u.ID, "tenant_id": u.TenantID},
		})
		if err != nil {
			return err
		}
		refreshTok, _, err := ac.refreshMgr.Issue(c.Context(), u.Email, map[string]any{"user_id": u.ID, "tenant_id": u.TenantID})
		if err != nil {
			return err
		}
		return c.OK(map[string]any{
			"user":          forest.Serialize(u),
			"access_token":  accessTok,
			"refresh_token": refreshTok,
		})
	}).Guards(auth.AuthGuard("local")).Summary("Login via Passport LocalStrategy").Tags("Auth")

	r.POST("/refresh", forest.Handle(func(c *forest.Ctx, req RefreshReq) (map[string]any, error) {
		newRefresh, rec, err := ac.refreshMgr.Rotate(c.Context(), req.RefreshToken)
		if err != nil {
			if errors.Is(err, auth.ErrRefreshTokenReused) {
				return nil, forest.Unauthorized("refresh token reuse detected; all sessions in family revoked")
			}
			return nil, forest.Unauthorized("invalid or expired refresh token")
		}
		u, err := ac.users.Query().Filter(ColUserEmail.Eq(rec.Subject)).First(c.Context())
		if err != nil {
			return nil, forest.Unauthorized("user no longer exists")
		}
		accessTok, err := ac.jwtSvc.Sign(auth.Claims{
			Subject: u.Email,
			Roles:   []string{u.Role},
			Meta:    map[string]any{"user_id": u.ID, "tenant_id": u.TenantID},
		})
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"access_token":  accessTok,
			"refresh_token": newRefresh,
		}, nil
	})).Summary("Rotate refresh token with reuse detection").Tags("Auth")

	r.GET("/me", func(c *forest.Ctx) error {
		u, _ := auth.User[User](c)
		return c.OK(map[string]any{
			"user":     u,
			"strategy": auth.AuthStrategyName(c),
			"greeting": i18n.T(c, "auth.welcome", map[string]any{"name": u.Name}),
		})
	}).
		Guards(auth.AuthGuard("jwt", "api-key")).
		Interceptors(forest.SerializeInterceptor("public")).
		Summary("Get current authenticated user").Tags("Auth")
}

/* ───────────────────────── 2. Tickets Module (CQRS + Sagas + Storage + Stream + Flags + Cache) ───────────────────────── */

type CreateTicketReq struct {
	Title    string   `json:"title" validate:"required,min=3"`
	Body     string   `json:"body" validate:"required,min=3"`
	Priority string   `json:"priority" validate:"omitempty,oneof=low medium high urgent"`
	Tags     []string `json:"tags"`
}

type UpdateTicketReq struct {
	ID       int64  `path:"id"`
	Status   string `json:"status" validate:"omitempty,oneof=open in_progress resolved"`
	Priority string `json:"priority" validate:"omitempty,oneof=low medium high urgent"`
	Version  int64  `json:"version" validate:"required,min=1"`
}

type AddCommentReq struct {
	TicketID int64  `path:"id"`
	Body     string `json:"body" validate:"required,min=1"`
	Internal bool   `json:"internal"`
}

type TicketsController struct {
	tickets     *orm.Repository[Ticket]
	comments    *orm.Repository[Comment]
	attachments *orm.Repository[Attachment]
	disk        storage.Disk
	cmdBus      *cqrs.CommandBus
	queryBus    *cqrs.QueryBus
	cacheStore  cache.Store
	urlSecret   string
}

func (tc *TicketsController) Prefix() string { return "/tickets" }

func (tc *TicketsController) Routes(r *forest.Router) {
	r.POST("", forest.Handle(func(c *forest.Ctx, req CreateTicketReq) (Ticket, error) {
		u, _ := auth.User[User](c)
		prio := req.Priority
		if prio == "" {
			prio = "medium"
		}
		return cqrs.Execute[CreateTicketCmd, Ticket](c.Context(), tc.cmdBus, CreateTicketCmd{
			TenantID: u.TenantID,
			AuthorID: u.ID,
			Title:    req.Title,
			Body:     req.Body,
			Priority: prio,
			Tags:     req.Tags,
		})
	})).
		Guards(auth.AuthGuard("jwt", "api-key")).
		Summary("Create ticket (CQRS Command + Saga + Realtime)").Tags("Tickets")

	r.GET("", func(c *forest.Ctx) error {
		u, _ := auth.User[User](c)
		page, _ := c.QueryInt("page", 1)
		perPage, _ := c.QueryInt("per_page", 20)
		res, err := cqrs.Ask[ListTicketsQuery, orm.Page[Ticket]](c.Context(), tc.queryBus, ListTicketsQuery{
			TenantID: u.TenantID,
			Status:   c.Query("status"),
			Page:     page,
			PerPage:  perPage,
		})
		if err != nil {
			return err
		}
		return c.OK(map[string]any{
			"page":    res,
			"summary": i18n.TN(c, "tickets.count", int(res.Total)),
		})
	}).
		Guards(auth.AuthGuard("jwt", "api-key")).
		Summary("List tenant tickets (CQRS Query + Preload + i18n)").Tags("Tickets")

	// NDJSON zero-buffer streaming export using Go 1.23+ iter.Seq2 ORM Stream!
	r.GET("/export", func(c *forest.Ctx) error {
		u, _ := auth.User[User](c)
		return c.StreamNDJSON(func(emit func(v any) error) error {
			for tk, err := range tc.tickets.Scoped(ScopeForTenant(u.TenantID)).OrderBy("id", orm.Asc).Limit(1000).Stream(c.Context()) {
				if err != nil {
					return err
				}
				if err := emit(tk); err != nil {
					return err
				}
			}
			return nil
		})
	}).
		Guards(auth.AuthGuard("jwt", "api-key")).
		Summary("Stream tenant tickets as NDJSON").Tags("Tickets")

	r.GET("/:id", func(c *forest.Ctx) error {
		u, _ := auth.User[User](c)
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		tk, err := tc.tickets.Scoped(ScopeForTenant(u.TenantID)).
			Filter(ColTicketID.Eq(int64(id))).
			Preload("Author", "Comments", "Attachments").
			First(c.Context())
		if err != nil {
			return forest.NotFound("ticket not found")
		}
		return c.OK(tk)
	}).
		Guards(auth.AuthGuard("jwt", "api-key")).
		Interceptors(cache.InterceptorWithOptions(cache.InterceptorOptions{
			Store: tc.cacheStore,
			TTL:   30 * time.Second,
			KeyFunc: func(c *forest.Ctx) string {
				u, _ := auth.User[User](c)
				return fmt.Sprintf("t:%d:%s", u.TenantID, c.Path())
			},
		})).
		Summary("Get ticket with preloaded relations (cached)").Tags("Tickets")

	r.PATCH("/:id", forest.Handle(func(c *forest.Ctx, req UpdateTicketReq) (*Ticket, error) {
		u, _ := auth.User[User](c)
		tk, err := tc.tickets.Scoped(ScopeForTenant(u.TenantID)).
			Filter(ColTicketID.Eq(req.ID)).
			First(c.Context())
		if err != nil {
			return nil, forest.NotFound("ticket not found")
		}
		if tk.Version != req.Version {
			return nil, forest.Conflict("ticket version conflict (have %d, want %d)", req.Version, tk.Version)
		}
		if req.Status != "" {
			tk.Status = req.Status
		}
		if req.Priority != "" {
			tk.Priority = req.Priority
		}
		if err := tc.tickets.Update(c.Context(), tk); err != nil {
			return nil, err
		}
		return tk, nil
	})).
		Guards(auth.AuthGuard("jwt", "api-key"), auth.RolesGuard("admin", "agent")).
		Summary("Update ticket with optimistic locking & RBAC").Tags("Tickets")

	r.DELETE("/:id", func(c *forest.Ctx) error {
		u, _ := auth.User[User](c)
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		tk, err := tc.tickets.Scoped(ScopeForTenant(u.TenantID)).Filter(ColTicketID.Eq(int64(id))).First(c.Context())
		if err != nil {
			return forest.NotFound("ticket not found")
		}
		if err := tc.tickets.Delete(c.Context(), tk); err != nil {
			return err
		}
		return c.NoContent()
	}).
		Guards(auth.AuthGuard("jwt", "api-key"), auth.RolesGuard("admin")).
		Summary("Soft-delete ticket").Tags("Tickets")

	r.POST("/:id/comments", forest.Handle(func(c *forest.Ctx, req AddCommentReq) (Comment, error) {
		u, _ := auth.User[User](c)
		if _, err := tc.tickets.Scoped(ScopeForTenant(u.TenantID)).Filter(ColTicketID.Eq(req.TicketID)).First(c.Context()); err != nil {
			return Comment{}, forest.NotFound("ticket not found")
		}
		cm := Comment{TicketID: req.TicketID, AuthorID: u.ID, Body: req.Body, Internal: req.Internal}
		if err := tc.comments.Create(c.Context(), &cm); err != nil {
			return Comment{}, err
		}
		return cm, nil
	})).
		Guards(auth.AuthGuard("jwt", "api-key")).
		Summary("Add comment to ticket").Tags("Tickets")

	// Multipart upload (magic-byte SniffMIME) -> Storage Disk -> Signed Download URL
	r.POST("/:id/attachments", func(c *forest.Ctx) error {
		u, _ := auth.User[User](c)
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		if _, err := tc.tickets.Scoped(ScopeForTenant(u.TenantID)).Filter(ColTicketID.Eq(int64(id))).First(c.Context()); err != nil {
			return forest.NotFound("ticket not found")
		}
		up, err := c.File("file", forest.FileUploadConfig{
			MaxSize:     5 << 20,
			AllowedMIME: []string{"text/plain", "application/pdf", "image/png"},
			SniffMIME:   true,
		})
		if err != nil {
			return err
		}
		raw, err := up.Bytes()
		if err != nil {
			return err
		}
		key := fmt.Sprintf("tenant_%d/ticket_%d/%s", u.TenantID, id, up.Filename)
		if err := tc.disk.PutBytes(c.Context(), key, raw, up.ContentType); err != nil {
			return err
		}
		att := Attachment{
			TicketID:    int64(id),
			Filename:    up.Filename,
			StorageKey:  key,
			ContentType: up.ContentType,
			Size:        up.Size,
		}
		if err := tc.attachments.Create(c.Context(), &att); err != nil {
			return err
		}
		dlURL, err := forest.TemporarySignedURL(fmt.Sprintf("/api/v1/tickets/attachments/%d/download", att.ID), tc.urlSecret, 15*time.Minute)
		if err != nil {
			return err
		}
		return c.Created(map[string]any{"attachment": att, "download_url": dlURL})
	}).
		Guards(auth.AuthGuard("jwt", "api-key")).
		Summary("Upload ticket attachment (SniffMIME + Storage)").Tags("Tickets")

	r.GET("/attachments/:aid/download", func(c *forest.Ctx) error {
		aid, err := c.ParamInt("aid")
		if err != nil {
			return err
		}
		att, err := tc.attachments.FindByID(c.Context(), int64(aid))
		if err != nil {
			return forest.NotFound("attachment not found")
		}
		rc, err := tc.disk.Get(c.Context(), att.StorageKey)
		if err != nil {
			return forest.NotFound("stored object missing")
		}
		return c.SendStream(forest.NewStreamableFile(
			rc,
			forest.WithStreamType(att.ContentType),
			forest.WithStreamFilename(att.Filename),
			forest.WithStreamLength(att.Size),
		))
	}).
		Guards(forest.SignedURLGuard(tc.urlSecret)).
		Summary("Stream attachment via signed URL").Tags("Tickets")

	// Feature-flagged endpoint (Laravel Pennant style)
	r.POST("/:id/triage", func(c *forest.Ctx) error {
		u, _ := auth.User[User](c)
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		tk, err := tc.tickets.Scoped(ScopeForTenant(u.TenantID)).Filter(ColTicketID.Eq(int64(id))).First(c.Context())
		if err != nil {
			return forest.NotFound("ticket not found")
		}
		suggested := "medium"
		lower := strings.ToLower(tk.Title + " " + tk.Body)
		if strings.Contains(lower, "outage") || strings.Contains(lower, "down") || strings.Contains(lower, "urgent") {
			suggested = "urgent"
		}
		return c.OK(map[string]any{"ticket_id": tk.ID, "suggested_priority": suggested})
	}).
		Guards(
			auth.AuthGuard("jwt", "api-key"),
			flags.Guard("ai-triage", func(c *forest.Ctx) flags.Subject {
				u, _ := auth.User[User](c)
				return flags.Subject{Key: fmt.Sprintf("tenant:%d", u.TenantID)}
			}),
		).
		Summary("Feature-flagged AI ticket triage").Tags("Tickets")
}

/* ───────────────────────── 3. Billing Webhook Module (Standard Webhooks + Dedup + Tx) ───────────────────────── */

type BillingWebhookPayload struct {
	TenantSlug  string `json:"tenant_slug" validate:"required"`
	ExternalID  string `json:"external_id" validate:"required"`
	AmountCents int64  `json:"amount_cents" validate:"required,min=1"`
	Plan        string `json:"plan" validate:"required,oneof=pro enterprise"`
}

type BillingController struct {
	engine        *orm.Engine
	tenants       *orm.Repository[Tenant]
	invoices      *orm.Repository[Invoice]
	webhookSecret string
	dedupe        webhook.DedupeStore
	flagMgr       *flags.Manager
}

func (bc *BillingController) Routes(r *forest.Router) {
	// Signed incoming webhook (VersionNeutral, outside /api/v1)
	r.POST("/webhooks/billing", forest.Handle(func(c *forest.Ctx, req BillingWebhookPayload) (map[string]any, error) {
		var inv Invoice
		var tenantID int64
		err := bc.engine.Transaction(c.Context(), func(txCtx context.Context) error {
			t, err := bc.tenants.Query().Filter(ColTenantSlug.Eq(req.TenantSlug)).First(txCtx)
			if err != nil {
				return forest.NotFound("tenant %q not found", req.TenantSlug)
			}
			t.Plan = req.Plan
			if err := bc.tenants.Update(txCtx, t); err != nil {
				return err
			}
			tenantID = t.ID
			inv = Invoice{
				TenantID:    t.ID,
				ExternalID:  req.ExternalID,
				AmountCents: req.AmountCents,
				Plan:        req.Plan,
				Status:      "paid",
			}
			return bc.invoices.Create(txCtx, &inv)
		})
		if err != nil {
			return nil, err
		}
		// Automatically unlock "ai-triage" feature flag for upgraded pro/enterprise tenant!
		if bc.flagMgr != nil {
			_ = bc.flagMgr.Define(c.Context(), flags.Rule{
				Key:       "ai-triage",
				AllowKeys: []string{fmt.Sprintf("tenant:%d", tenantID)},
			})
		}
		return map[string]any{"upgraded": true, "plan": req.Plan, "invoice_id": inv.ID}, nil
	})).
		Version(forest.VersionNeutral).
		Use(forest.RawBody(1 << 20)).
		Interceptors(webhook.VerifyInterceptor(webhook.VerifyConfig{
			Secrets:   []string{bc.webhookSecret},
			Tolerance: 5 * time.Minute,
			Dedupe:    bc.dedupe,
		})).
		Summary("Signed billing webhook (Standard Webhooks + Dedup)").Tags("Billing")

	r.GET("/api/v1/billing/invoices", func(c *forest.Ctx) error {
		u, _ := auth.User[User](c)
		list, err := bc.invoices.Query().Filter(ColInvoiceTenant.Eq(u.TenantID)).Limit(100).All(c.Context())
		if err != nil {
			return err
		}
		return c.OK(map[string]any{"invoices": list})
	}).
		Version(forest.VersionNeutral).
		Guards(auth.AuthGuard("jwt", "api-key")).
		Summary("List tenant billing invoices").Tags("Billing")
}

/* ───────────────────────── 4. GraphQL Resolver (Query + Mutation + DataLoader) ───────────────────────── */

type GQLTicket struct {
	ID       int64  `json:"id"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Priority string `json:"priority"`
	AuthorID int64  `json:"authorId"`
}

type GQLCreateTicketArgs struct {
	Title    string `json:"title"`
	Body     string `json:"body"`
	Priority string `json:"priority"`
}

type TimberDeskGraphQLResolver struct {
	tickets *orm.Repository[Ticket]
	users   *orm.Repository[User]
	cmdBus  *cqrs.CommandBus
}

func (res *TimberDeskGraphQLResolver) Register(s *graphql.Schema) {
	graphql.Query(s, "tickets", func(c *forest.Ctx, _ graphql.NoArgs) ([]GQLTicket, error) {
		u, _ := auth.User[User](c)
		list, err := res.tickets.Scoped(ScopeForTenant(u.TenantID)).OrderBy("id", orm.Desc).Limit(50).All(c.Context())
		if err != nil {
			return nil, err
		}
		out := make([]GQLTicket, len(list))
		for i, tk := range list {
			out[i] = GQLTicket{ID: tk.ID, Title: tk.Title, Status: tk.Status, Priority: tk.Priority, AuthorID: tk.AuthorID}
		}
		return out, nil
	}, graphql.WithGuards(auth.AuthGuard("jwt", "api-key")), graphql.WithDescription("List tenant tickets"))

	graphql.Mutation(s, "createTicket", func(c *forest.Ctx, args GQLCreateTicketArgs) (GQLTicket, error) {
		u, _ := auth.User[User](c)
		prio := args.Priority
		if prio == "" {
			prio = "medium"
		}
		tk, err := cqrs.Execute[CreateTicketCmd, Ticket](c.Context(), res.cmdBus, CreateTicketCmd{
			TenantID: u.TenantID,
			AuthorID: u.ID,
			Title:    args.Title,
			Body:     args.Body,
			Priority: prio,
		})
		if err != nil {
			return GQLTicket{}, err
		}
		return GQLTicket{ID: tk.ID, Title: tk.Title, Status: tk.Status, Priority: tk.Priority, AuthorID: tk.AuthorID}, nil
	}, graphql.WithGuards(auth.AuthGuard("jwt", "api-key")), graphql.WithDescription("Create a new support ticket"))

	// N+1-free batched FieldResolver using graphql.UseDataLoader!
	graphql.FieldResolver(s, "authorName", func(c *forest.Ctx, parent GQLTicket, _ graphql.NoArgs) (string, error) {
		loader := graphql.UseDataLoader(c, "user_names", func(ctx context.Context, ids []int64) (map[int64]string, error) {
			users, err := res.users.Query().Filter(orm.Column[int64]("id").In(ids...)).Limit(len(ids)).All(ctx)
			if err != nil {
				return nil, err
			}
			out := make(map[int64]string, len(users))
			for _, u := range users {
				out[u.ID] = u.Name
			}
			return out, nil
		})
		return loader.Load(c.Context(), parent.AuthorID)
	})
}

/* ───────────────────────── 5. Notifications Inbox & Realtime WSGateway ───────────────────────── */

type InboxController struct {
	inbox notify.InboxStore
}

func (ic *InboxController) Prefix() string { return "/notifications" }

func (ic *InboxController) Routes(r *forest.Router) {
	r.GET("", func(c *forest.Ctx) error {
		u, _ := auth.User[User](c)
		uid := strconv.FormatInt(u.ID, 10)
		items, err := ic.inbox.List(c.Context(), uid)
		if err != nil {
			return err
		}
		unread, _ := ic.inbox.UnreadCount(c.Context(), uid)
		return c.OK(map[string]any{"items": items, "unread": unread})
	}).Guards(auth.AuthGuard("jwt", "api-key")).Summary("List in-app notifications").Tags("Notifications")
}

func wireTicketCQRSAndSagas(
	cmdBus *cqrs.CommandBus,
	queryBus *cqrs.QueryBus,
	sagaBus *cqrs.SagaBus,
	evBus *events.Bus,
	tickets *orm.Repository[Ticket],
	users *orm.Repository[User],
	notifier *notify.Dispatcher,
) {
	cqrs.RegisterCommand(cmdBus, func(ctx context.Context, cmd CreateTicketCmd) (Ticket, error) {
		agg := &ticketAggregate{
			ticket: Ticket{
				TenantID: cmd.TenantID,
				AuthorID: cmd.AuthorID,
				Title:    cmd.Title,
				Body:     cmd.Body,
				Status:   "open",
				Priority: cmd.Priority,
				Tags:     cmd.Tags,
			},
		}
		if err := tickets.Create(ctx, &agg.ticket); err != nil {
			return Ticket{}, err
		}
		author, _ := users.FindByID(ctx, cmd.AuthorID)
		agg.Record("ticket.created", TicketCreatedEvent{
			Ticket:   agg.ticket,
			TenantID: cmd.TenantID,
			Author:   author,
		})
		_ = agg.Commit(ctx, evBus)
		return agg.ticket, nil
	})

	cqrs.RegisterQuery(queryBus, func(ctx context.Context, q ListTicketsQuery) (orm.Page[Ticket], error) {
		qb := tickets.Scoped(ScopeForTenant(q.TenantID)).
			Preload("Author", "Comments").
			OrderBy("id", orm.Desc)
		if q.Status != "" {
			qb = qb.Filter(ColTicketStatus.Eq(q.Status))
		}
		p, err := qb.Paginate(ctx, q.Page, q.PerPage)
		if err != nil {
			return orm.Page[Ticket]{}, err
		}
		return *p, nil
	})

	// Reactive Saga: ticket.created -> Multi-channel notification (Mail + DB Inbox + WSGateway Realtime)!
	cqrs.OnSaga(sagaBus, "ticket.created", func(ctx context.Context, evt TicketCreatedEvent, _ *cqrs.CommandBus) error {
		email := ""
		uid := ""
		if evt.Author != nil {
			email = evt.Author.Email
			uid = strconv.FormatInt(evt.Author.ID, 10)
		}
		return notifier.Send(ctx, notify.Target{
			UserID: uid,
			Email:  email,
			Room:   fmt.Sprintf("presence-tenant:%d", evt.TenantID),
		}, notify.Notification{
			Type:     "ticket.created",
			Title:    fmt.Sprintf("New Ticket #%d: %s", evt.Ticket.ID, evt.Ticket.Title),
			Body:     evt.Ticket.Body,
			Channels: []string{"mail", "database", "realtime"},
			Data:     map[string]any{"ticket_id": evt.Ticket.ID, "priority": evt.Ticket.Priority},
		})
	})
}

var _ = http.StatusOK
