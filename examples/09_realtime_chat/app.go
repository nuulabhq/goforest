package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/storage"
	"github.com/nuulabhq/goforest/trace"
)

/* ───────────────────────── Entities & DTOs ───────────────────────── */

// Channel represents a Slack/Discord-style chat channel in SQLite.
type Channel struct {
	orm.Model
	Name    string `orm:"notNull,unique" json:"name"`
	Private bool   `orm:"notNull" json:"private"`
}

func (Channel) TableName() string { return "channels" }

// Message represents a persisted chat message in a channel.
type Message struct {
	orm.Model
	ChannelID int64  `orm:"notNull,index" json:"channel_id"`
	Sender    string `orm:"notNull" json:"sender"`
	Body      string `orm:"notNull" json:"body"`
}

func (Message) TableName() string { return "messages" }

type CreateChannelReq struct {
	Name    string `json:"name" validate:"required,min=2,max=64"`
	Private bool   `json:"private"`
}

type SendMessageWSReq struct {
	ChannelID int64  `json:"channel_id" validate:"required,gt=0"`
	Body      string `json:"body" validate:"required,min=1,max=4000"`
}

type TypingWSReq struct {
	ChannelID int64 `json:"channel_id" validate:"required,gt=0"`
	Typing    bool  `json:"typing"`
}

/* ───────────────────────── App Configuration & Wiring ───────────────────────── */

// AppConfig configures HollowChat.
type AppConfig struct {
	SQLiteDSN   string
	MemberToken string
	URLSecret   string
}

// HollowChatApp bundles the Forest application, WebSocket gateway, storage disk, and repositories.
type HollowChatApp struct {
	App       *forest.App
	Engine    *orm.Engine
	SQLDB     *sql.DB
	Channels  *orm.Repository[Channel]
	Messages  *orm.Repository[Message]
	WSGateway *forest.WSGateway
	Disk      *storage.MemoryDisk
}

func parseChannelRoom(room string) (prefix string, chID int64, ok bool) {
	switch {
	case strings.HasPrefix(room, "private-ch:"):
		prefix = "private-ch:"
	case strings.HasPrefix(room, "presence-ch:"):
		prefix = "presence-ch:"
	default:
		return "", 0, false
	}
	id, err := strconv.ParseInt(strings.TrimPrefix(room, prefix), 10, 64)
	if err != nil || id <= 0 {
		return "", 0, false
	}
	return prefix, id, true
}

// NewHollowChatApp wires the realtime team chat application.
func NewHollowChatApp(ctx context.Context, cfg AppConfig) (*HollowChatApp, error) {
	if cfg.SQLiteDSN == "" {
		cfg.SQLiteDSN = fmt.Sprintf("file:hollowchat_%d?mode=memory&cache=shared", time.Now().UnixNano())
	}
	if cfg.MemberToken == "" {
		cfg.MemberToken = "hollow-member-token"
	}
	if cfg.URLSecret == "" {
		cfg.URLSecret = "hollowchat-file-secret-key"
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
	models := []any{Channel{}, Message{}}
	if err := engine.AutoMigrate(ctx, models...); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	if rep, err := engine.VerifyModels(ctx, models...); err != nil || rep.Err() != nil {
		_ = sqlDB.Close()
		if err != nil {
			return nil, fmt.Errorf("verify models: %w", err)
		}
		return nil, rep.Err()
	}

	channelRepo := orm.NewRepository[Channel](engine)
	msgRepo := orm.NewRepository[Message](engine)
	memDisk := storage.NewMemoryDisk("/api/files", cfg.URLSecret)
	storageMgr := storage.NewManager(memDisk)

	// WebSocket Gateway with private-ch:<id> & presence-ch:<id> channel auth + per-message WSGuard
	gw := forest.NewWSGateway(
		forest.WithWSOnConnect(func(client *forest.WSClient) {
			user := strings.TrimSpace(client.Ctx.Query("user"))
			if user == "" {
				user = strings.TrimSpace(client.Ctx.Header("X-Chat-User"))
			}
			token := strings.TrimSpace(client.Ctx.Query("token"))
			if token == "" {
				token = client.Ctx.BearerToken()
			}
			client.Set("user", user)
			client.Set("is_member", token == cfg.MemberToken)
		}),
		forest.WithWSChannelAuth(func(client *forest.WSClient, room string) (any, bool) {
			prefix, chID, ok := parseChannelRoom(room)
			if !ok {
				return nil, false
			}
			userRaw, _ := client.Get("user")
			user, _ := userRaw.(string)
			if user == "" {
				return nil, false
			}
			isMemberRaw, _ := client.Get("is_member")
			isMember, _ := isMemberRaw.(bool)

			ch, err := channelRepo.FindByID(client.Ctx.Context(), chID)
			if err != nil || ch == nil {
				return nil, false
			}
			if (prefix == "private-ch:" || ch.Private) && !isMember {
				return nil, false
			}
			return map[string]any{
				"user":       user,
				"channel_id": ch.ID,
				"channel":    ch.Name,
			}, true
		}),
	)

	// Per-message WSGuard verifying user identity and room membership
	requireRoomMember := func(client *forest.WSClient, msg forest.WSMessage) error {
		userRaw, _ := client.Get("user")
		user, _ := userRaw.(string)
		if user == "" {
			return forest.Unauthorized("chat username is required")
		}
		if msg.Room == "" {
			return forest.BadRequest("room is required for %s", msg.Event)
		}
		if !slices.Contains(client.Rooms(), msg.Room) {
			return forest.Forbidden("join room %q before sending %s", msg.Room, msg.Event)
		}
		return nil
	}

	// Typed msg:send handler: validates payload, persists Message to SQLite, broadcasts to room!
	forest.OnTyped(gw, "msg:send", func(client *forest.WSClient, req SendMessageWSReq) (any, error) {
		userRaw, _ := client.Get("user")
		sender, _ := userRaw.(string)

		msg := Message{
			ChannelID: req.ChannelID,
			Sender:    sender,
			Body:      req.Body,
		}
		if err := msgRepo.Create(context.Background(), &msg); err != nil {
			return nil, err
		}

		// Broadcast to all rooms matching this channel that the sender joined
		targets := []string{
			fmt.Sprintf("presence-ch:%d", req.ChannelID),
			fmt.Sprintf("private-ch:%d", req.ChannelID),
		}
		joined := client.Rooms()
		emitted := false
		for _, room := range targets {
			if slices.Contains(joined, room) {
				gw.To(room).Emit("msg:new", msg)
				emitted = true
			}
		}
		if !emitted {
			gw.To(fmt.Sprintf("presence-ch:%d", req.ChannelID)).Emit("msg:new", msg)
		}
		return msg, nil
	}, requireRoomMember)

	// Typed typing indicator handler
	forest.OnTyped(gw, "typing", func(client *forest.WSClient, req TypingWSReq) (any, error) {
		userRaw, _ := client.Get("user")
		sender, _ := userRaw.(string)
		evt := map[string]any{
			"channel_id": req.ChannelID,
			"sender":     sender,
			"typing":     req.Typing,
		}
		gw.To(fmt.Sprintf("presence-ch:%d", req.ChannelID)).Emit("typing", evt)
		return evt, nil
	}, requireRoomMember)

	// REST Controller under /api
	apiCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/channels", func(c *forest.Ctx) error {
			var req CreateChannelReq
			if err := c.BindJSON(&req); err != nil {
				return err
			}
			ch := Channel{
				Name:    strings.TrimSpace(req.Name),
				Private: req.Private,
			}
			if err := channelRepo.Create(c.Context(), &ch); err != nil {
				if strings.Contains(strings.ToLower(err.Error()), "unique") {
					return forest.Conflict("channel %q already exists", ch.Name)
				}
				return err
			}
			return c.Created(ch)
		}).Summary("Create a chat channel").Tags("Channels")

		r.GET("/channels", func(c *forest.Ctx) error {
			items, err := channelRepo.Query().OrderBy("id", orm.Asc).Limit(100).All(c.Context())
			if err != nil {
				return err
			}
			return c.OK(map[string]any{"items": items, "count": len(items)})
		}).Summary("List chat channels").Tags("Channels")

		// Cursor-paginated message history using ORM CursorPaginate
		r.GET("/channels/:id/messages", func(c *forest.Ctx) error {
			chID, err := c.ParamInt("id")
			if err != nil {
				return err
			}
			limit, err := c.QueryInt("limit", 20)
			if err != nil {
				return err
			}
			var afterCursor any
			if rawCursor := strings.TrimSpace(c.Query("cursor")); rawCursor != "" {
				parsed, err := strconv.ParseInt(rawCursor, 10, 64)
				if err != nil {
					return forest.BadRequest("invalid cursor %q", rawCursor)
				}
				afterCursor = parsed
			}
			page, err := msgRepo.Query().
				WhereEq("channel_id", int64(chID)).
				CursorPaginate(c.Context(), "id", afterCursor, limit)
			if err != nil {
				return err
			}
			return c.OK(page)
		}).Summary("Cursor-paginated channel message history").Tags("Messages")

		// Upload a file into storage.MemoryDisk
		r.POST("/channels/:id/files", func(c *forest.Ctx) error {
			chID, err := c.ParamInt("id")
			if err != nil {
				return err
			}
			if _, err := channelRepo.FindByID(c.Context(), int64(chID)); err != nil {
				if errors.Is(err, orm.ErrNotFound) {
					return forest.NotFound("channel %d not found", chID)
				}
				return err
			}
			uploaded, err := c.File("file", forest.FileUploadConfig{
				MaxSize: 5 << 20,
			})
			if err != nil {
				return err
			}
			data, err := uploaded.Bytes()
			if err != nil {
				return err
			}
			safeName := filepath.Base(uploaded.Filename)
			key := fmt.Sprintf("ch_%d/%d_%s", chID, time.Now().UnixNano(), safeName)
			if err := memDisk.PutBytes(c.Context(), key, data, uploaded.ContentType); err != nil {
				return err
			}
			return c.Created(map[string]any{
				"key":          key,
				"filename":     safeName,
				"size":         len(data),
				"content_type": uploaded.ContentType,
				"download_url": "/api/files/" + key,
			})
		}).Summary("Upload channel attachment to MemoryDisk").Tags("Files")

		// Stream file download via forest.StreamableFile
		r.GET("/files/*filepath", func(c *forest.Ctx) error {
			key := strings.TrimPrefix(c.Param("filepath"), "/")
			info, err := memDisk.Stat(c.Context(), key)
			if err != nil {
				if errors.Is(err, storage.ErrNotFound) {
					return forest.NotFound("file not found")
				}
				return err
			}
			rc, err := memDisk.Get(c.Context(), key)
			if err != nil {
				return forest.NotFound("file not found")
			}
			sf := forest.NewStreamableFile(
				rc,
				forest.WithStreamType(info.ContentType),
				forest.WithStreamFilename(filepath.Base(key)),
				forest.WithStreamLength(info.Size),
			)
			return c.SendStream(sf)
		}).Summary("Download uploaded file via StreamableFile").Tags("Files")
	})

	wsCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.GET("/ws", gw.Handler()).Summary("HollowChat WebSocket gateway").Tags("Realtime")
	})

	reg := metrics.NewMetrics()
	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)
	setGlobalFalse := false

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		storage.Module(storageMgr),
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		metrics.Module(reg),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		forest.NewModule("chat").Controllers(apiCtrl),
		forest.NewModule("realtime").SkipGlobalPrefix().Controllers(wsCtrl),
	},
		forest.WithName("HollowChat"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api"),
		forest.WithOpenAPI(forest.OpenAPIConfig{
			Title:       "HollowChat Realtime Team Chat API",
			Version:     "1.0.0",
			Description: "WebSocket presence/private chat gateway, cursor-paginated history, and MemoryDisk StreamableFile attachments",
		}),
		forest.WithHealthChecks(observe.ORMHealthCheck("sqlite", engine)),
	)

	app.Use(forest.Recover(app.Logger()), forest.RequestID(), forest.Helmet())
	app.UseInterceptors(trace.Interceptor(), metrics.Interceptor(reg))

	if err := app.Init(ctx); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}

	return &HollowChatApp{
		App:       app,
		Engine:    engine,
		SQLDB:     sqlDB,
		Channels:  channelRepo,
		Messages:  msgRepo,
		WSGateway: gw,
		Disk:      memDisk,
	}, nil
}

// Close shuts down HollowChat and closes SQLite.
func (h *HollowChatApp) Close(ctx context.Context) error {
	_ = h.App.Close(ctx)
	return h.SQLDB.Close()
}
