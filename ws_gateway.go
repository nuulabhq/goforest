package forest

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
)

// WSMessage is the structured JSON frame exchanged with a WSGateway
// (NestJS @SubscribeMessage + Laravel Reverb Channels envelope).
type WSMessage struct {
	Event string          `json:"event"`
	Room  string          `json:"room,omitempty"`
	Data  json.RawMessage `json:"data,omitempty"`
	AckID string          `json:"ack_id,omitempty"`
}

// WSReply is the outbound JSON frame emitted by WSGateway.
type WSReply struct {
	Event string `json:"event"`
	Room  string `json:"room,omitempty"`
	Data  any    `json:"data,omitempty"`
	AckID string `json:"ack_id,omitempty"`
	Error string `json:"error,omitempty"`
}

// PresenceMember describes an active client in a presence-* channel.
type PresenceMember struct {
	ClientID string `json:"client_id"`
	Info     any    `json:"info,omitempty"`
}

// WSGuard authorizes a WebSocket message or channel action before its handler runs.
type WSGuard func(client *WSClient, msg WSMessage) error

// WSHandlerFunc processes a subscribed WebSocket event and optionally returns an ack payload.
type WSHandlerFunc func(client *WSClient, msg WSMessage) (any, error)

// WSAdapter allows scaling WSGateway rooms horizontally across multiple servers
// (e.g. via Redis Pub/Sub).
type WSAdapter interface {
	Publish(ctx context.Context, room, event string, data any) error
	Subscribe(ctx context.Context, deliver func(room, event string, data any)) error
}

// WSChannelAuth authorizes joining private-* or presence-* rooms.
// Return allowed=true (and optional presenceInfo for presence-* channels) to permit joining.
type WSChannelAuth func(client *WSClient, room string) (presenceInfo any, allowed bool)

// WSClient represents a connected client managed by a WSGateway.
type WSClient struct {
	ID   string
	Conn *WSConn
	Ctx  *Ctx
	gw   *WSGateway

	mu    sync.RWMutex
	rooms map[string]struct{}
	meta  map[string]any
}

// Set stores per-connection metadata on the client.
func (c *WSClient) Set(key string, val any) {
	c.mu.Lock()
	if c.meta == nil {
		c.meta = make(map[string]any)
	}
	c.meta[key] = val
	c.mu.Unlock()
}

// Get retrieves per-connection metadata from the client.
func (c *WSClient) Get(key string) (any, bool) {
	c.mu.RLock()
	v, ok := c.meta[key]
	c.mu.RUnlock()
	return v, ok
}

// Emit sends an event frame directly to this client.
func (c *WSClient) Emit(event string, data any) error {
	return c.Conn.WriteJSON(WSReply{Event: event, Data: data})
}

// EmitRoom sends an event frame scoped to a room directly to this client.
func (c *WSClient) EmitRoom(room, event string, data any) error {
	return c.Conn.WriteJSON(WSReply{Event: event, Room: room, Data: data})
}

// Join subscribes this client to room (enforcing WSChannelAuth for private-*/presence-* channels).
func (c *WSClient) Join(room string) error {
	return c.gw.joinRoom(c, room)
}

// Leave unsubscribes this client from room.
func (c *WSClient) Leave(room string) {
	c.gw.leaveRoom(c, room)
}

// Rooms returns a snapshot of rooms this client has joined.
func (c *WSClient) Rooms() []string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]string, 0, len(c.rooms))
	for r := range c.rooms {
		out = append(out, r)
	}
	return out
}

// Subprotocol returns the negotiated WebSocket subprotocol for this client, or "".
func (c *WSClient) Subprotocol() string {
	if c == nil || c.Conn == nil {
		return ""
	}
	return c.Conn.Subprotocol()
}

type wsEventHandler struct {
	fn     WSHandlerFunc
	guards []WSGuard
}

// WSGateway provides NestJS @WebSocketGateway + Laravel Reverb realtime channels:
// event routing, typed DTO validation, per-message guards, rooms, private/presence
// channel authorization, and pluggable multi-node adapters.
type WSGateway struct {
	mu           sync.RWMutex
	clients      map[string]*WSClient
	rooms        map[string]map[string]*WSClient
	presence     map[string]map[string]any
	handlers     map[string]wsEventHandler
	globalGuards []WSGuard
	channelAuth  WSChannelAuth
	adapter      WSAdapter
	onConnect    func(*WSClient)
	onDisconnect func(*WSClient)
	upgradeOpts  WSUpgradeOptions
	drained      chan struct{} // non-nil once shutdown starts
	pending      int           // upgrades, handlers and socket closers, protected by mu
}

// WSGatewayOption configures a WSGateway.
type WSGatewayOption func(*WSGateway)

// WithWSChannelAuth configures authorization & presence metadata for private-* and presence-* channels.
func WithWSChannelAuth(fn WSChannelAuth) WSGatewayOption {
	return func(g *WSGateway) { g.channelAuth = fn }
}

// WithWSAdapter attaches a multi-node broadcast adapter (e.g. Redis Pub/Sub).
func WithWSAdapter(a WSAdapter) WSGatewayOption {
	return func(g *WSGateway) { g.adapter = a }
}

// WithWSOnConnect registers a lifecycle callback when a client connects.
func WithWSOnConnect(fn func(*WSClient)) WSGatewayOption {
	return func(g *WSGateway) { g.onConnect = fn }
}

// WithWSOnDisconnect registers a lifecycle callback when a client disconnects.
func WithWSOnDisconnect(fn func(*WSClient)) WSGatewayOption {
	return func(g *WSGateway) { g.onDisconnect = fn }
}

// WithWSUpgradeOptions configures WebSocket upgrade behavior (subprotocols,
// frame/message limits, timeouts, and heartbeat) for all connections handled
// by the gateway.
func WithWSUpgradeOptions(opts WSUpgradeOptions) WSGatewayOption {
	return func(g *WSGateway) { g.upgradeOpts = opts }
}

// WithWSSubprotocols configures server-preferred WebSocket subprotocols on the gateway.
func WithWSSubprotocols(protocols ...string) WSGatewayOption {
	return func(g *WSGateway) {
		g.upgradeOpts.Subprotocols = append([]string(nil), protocols...)
	}
}

// WithWSLimits configures separate per-frame and per-message payload limits on the gateway.
func WithWSLimits(maxFrameSize, maxMessageSize int64) WSGatewayOption {
	return func(g *WSGateway) {
		g.upgradeOpts.MaxFrameSize = maxFrameSize
		g.upgradeOpts.MaxMessageSize = maxMessageSize
	}
}

// WithWSHeartbeat enables automatic ping/pong heartbeats for gateway connections.
func WithWSHeartbeat(interval, pongTimeout time.Duration) WSGatewayOption {
	return func(g *WSGateway) {
		g.upgradeOpts.PingInterval = interval
		g.upgradeOpts.PongTimeout = pongTimeout
	}
}

// WithWSReadTimeout configures per-frame read deadlines for gateway connections.
func WithWSReadTimeout(d time.Duration) WSGatewayOption {
	return func(g *WSGateway) { g.upgradeOpts.ReadTimeout = d }
}

// WithWSWriteTimeout configures per-frame write deadlines for gateway connections.
func WithWSWriteTimeout(d time.Duration) WSGatewayOption {
	return func(g *WSGateway) { g.upgradeOpts.WriteTimeout = d }
}

// NewWSGateway constructs a new WebSocket Gateway.
func NewWSGateway(opts ...WSGatewayOption) *WSGateway {
	g := &WSGateway{
		clients:  make(map[string]*WSClient),
		rooms:    make(map[string]map[string]*WSClient),
		presence: make(map[string]map[string]any),
		handlers: make(map[string]wsEventHandler),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(g)
		}
	}
	return g
}

// Guards registers gateway-wide guards executed before every subscribed event handler.
func (g *WSGateway) Guards(guards ...WSGuard) *WSGateway {
	g.mu.Lock()
	g.globalGuards = append(g.globalGuards, guards...)
	g.mu.Unlock()
	return g
}

// On subscribes a handler to a named event (NestJS @SubscribeMessage equivalent).
func (g *WSGateway) On(event string, fn WSHandlerFunc, guards ...WSGuard) *WSGateway {
	g.mu.Lock()
	g.handlers[event] = wsEventHandler{fn: fn, guards: guards}
	g.mu.Unlock()
	return g
}

// OnTyped registers a typed WebSocket event handler that automatically unmarshals
// msg.Data into Req and validates it with forest.Validate before invoking fn.
func OnTyped[Req any](g *WSGateway, event string, fn func(client *WSClient, req Req) (any, error), guards ...WSGuard) *WSGateway {
	return g.On(event, func(client *WSClient, msg WSMessage) (any, error) {
		var req Req
		if len(msg.Data) > 0 {
			if err := json.Unmarshal(msg.Data, &req); err != nil {
				return nil, BadRequest("invalid message payload: %v", err)
			}
		}
		if err := Validate(&req); err != nil {
			return nil, err
		}
		return fn(client, req)
	}, guards...)
}

// StartAdapter begins listening on the configured WSAdapter for cross-node broadcasts.
func (g *WSGateway) StartAdapter(ctx context.Context) error {
	if g.adapter == nil {
		return nil
	}
	return g.adapter.Subscribe(ctx, func(room, event string, data any) {
		if room == "" {
			g.deliverLocalAll(event, data)
		} else {
			g.deliverLocalRoom(room, event, data)
		}
	})
}

// RoomEmitter scopes emissions to a single room (`gw.To("room:1").Emit("chat", msg)`).
type RoomEmitter struct {
	gw   *WSGateway
	room string
}

// To targets a specific room/channel for broadcasting.
func (g *WSGateway) To(room string) RoomEmitter {
	return RoomEmitter{gw: g, room: room}
}

// Emit broadcasts event + data to all clients in the target room (and via WSAdapter if configured).
func (re RoomEmitter) Emit(event string, data any) {
	if re.gw.adapter != nil {
		_ = re.gw.adapter.Publish(context.Background(), re.room, event, data)
		return
	}
	re.gw.deliverLocalRoom(re.room, event, data)
}

// Broadcast emits event + data to every connected client on the gateway.
func (g *WSGateway) Broadcast(event string, data any) {
	if g.adapter != nil {
		_ = g.adapter.Publish(context.Background(), "", event, data)
		return
	}
	g.deliverLocalAll(event, data)
}

func (g *WSGateway) deliverLocalAll(event string, data any) {
	g.mu.RLock()
	list := make([]*WSClient, 0, len(g.clients))
	for _, c := range g.clients {
		list = append(list, c)
	}
	g.mu.RUnlock()
	for _, c := range list {
		_ = c.Emit(event, data)
	}
}

func (g *WSGateway) deliverLocalRoom(room, event string, data any) {
	g.mu.RLock()
	members := g.rooms[room]
	list := make([]*WSClient, 0, len(members))
	for _, c := range members {
		list = append(list, c)
	}
	g.mu.RUnlock()
	for _, c := range list {
		_ = c.EmitRoom(room, event, data)
	}
}

// Presence returns the active presence members currently joined to room.
func (g *WSGateway) Presence(room string) []PresenceMember {
	g.mu.RLock()
	defer g.mu.RUnlock()
	pm := g.presence[room]
	out := make([]PresenceMember, 0, len(pm))
	for cid, info := range pm {
		out = append(out, PresenceMember{ClientID: cid, Info: info})
	}
	return out
}

// Count returns the number of connected clients.
func (g *WSGateway) Count() int {
	g.mu.RLock()
	n := len(g.clients)
	g.mu.RUnlock()
	return n
}

func (g *WSGateway) joinRoom(client *WSClient, room string) error {
	room = strings.TrimSpace(room)
	if room == "" {
		return BadRequest("room name is required")
	}
	isPrivate := strings.HasPrefix(room, "private-")
	isPresence := strings.HasPrefix(room, "presence-")
	var presenceInfo any
	if isPrivate || isPresence {
		if g.channelAuth == nil {
			return Forbidden("channel %q requires WSChannelAuth", room)
		}
		info, ok := g.channelAuth(client, room)
		if !ok {
			return Forbidden("unauthorized to join channel %q", room)
		}
		presenceInfo = info
	}

	g.mu.Lock()
	if g.rooms[room] == nil {
		g.rooms[room] = make(map[string]*WSClient)
	}
	g.rooms[room][client.ID] = client
	if isPresence {
		if g.presence[room] == nil {
			g.presence[room] = make(map[string]any)
		}
		g.presence[room][client.ID] = presenceInfo
	}
	g.mu.Unlock()

	client.mu.Lock()
	client.rooms[room] = struct{}{}
	client.mu.Unlock()

	if isPresence {
		g.To(room).Emit("presence:join", PresenceMember{ClientID: client.ID, Info: presenceInfo})
	}
	return nil
}

func (g *WSGateway) leaveRoom(client *WSClient, room string) {
	isPresence := strings.HasPrefix(room, "presence-")
	var info any
	var hadPresence bool

	g.mu.Lock()
	if m, ok := g.rooms[room]; ok {
		delete(m, client.ID)
		if len(m) == 0 {
			delete(g.rooms, room)
		}
	}
	if isPresence {
		if pm, ok := g.presence[room]; ok {
			info, hadPresence = pm[client.ID]
			delete(pm, client.ID)
			if len(pm) == 0 {
				delete(g.presence, room)
			}
		}
	}
	g.mu.Unlock()

	client.mu.Lock()
	delete(client.rooms, room)
	client.mu.Unlock()

	if hadPresence {
		g.To(room).Emit("presence:leave", PresenceMember{ClientID: client.ID, Info: info})
	}
}

func (g *WSGateway) disconnectClient(client *WSClient) {
	rooms := client.Rooms()
	for _, r := range rooms {
		g.leaveRoom(client, r)
	}
	g.mu.Lock()
	delete(g.clients, client.ID)
	onDisc := g.onDisconnect
	g.mu.Unlock()
	if onDisc != nil {
		onDisc(client)
	}
}

// Shutdown rejects new upgrades and attempts a Going Away close on each client.
// A stalled writer or expired shutdown budget forces a transport close.
// The context bounds the wait for handlers and disconnect callbacks. Calling
// Shutdown again waits for the same drain, including any outstanding callbacks.
func (g *WSGateway) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	g.mu.Lock()
	if g.drained == nil {
		g.drained = make(chan struct{})
		for _, client := range g.clients {
			g.pending++
			go func(conn *WSConn) {
				defer g.finished()
				interrupt := context.AfterFunc(ctx, func() { _ = conn.conn.Close() })
				defer interrupt()
				_ = conn.CloseWithCode(WSCloseGoingAway, "server shutting down")
			}(client.Conn)
		}
		if g.pending == 0 {
			close(g.drained)
		}
	}
	drained := g.drained
	g.mu.Unlock()

	select {
	case <-drained:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// finished releases one admission. No extra waiter goroutine survives a
// Shutdown deadline, even if user code never returns from a callback.
func (g *WSGateway) finished() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pending--
	if g.drained != nil && g.pending == 0 {
		close(g.drained)
	}
}

// Close shuts down the gateway and waits for active connections to drain.
func (g *WSGateway) Close() error {
	return g.Shutdown(context.Background())
}

// Handler returns a Forest HandlerFunc that upgrades HTTP requests to WebSockets
// and drives the WSGateway message loop.
func (g *WSGateway) Handler() HandlerFunc {
	return func(ctx *Ctx) error {
		g.mu.Lock()
		if g.drained != nil {
			g.mu.Unlock()
			return ServiceUnavailable("websocket gateway is shutting down")
		}
		g.pending++
		upgradeOpts := g.upgradeOpts
		g.mu.Unlock()
		defer g.finished()

		conn, err := ctx.UpgradeWebSocketWith(upgradeOpts)
		if err != nil {
			return err
		}
		var idBytes [8]byte
		_, _ = rand.Read(idBytes[:])
		client := &WSClient{
			ID:    "ws_" + hex.EncodeToString(idBytes[:]),
			Conn:  conn,
			Ctx:   ctx,
			gw:    g,
			rooms: make(map[string]struct{}),
		}

		g.mu.Lock()
		if g.drained != nil {
			g.mu.Unlock()
			_ = conn.CloseWithCode(WSCloseGoingAway, "server shutting down")
			return nil
		}
		g.clients[client.ID] = client
		onConn := g.onConnect
		g.mu.Unlock()
		defer g.disconnectClient(client)
		defer conn.Close()

		if onConn != nil {
			conn.dispatch.Add(1)
			onConn(client)
			conn.dispatch.Add(1)
		}

		for !conn.closed.Load() {
			op, raw, err := conn.ReadMessage()
			if err != nil || conn.closed.Load() {
				return nil
			}
			if op != WSText && op != WSBinary {
				continue
			}
			conn.dispatch.Add(1)
			var msg WSMessage
			if err := json.Unmarshal(raw, &msg); err != nil {
				_ = conn.WriteJSON(WSReply{Event: "error", Error: fmt.Sprintf("invalid JSON frame: %v", err)})
			} else {
				g.dispatchMessage(client, msg)
			}
			conn.dispatch.Add(1)
		}
		return nil
	}
}

func (g *WSGateway) dispatchMessage(client *WSClient, msg WSMessage) {
	// Built-in channel subscription controls
	switch msg.Event {
	case "join":
		if err := client.Join(msg.Room); err != nil {
			_ = client.Conn.WriteJSON(WSReply{Event: "error", Room: msg.Room, AckID: msg.AckID, Error: err.Error()})
			return
		}
		if msg.AckID != "" {
			_ = client.Conn.WriteJSON(WSReply{Event: "ack", Room: msg.Room, AckID: msg.AckID, Data: map[string]any{"joined": msg.Room}})
		}
		return
	case "leave":
		client.Leave(msg.Room)
		if msg.AckID != "" {
			_ = client.Conn.WriteJSON(WSReply{Event: "ack", Room: msg.Room, AckID: msg.AckID, Data: map[string]any{"left": msg.Room}})
		}
		return
	case "presence":
		members := g.Presence(msg.Room)
		_ = client.Conn.WriteJSON(WSReply{Event: "presence", Room: msg.Room, AckID: msg.AckID, Data: members})
		return
	}

	g.mu.RLock()
	h, ok := g.handlers[msg.Event]
	globalGuards := append([]WSGuard(nil), g.globalGuards...)
	g.mu.RUnlock()

	if !ok {
		_ = client.Conn.WriteJSON(WSReply{Event: "error", AckID: msg.AckID, Error: fmt.Sprintf("unknown event %q", msg.Event)})
		return
	}
	for _, guard := range globalGuards {
		if err := guard(client, msg); err != nil {
			_ = client.Conn.WriteJSON(WSReply{Event: "error", AckID: msg.AckID, Error: err.Error()})
			return
		}
	}
	for _, guard := range h.guards {
		if err := guard(client, msg); err != nil {
			_ = client.Conn.WriteJSON(WSReply{Event: "error", AckID: msg.AckID, Error: err.Error()})
			return
		}
	}
	res, err := h.fn(client, msg)
	if err != nil {
		_ = client.Conn.WriteJSON(WSReply{Event: "error", AckID: msg.AckID, Error: err.Error()})
		return
	}
	if msg.AckID != "" || res != nil {
		_ = client.Conn.WriteJSON(WSReply{Event: msg.Event + ":ack", Room: msg.Room, AckID: msg.AckID, Data: res})
	}
}
