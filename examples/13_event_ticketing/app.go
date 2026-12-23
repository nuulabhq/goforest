package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/mail"
	"github.com/nuulabhq/goforest/orm"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type Event struct {
	orm.Model
	Name     string `orm:"notNull" json:"name"`
	Venue    string `orm:"notNull" json:"venue"`
	Capacity int    `orm:"notNull" json:"capacity"`
	Sold     int    `orm:"notNull,default:0" json:"sold"`
	Version  int64  `orm:"version,notNull" json:"version"`
}

func (Event) TableName() string { return "events" }

type TicketPass struct {
	orm.Model
	EventID     int64  `orm:"notNull,index,fk:events(id),onDelete:CASCADE" json:"event_id"`
	HolderEmail string `orm:"notNull,index" json:"holder_email"`
	Code        string `orm:"unique,notNull,index" json:"code"`
	CheckedIn   bool   `orm:"notNull,default:false" json:"checked_in"`
}

func (TicketPass) TableName() string { return "ticket_passes" }

/* ───────────────────────── Live Attendance SSE Hub ───────────────────────── */

type AttendanceSnapshot struct {
	EventID   int64 `json:"event_id"`
	CheckedIn int64 `json:"checked_in"`
	Sold      int   `json:"sold"`
	Capacity  int   `json:"capacity"`
}

type AttendanceHub struct {
	mu   sync.RWMutex
	subs map[int64]map[chan forest.SSEEvent]struct{}
}

func NewAttendanceHub() *AttendanceHub {
	return &AttendanceHub{subs: make(map[int64]map[chan forest.SSEEvent]struct{})}
}

func (h *AttendanceHub) Subscribe(eventID int64) (chan forest.SSEEvent, func()) {
	ch := make(chan forest.SSEEvent, 16)
	h.mu.Lock()
	if h.subs[eventID] == nil {
		h.subs[eventID] = make(map[chan forest.SSEEvent]struct{})
	}
	h.subs[eventID][ch] = struct{}{}
	h.mu.Unlock()

	unsub := func() {
		h.mu.Lock()
		if set, ok := h.subs[eventID]; ok {
			delete(set, ch)
			if len(set) == 0 {
				delete(h.subs, eventID)
			}
		}
		h.mu.Unlock()
	}
	return ch, unsub
}

func (h *AttendanceHub) Publish(snap AttendanceSnapshot) {
	raw, _ := json.Marshal(snap)
	ev := forest.SSEEvent{
		ID:    fmt.Sprintf("ev-%d-%d", snap.EventID, snap.CheckedIn),
		Event: "attendance",
		Data:  string(raw),
	}
	h.mu.RLock()
	for ch := range h.subs[snap.EventID] {
		select {
		case ch <- ev:
		default:
		}
	}
	h.mu.RUnlock()
}

/* ───────────────────────── App Config & Bootstrap ───────────────────────── */

type AppConfig struct {
	SQLiteDSN  string
	URLSecret  string
	MailDriver mail.Driver
}

type SpruceTixApp struct {
	App          *forest.App
	Engine       *orm.Engine
	SQLDB        *sql.DB
	Events       *orm.Repository[Event]
	Tickets      *orm.Repository[TicketPass]
	EventFactory *orm.Factory[Event]
	FakeMail     *mail.FakeDriver
	Hub          *AttendanceHub
	URLSecret    string
}

func NewSpruceTixApp(ctx context.Context, cfg AppConfig) (*SpruceTixApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = "file:sprucetix?mode=memory&cache=shared"
	}
	if cfg.URLSecret == "" {
		cfg.URLSecret = "sprucetix-checkin-qr-secret-32b!"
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
	models := []any{Event{}, TicketPass{}}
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

	var fakeMail *mail.FakeDriver
	driver := cfg.MailDriver
	if driver == nil {
		fakeMail = mail.NewFakeDriver()
		driver = fakeMail
	}
	mailer := mail.New(driver, "tickets@sprucetix.dev")

	eventRepo := orm.NewRepository[Event](engine)
	ticketRepo := orm.NewRepository[TicketPass](engine)
	hub := NewAttendanceHub()

	eventFactory := orm.NewFactory(eventRepo, func(seq int) Event {
		return Event{
			Name:     fmt.Sprintf("Forest Summit #%d", seq),
			Venue:    "Portland Redwood Hall",
			Capacity: 100,
			Sold:     0,
		}
	})

	tixMod := forest.NewModule("ticketing").Controllers(&TicketingController{
		engine:    engine,
		events:    eventRepo,
		tickets:   ticketRepo,
		mailer:    mailer,
		hub:       hub,
		urlSecret: cfg.URLSecret,
	})

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		mail.Module(mailer),
		tixMod,
	},
		forest.WithName("SpruceTix"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "SpruceTix Live Event Ticketing API",
			Version:     "1.0.0",
			Description: "Optimistically-locked ticketing, signed QR check-in, and live SSE attendance",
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

	return &SpruceTixApp{
		App:          app,
		Engine:       engine,
		SQLDB:        sqlDB,
		Events:       eventRepo,
		Tickets:      ticketRepo,
		EventFactory: eventFactory,
		FakeMail:     fakeMail,
		Hub:          hub,
		URLSecret:    cfg.URLSecret,
	}, nil
}

func (s *SpruceTixApp) Close(ctx context.Context) error {
	_ = s.App.Close(ctx)
	return s.SQLDB.Close()
}

/* ───────────────────────── Ticketing & Check-In Controller ───────────────────────── */

type PurchaseTicketReq struct {
	HolderEmail string `json:"holder_email" validate:"required,email"`
}

type TicketingController struct {
	engine    *orm.Engine
	events    *orm.Repository[Event]
	tickets   *orm.Repository[TicketPass]
	mailer    *mail.Mailer
	hub       *AttendanceHub
	urlSecret string
}

func (tc *TicketingController) Prefix() string { return "" }

func (tc *TicketingController) Routes(r *forest.Router) {
	r.GET("/events/:id", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		ev, err := tc.events.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("event not found")
		}
		checkedIn, err := tc.tickets.Query().
			WhereEq("event_id", ev.ID).
			WhereEq("checked_in", true).
			Count(c.Context())
		if err != nil {
			return err
		}
		return c.OK(map[string]any{
			"event":      ev,
			"checked_in": checkedIn,
		})
	}).Summary("Get event details and attendance count").Tags("Events")

	r.POST("/events/:id/purchase", forest.Handle(func(c *forest.Ctx, req PurchaseTicketReq) (map[string]any, error) {
		eventID, err := c.ParamInt("id")
		if err != nil {
			return nil, err
		}

		var ev *Event
		var pass TicketPass
		err = tc.engine.Transaction(c.Context(), func(txCtx context.Context) error {
			var err error
			ev, err = tc.events.FindByID(txCtx, int64(eventID))
			if err != nil {
				return forest.NotFound("event not found")
			}
			if ev.Sold >= ev.Capacity {
				return forest.Conflict("event %q is sold out (capacity %d)", ev.Name, ev.Capacity)
			}
			ev.Sold++
			if err := tc.events.Update(txCtx, ev); err != nil {
				if errors.Is(err, orm.ErrOptimisticLock) {
					return forest.Conflict("ticket inventory changed concurrently; please retry")
				}
				return err
			}

			var codeBytes [8]byte
			_, _ = rand.Read(codeBytes[:])
			code := "TIX-" + strings.ToUpper(hex.EncodeToString(codeBytes[:]))

			pass = TicketPass{
				EventID:     ev.ID,
				HolderEmail: strings.ToLower(strings.TrimSpace(req.HolderEmail)),
				Code:        code,
				CheckedIn:   false,
			}
			return tc.tickets.Create(txCtx, &pass)
		})
		if err != nil {
			return nil, err
		}

		checkinURL, err := forest.TemporarySignedURL(
			fmt.Sprintf("/api/checkin/%s", pass.Code),
			tc.urlSecret,
			48*time.Hour,
		)
		if err != nil {
			return nil, err
		}

		qrPayload := fmt.Sprintf("SPRUCETIX PASS\nEvent: %s\nVenue: %s\nHolder: %s\nCode: %s\nCheck-In URL: %s\n",
			ev.Name, ev.Venue, pass.HolderEmail, pass.Code, checkinURL)
		_ = tc.mailer.Send(c.Context(), mail.Message{
			To:      []string{pass.HolderEmail},
			Subject: fmt.Sprintf("Your Ticket for %s (%s)", ev.Name, pass.Code),
			Text:    qrPayload,
			Attachments: []mail.Attachment{
				{
					Filename:    fmt.Sprintf("ticket-%s.txt", pass.Code),
					ContentType: "text/plain",
					Data:        []byte(qrPayload),
				},
			},
		})

		return map[string]any{
			"ticket":      pass,
			"event_sold":  ev.Sold,
			"capacity":    ev.Capacity,
			"version":     ev.Version,
			"checkin_url": checkinURL,
		}, nil
	})).Summary("Purchase ticket with optimistic locking").Tags("Tickets")

	r.POST("/checkin/:code", func(c *forest.Ctx) error {
		code := strings.TrimSpace(c.Param("code"))
		var (
			pass      *TicketPass
			ev        *Event
			checkedIn int64
		)
		err := tc.engine.Transaction(c.Context(), func(txCtx context.Context) error {
			var err error
			pass, err = tc.tickets.Query().WhereEq("code", code).First(txCtx)
			if err != nil {
				return forest.NotFound("ticket pass not found")
			}
			if pass.CheckedIn {
				return forest.Conflict("ticket %s already checked in", pass.Code)
			}
			pass.CheckedIn = true
			if err := tc.tickets.Update(txCtx, pass); err != nil {
				return err
			}
			ev, err = tc.events.FindByID(txCtx, pass.EventID)
			if err != nil {
				return err
			}
			checkedIn, err = tc.tickets.Query().
				WhereEq("event_id", pass.EventID).
				WhereEq("checked_in", true).
				Count(txCtx)
			return err
		})
		if err != nil {
			return err
		}

		snap := AttendanceSnapshot{
			EventID:   ev.ID,
			CheckedIn: checkedIn,
			Sold:      ev.Sold,
			Capacity:  ev.Capacity,
		}
		tc.hub.Publish(snap)

		return c.OK(map[string]any{
			"checked_in":       true,
			"code":             pass.Code,
			"event_id":         ev.ID,
			"total_checked_in": checkedIn,
		})
	}).Guards(forest.SignedURLGuard(tc.urlSecret)).Summary("Check in attendee via signed QR URL").Tags("Check-In")

	r.GET("/events/:id/attendance/stream", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		ev, err := tc.events.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("event not found")
		}
		checkedIn, err := tc.tickets.Query().
			WhereEq("event_id", ev.ID).
			WhereEq("checked_in", true).
			Count(c.Context())
		if err != nil {
			return err
		}

		ch, unsub := tc.hub.Subscribe(ev.ID)
		defer unsub()

		stream, err := c.SSE()
		if err != nil {
			return err
		}
		initData, _ := json.Marshal(AttendanceSnapshot{
			EventID:   ev.ID,
			CheckedIn: checkedIn,
			Sold:      ev.Sold,
			Capacity:  ev.Capacity,
		})
		if err := stream.SendEvent(forest.SSEEvent{
			ID:    fmt.Sprintf("ev-%d-%d", ev.ID, checkedIn),
			Event: "attendance",
			Data:  string(initData),
		}); err != nil {
			return err
		}

		return stream.StreamChannel(c.Context(), ch, 15*time.Second)
	}).Summary("Stream live event attendance over SSE").Tags("Events")
}
