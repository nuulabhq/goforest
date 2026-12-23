package main

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/i18n"
	"github.com/nuulabhq/goforest/mail"
	"github.com/nuulabhq/goforest/notify"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type Board struct {
	orm.Model
	Key  string `orm:"unique,notNull,index" json:"key"`
	Name string `orm:"notNull" json:"name"`
}

func (Board) TableName() string { return "boards" }

type Label struct {
	orm.Model
	Name  string `orm:"unique,notNull" json:"name"`
	Color string `orm:"notNull,default:'#4f46e5'" json:"color"`
}

func (Label) TableName() string { return "labels" }

type Issue struct {
	orm.Model
	BoardID       int64   `orm:"notNull,index,fk:boards(id),onDelete:CASCADE" json:"board_id"`
	Title         string  `orm:"notNull" json:"title"`
	Status        string  `orm:"notNull,index,default:'todo'" json:"status"` // todo | in_progress | review | done
	AssigneeEmail string  `orm:"index" json:"assignee_email,omitempty"`
	Board         *Board  `orm:"belongsTo,foreignKey:board_id" json:"board,omitempty"`
	Labels        []Label `orm:"manyToMany:Label,joinTable:issue_labels,foreignKey:issue_id,joinKey:label_id" json:"labels,omitempty"`
}

func (Issue) TableName() string { return "issues" }

// IssueLabel models a row in the issue_labels join table created via explicit DDL.
type IssueLabel struct {
	IssueID int64 `json:"issue_id"`
	LabelID int64 `json:"label_id"`
}

var (
	ColIssueBoardID = orm.Column[int64]("board_id")
	ColIssueID      = orm.Column[int64]("id")
)

const createIssueLabelsDDL = `
CREATE TABLE IF NOT EXISTS "issue_labels" (
	"issue_id" INTEGER NOT NULL REFERENCES "issues"("id") ON DELETE CASCADE,
	"label_id" INTEGER NOT NULL REFERENCES "labels"("id") ON DELETE CASCADE,
	PRIMARY KEY ("issue_id", "label_id")
);`

/* ───────────────────────── Typed WebSocket Events ───────────────────────── */

type CardMoveReq struct {
	BoardID  int64  `json:"board_id" validate:"required,min=1"`
	IssueID  int64  `json:"issue_id" validate:"required,min=1"`
	ToStatus string `json:"to_status" validate:"required,oneof=todo in_progress review done"`
}

/* ───────────────────────── App Config & Bootstrap ───────────────────────── */

type AppConfig struct {
	SQLiteDSN  string
	MailDriver mail.Driver
}

type BirchBoardApp struct {
	App       *forest.App
	Engine    *orm.Engine
	SQLDB     *sql.DB
	FakeMail  *mail.FakeDriver
	Inbox     *notify.MemoryInboxStore
	WSGateway *forest.WSGateway
}

func NewBirchBoardApp(ctx context.Context, cfg AppConfig) (*BirchBoardApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = "file:birchboard?mode=memory&cache=shared"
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

	models := []any{Board{}, Label{}, Issue{}}
	if err := engine.AutoMigrate(ctx, models...); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	if _, err := engine.Exec(ctx, createIssueLabelsDDL); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("create issue_labels DDL: %w", err)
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
	mailDriver := cfg.MailDriver
	if mailDriver == nil {
		fakeMail = mail.NewFakeDriver()
		mailDriver = fakeMail
	}
	mailer := mail.New(mailDriver, "boards@birchboard.dev")
	inbox := notify.NewMemoryInboxStore()

	boardRepo := orm.NewRepository[Board](engine)
	labelRepo := orm.NewRepository[Label](engine)
	issueRepo := orm.NewRepository[Issue](engine)

	// Live WebSocket Gateway with presence-board:<id> channel authorization
	gw := forest.NewWSGateway(
		forest.WithWSChannelAuth(func(client *forest.WSClient, room string) (any, bool) {
			if !strings.HasPrefix(room, "presence-board:") {
				return nil, false
			}
			user := strings.TrimSpace(client.Ctx.Query("user"))
			if user == "" {
				return nil, false
			}
			idStr := strings.TrimPrefix(room, "presence-board:")
			boardID, err := strconv.ParseInt(idStr, 10, 64)
			if err != nil || boardID <= 0 {
				return nil, false
			}
			exists, err := boardRepo.Exists(client.Ctx.Context(), boardID)
			if err != nil || !exists {
				return nil, false
			}
			return map[string]any{"user": user, "board_id": boardID}, true
		}),
	)

	notifier := notify.NewDispatcher(
		notify.NewMailChannel(mailer),
		notify.NewDatabaseChannel(inbox),
		notify.NewRealtimeChannel(gw),
	)

	// Register typed WS event: card:move -> updates SQLite, broadcasts to room, dispatches multi-channel notification & returns ack
	forest.OnTyped(gw, "card:move", func(client *forest.WSClient, req CardMoveReq) (any, error) {
		ctx := client.Ctx.Context()
		issue, err := issueRepo.Query().
			Filter(orm.And(ColIssueID.Eq(req.IssueID), ColIssueBoardID.Eq(req.BoardID))).
			First(ctx)
		if err != nil {
			return nil, forest.NotFound("issue %d not found on board %d", req.IssueID, req.BoardID)
		}
		prevStatus := issue.Status
		issue.Status = req.ToStatus
		if err := issueRepo.Update(ctx, issue); err != nil {
			return nil, err
		}

		actor := client.Ctx.QueryDefault("user", "system@birchboard.dev")
		room := fmt.Sprintf("presence-board:%d", req.BoardID)
		movePayload := map[string]any{
			"issue_id":    issue.ID,
			"board_id":    issue.BoardID,
			"title":       issue.Title,
			"from_status": prevStatus,
			"to_status":   issue.Status,
			"moved_by":    actor,
		}
		gw.To(room).Emit("card:moved", movePayload)

		targetEmail := issue.AssigneeEmail
		if targetEmail == "" {
			targetEmail = actor
		}
		_ = notifier.Send(ctx, notify.Target{
			UserID: targetEmail,
			Email:  targetEmail,
			Room:   room,
		}, notify.Notification{
			Type:     "issue.moved",
			Title:    fmt.Sprintf("Issue #%d moved to %s", issue.ID, issue.Status),
			Body:     fmt.Sprintf("%s moved %q from %s to %s", actor, issue.Title, prevStatus, issue.Status),
			Channels: []string{"mail", "database", "realtime"},
			Data:     movePayload,
		})

		return map[string]any{
			"ok":          true,
			"issue_id":    issue.ID,
			"from_status": prevStatus,
			"to_status":   issue.Status,
		}, nil
	})

	// EN / ES / FR localization bundle with TN pluralization
	bundle := i18n.NewBundle("en").
		AddLocale("en", map[string]any{
			"board": map[string]any{
				"heading": "Board {name}",
			},
			"issues": map[string]any{
				"count": "no issues|1 issue|:count issues",
			},
		}).
		AddLocale("es", map[string]any{
			"board": map[string]any{
				"heading": "Tablero {name}",
			},
			"issues": map[string]any{
				"count": "sin incidencias|1 incidencia|:count incidencias",
			},
		}).
		AddLocale("fr", map[string]any{
			"board": map[string]any{
				"heading": "Tableau {name}",
			},
			"issues": map[string]any{
				"count": "aucun ticket|1 ticket|:count tickets",
			},
		})

	trackerMod := forest.NewModule("tracker").Controllers(&TrackerController{
		engine:   engine,
		boards:   boardRepo,
		labels:   labelRepo,
		issues:   issueRepo,
		inbox:    inbox,
		notifier: notifier,
	})

	realtimeMod := forest.NewModule("realtime").SkipGlobalPrefix().Controllers(forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/ws", gw.Handler()).
			Version(forest.VersionNeutral).
			Summary("BirchBoard live WebSocket gateway").Tags("Realtime")
	}))

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		mail.Module(mailer),
		notify.Module(notifier),
		i18n.Module(bundle),
		trackerMod,
		realtimeMod,
	},
		forest.WithName("BirchBoard"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithVersioning(forest.VersioningConfig{
			Type:           forest.VersionURI,
			Prefix:         "v",
			DefaultVersion: "1",
		}),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "BirchBoard Issue Tracker API",
			Version:     "1.0.0",
			Description: "ManyToMany Labels preload, live WSGateway presence rooms + OnTyped card:move, multi-channel notifications, and EN/ES/FR i18n",
		}),
		forest.WithHealthChecks(observe.ORMHealthCheck("sqlite", engine)),
	)

	app.Use(
		forest.Recover(app.Logger()),
		forest.RequestID(),
		forest.Helmet(),
		bundle.Middleware(),
	)

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &BirchBoardApp{
		App:       app,
		Engine:    engine,
		SQLDB:     sqlDB,
		FakeMail:  fakeMail,
		Inbox:     inbox,
		WSGateway: gw,
	}, nil
}

func (bb *BirchBoardApp) Close(ctx context.Context) error {
	_ = bb.App.Close(ctx)
	return bb.SQLDB.Close()
}

/* ───────────────────────── REST Controller ───────────────────────── */

type CreateBoardReq struct {
	Key  string `json:"key" validate:"required,min=2"`
	Name string `json:"name" validate:"required,min=2"`
}

type CreateLabelReq struct {
	Name  string `json:"name" validate:"required,min=2"`
	Color string `json:"color"`
}

type CreateIssueReq struct {
	BoardID       int64   `json:"board_id" validate:"required,min=1"`
	Title         string  `json:"title" validate:"required,min=2"`
	Status        string  `json:"status" validate:"omitempty,oneof=todo in_progress review done"`
	AssigneeEmail string  `json:"assignee_email" validate:"omitempty,email"`
	LabelIDs      []int64 `json:"label_ids"`
}

type TrackerController struct {
	engine   *orm.Engine
	boards   *orm.Repository[Board]
	labels   *orm.Repository[Label]
	issues   *orm.Repository[Issue]
	inbox    notify.InboxStore
	notifier *notify.Dispatcher
}

func (tc *TrackerController) Routes(r *forest.Router) {
	r.POST("/boards", forest.Handle(func(c *forest.Ctx, req CreateBoardReq) (Board, error) {
		b := Board{
			Key:  strings.ToUpper(strings.TrimSpace(req.Key)),
			Name: strings.TrimSpace(req.Name),
		}
		if err := tc.boards.Create(c.Context(), &b); err != nil {
			return Board{}, forest.Conflict("board key already exists: %v", err)
		}
		return b, nil
	})).Summary("Create issue board").Tags("Boards")

	r.POST("/labels", forest.Handle(func(c *forest.Ctx, req CreateLabelReq) (Label, error) {
		color := strings.TrimSpace(req.Color)
		if color == "" {
			color = "#4f46e5"
		}
		l := Label{
			Name:  strings.ToLower(strings.TrimSpace(req.Name)),
			Color: color,
		}
		if err := tc.labels.Create(c.Context(), &l); err != nil {
			return Label{}, forest.Conflict("label already exists: %v", err)
		}
		return l, nil
	})).Summary("Create issue label").Tags("Labels")

	r.POST("/issues", forest.Handle(func(c *forest.Ctx, req CreateIssueReq) (Issue, error) {
		status := req.Status
		if status == "" {
			status = "todo"
		}
		var iss Issue
		err := tc.engine.Transaction(c.Context(), func(txCtx context.Context) error {
			iss = Issue{
				BoardID:       req.BoardID,
				Title:         strings.TrimSpace(req.Title),
				Status:        status,
				AssigneeEmail: strings.ToLower(strings.TrimSpace(req.AssigneeEmail)),
			}
			if err := tc.issues.Create(txCtx, &iss); err != nil {
				return err
			}
			for _, lid := range req.LabelIDs {
				if _, err := tc.engine.Exec(txCtx, `INSERT OR IGNORE INTO "issue_labels" ("issue_id", "label_id") VALUES (?, ?)`, iss.ID, lid); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return Issue{}, err
		}

		loaded, err := tc.issues.Query().Filter(ColIssueID.Eq(iss.ID)).Preload("Board", "Labels").First(c.Context())
		if err != nil {
			return iss, nil
		}
		return *loaded, nil
	})).Summary("Create issue and attach ManyToMany labels").Tags("Issues")

	// List board issues with ManyToMany Preload("Labels") + EN/ES/FR i18n & TN pluralization
	r.GET("/boards/:id/issues", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		board, err := tc.boards.FindByID(c.Context(), int64(id))
		if err != nil {
			return forest.NotFound("board not found")
		}
		issues, err := tc.issues.Query().
			Filter(ColIssueBoardID.Eq(board.ID)).
			Preload("Board", "Labels").
			OrderBy("id", orm.Asc).
			Limit(200).
			All(c.Context())
		if err != nil {
			return err
		}
		return c.OK(map[string]any{
			"board":   board,
			"locale":  i18n.Locale(c),
			"heading": i18n.T(c, "board.heading", map[string]any{"name": board.Name}),
			"summary": i18n.TN(c, "issues.count", len(issues)),
			"issues":  issues,
		})
	}).Summary("List board issues with Preload('Labels') and localized summary").Tags("Issues")

	r.GET("/issues/:id", func(c *forest.Ctx) error {
		id, err := c.ParamInt("id")
		if err != nil {
			return err
		}
		iss, err := tc.issues.Query().Filter(ColIssueID.Eq(int64(id))).Preload("Board", "Labels").First(c.Context())
		if err != nil {
			return forest.NotFound("issue not found")
		}
		return c.OK(iss)
	}).Summary("Get issue with Board and ManyToMany Labels").Tags("Issues")

	r.GET("/notifications", func(c *forest.Ctx) error {
		user := strings.ToLower(strings.TrimSpace(c.Query("user")))
		if user == "" {
			return forest.BadRequest("query param 'user' is required")
		}
		items, err := tc.inbox.List(c.Context(), user)
		if err != nil {
			return err
		}
		unread, _ := tc.inbox.UnreadCount(c.Context(), user)
		return c.OK(map[string]any{"items": items, "unread": unread})
	}).Summary("List database inbox notifications for user").Tags("Notifications")
}
