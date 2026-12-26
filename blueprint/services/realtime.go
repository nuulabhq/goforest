package services

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint/api"
	"github.com/redis/go-redis/v9"
)

// Event is the public realtime envelope. Change events contain no record
// data, primary keys or actor identifiers. Re-fetch through the normal API.
type Event struct {
	ID      string          `json:"id"`
	Event   string          `json:"event"`
	Model   string          `json:"model,omitempty"`
	Action  string          `json:"action,omitempty"`
	Channel string          `json:"channel,omitempty"`
	Data    json.RawMessage `json:"data,omitempty"`
}
type delivery struct {
	Event
	Tenant string `json:"tenant"`
	Node   string `json:"node"`
}
type subscribers struct {
	count int
	wake  chan struct{}
}
type hub struct {
	tenants map[string]*subscribers
	mu      sync.Mutex
	history []delivery
	wake    chan struct{}
	node    string
}

var roomName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:-]{0,127}$`)

func (s *Server) initHub() error {
	h := &s.stream
	h.node = token()
	h.tenants = make(map[string]*subscribers)
	h.wake = make(chan struct{})

	h.record(delivery{Event: Event{ID: token(), Event: "reset"}})
	if s.opts.Redis == nil {
		return nil
	}
	broker := s.opts.Redis.Subscribe(s.ctx, s.opts.RedisChannel)
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	if _, err := broker.Receive(ctx); err != nil {
		broker.Close()
		return errors.New("realtime Redis unavailable")
	}
	go func() {
		defer broker.Close()
		messages := broker.ChannelWithSubscriptions()
		for {
			select {
			case <-s.ctx.Done():
				return
			case raw, ok := <-messages:
				if !ok {
					return
				}
				switch msg := raw.(type) {
				case *redis.Subscription:
					// Pub/sub can lose notifications during a disconnect.
					h.record(delivery{Event: Event{ID: token(), Event: "reset"}})
				case *redis.Message:
					var d delivery
					if len(msg.Payload) <= 64<<10 && json.Unmarshal([]byte(msg.Payload), &d) == nil && d.Node != h.node && roomName.MatchString(d.ID) {
						h.record(d)
					}
				}
			}
		}
	}()
	return nil
}

func (h *hub) record(d delivery) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.history) == 256 {
		h.history = append(h.history[:0], h.history[1:]...)
	}
	h.history = append(h.history, d)
	if d.Tenant == "" || d.Event.Event == "reset" {
		close(h.wake)
		h.wake = make(chan struct{})
	} else if group := h.tenants[d.Tenant]; group != nil {
		close(group.wake)
		group.wake = make(chan struct{})
	}
}

// Maintain wait handles only for connected tenants. Public invalidations and
// broker resets also wake listeners via the shared channel.
func (h *hub) subscribe(tenant string) func() {
	h.mu.Lock()
	defer h.mu.Unlock()
	g := h.tenants[tenant]
	if g == nil {
		g = &subscribers{wake: make(chan struct{})}
		h.tenants[tenant] = g
	}
	g.count++
	return func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		g.count--
		if g.count == 0 {
			delete(h.tenants, tenant)
		}
	}
}

func (s *Server) publish(ctx context.Context, tenant string, e Event) error {
	e.ID = token()
	d := delivery{Event: e, Tenant: tenant, Node: s.stream.node}
	s.stream.record(d)
	if s.opts.Redis == nil {
		return nil
	}
	b, err := json.Marshal(d)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return s.opts.Redis.Publish(ctx, s.opts.RedisChannel, b).Err()
}

// AfterCommit publishes invalidations after successful writes. A broker
// outage cannot undo a committed transaction. A durable outbox can call
// Invalidate for changes made elsewhere or to retry delivery.
func (s *Server) AfterCommit(ctx context.Context, e api.Event) {
	_ = s.Invalidate(context.WithoutCancel(ctx), e.Model, e.Principal.TenantID, e.Action)
	if s.opts.Hooks.AfterCommit != nil {
		s.opts.Hooks.AfterCommit(ctx, e)
	}
}

func (s *Server) Invalidate(ctx context.Context, model, tenant, action string) error {
	m, ok := s.opts.Document.Models[model]
	if !ok || !api.CanRead(m) || !slices.Contains([]string{"create", "update", "delete", "refresh"}, action) {
		return errors.New("unknown or private model change")
	}
	if m.Tenant == "" {
		tenant = ""
	} else if tenant == "" {
		return errors.New("missing model tenant")
	}
	return s.publish(ctx, tenant, Event{Model: model, Event: "invalidate", Action: action})
}

func (s *Server) registerStreams(r *forest.Router) {
	r.GET("/realtime", s.sse)
	r.GET("/realtime/poll", s.poll)
	r.POST("/realtime/ticket", s.issueTicket)
	r.GET("/realtime/socket", s.socket)
	r.POST("/realtime/send", forest.StrictJSON(s.send)).Use(forest.BodyLimit(16 << 10))
}

func (s *Server) allows(ctx context.Context, p api.Principal, d delivery, channels []string) bool {
	switch d.Event.Event {
	case "reset":
		return true
	case "invalidate":
		m := s.opts.Document.Models[d.Model]
		if !api.CanRead(m) || m.Tenant != "" && (d.Tenant == "" || p.TenantID != d.Tenant) {
			return false
		}
		present := m.Tenant == "" && slices.Contains(m.Policy.Read, "public")
		if !present && (p.ID == "" || !slices.ContainsFunc(m.Policy.Read, func(r string) bool { return r != "public" && slices.Contains(p.Roles, r) })) {
			return false
		}
		return s.opts.Hooks.Authorize == nil || s.opts.Hooks.Authorize(ctx, p, "read", d.Model) == nil
	case "presence", "typing", "broadcast":
		return d.Tenant == p.TenantID && slices.Contains(channels, d.Channel) && s.opts.AuthorizeChannel != nil && s.opts.AuthorizeChannel(ctx, p, d.Channel, "listen") == nil
	}
	return false
}

func (s *Server) streamUser(c *forest.Ctx) (api.Principal, []string, error) {
	p, err := s.Authenticate(c)
	if isUnavailable(err) {
		return p, nil, unavailable()
	}
	if err != nil {
		return p, nil, forest.Unauthorized("invalid session")
	}
	return s.authorizeStreams(c, p)
}

func (s *Server) authorizeStreams(c *forest.Ctx, p api.Principal) (api.Principal, []string, error) {
	channels := c.Request().URL.Query()["channel"]
	if len(channels) > 32 {
		return p, nil, forest.BadRequest("too many channels")
	}
	for _, name := range channels {
		if !roomName.MatchString(name) || s.opts.AuthorizeChannel == nil || s.opts.AuthorizeChannel(c.Context(), p, name, "listen") != nil {
			return p, nil, forest.Forbidden("channel access denied")
		}
	}
	if p.ID == "" && len(channels) == 0 {
		for _, m := range s.opts.Document.Models {
			if api.CanRead(m) && m.Tenant == "" && slices.Contains(m.Policy.Read, "public") {
				return p, nil, nil
			}
		}
		return p, nil, forest.Unauthorized("authenticated session required")
	}
	return p, channels, nil
}

// Returns a complete, authorized batch and a gap-free notification handle.
func (s *Server) replay(ctx context.Context, p api.Principal, channels []string, cursor string) ([]Event, string, <-chan struct{}, <-chan struct{}) {
	h := &s.stream
	h.mu.Lock()
	end := h.history[len(h.history)-1].ID
	wake := h.wake
	var local <-chan struct{}
	if group := h.tenants[p.TenantID]; group != nil {
		local = group.wake
	}
	i := slices.IndexFunc(h.history, func(d delivery) bool { return d.ID == cursor })
	if i < 0 {
		h.mu.Unlock()
		return []Event{{ID: end, Event: "reset"}}, end, wake, local
	}
	batch := slices.Clone(h.history[i+1:])
	h.mu.Unlock()
	result := []Event{}
	for _, d := range batch {
		if s.allows(ctx, p, d, channels) {
			result = append(result, d.Event)
		}
	}
	return result, end, wake, local
}

func cursor(c *forest.Ctx) string {
	if id := c.LastEventID(); id != "" {
		return id
	}
	return c.Query("since")
}
func (s *Server) poll(c *forest.Ctx) error {
	c.SetHeader("Cache-Control", "private, no-store")
	p, channels, err := s.streamUser(c)
	if err != nil {
		return err
	}
	e, end, _, _ := s.replay(c.Context(), p, channels, cursor(c))
	c.SetHeader("Forest-Cursor", end)
	return c.OK(e)
}

func (s *Server) runStream(c *forest.Ctx, initial api.Principal, send func(Event) error, ping func() error) error {
	unsubscribe := s.stream.subscribe(initial.TenantID)
	defer unsubscribe()
	since := cursor(c)
	tick := time.NewTicker(15 * time.Second)
	defer tick.Stop()
	// Check idle sessions across replicas as well as before every delivery.
	var recheck <-chan time.Time
	revalidate := s.streamUser
	if bearer := c.BearerToken(); strings.HasPrefix(bearer, "fs_") {
		// The handshake authenticated this immutable device locator. Only
		// reuse its address, never the grants, active device or access proof.
		id, _, _ := strings.Cut(strings.TrimPrefix(bearer, "fs_"), ".")
		key := accountKey(initial.ID)
		revalidate = func(c *forest.Ctx) (api.Principal, []string, error) {
			device, u, err := s.lookupDevice(c.Context(), id, key, bearer)
			if err != nil || device == "" {
				return api.Principal{}, nil, forest.Unauthorized("invalid session")
			}
			return s.authorizeStreams(c, u.principal())
		}
		timer := time.NewTicker(time.Second)
		defer timer.Stop()
		recheck = timer.C
	}
	for {
		p, names, err := revalidate(c)
		if err != nil || p.ID != initial.ID || p.TenantID != initial.TenantID || !slices.Equal(p.Roles, initial.Roles) {
			return nil
		}
		events, end, wake, local := s.replay(c.Context(), p, names, since)
		since = end
		for _, e := range events {
			select {
			case <-s.ctx.Done():
				return nil
			default:
			}
			if err := send(e); err != nil {
				return nil
			}
		}
		select {
		case <-recheck:
		case <-s.ctx.Done():
			return nil
		case <-c.Context().Done():
			return nil
		case <-tick.C:
			if ping() != nil {
				return nil
			}
		case <-local:
		case <-wake:
		}
	}
}
func (s *Server) sse(c *forest.Ctx) error {
	p, _, err := s.streamUser(c)
	if err != nil {
		return err
	}
	stream, err := c.SSE()
	if err != nil {
		return err
	}
	return s.runStream(c, p, func(e Event) error {
		b, err := json.Marshal(e)
		if err != nil {
			return err
		}
		return stream.SendEvent(forest.SSEEvent{ID: e.ID, Data: string(b)})
	}, func() error { return stream.Comment("heartbeat") })
}

// Browsers cannot set Authorization on new WebSocket. Exchange a bearer
// credential over POST for a short-lived, single-use upgrade capability.
func (s *Server) issueTicket(c *forest.Ctx) error {
	c.SetHeader("Cache-Control", "private, no-store")
	if _, _, err := s.streamUser(c); err != nil {
		return err
	}
	key := token()
	if err := PutChallenge(c.Context(), s.opts.Sessions, "ws", key, []byte("bearer:"+c.BearerToken()), 15*time.Second); err != nil {
		return err
	}
	return c.OK(map[string]string{"ticket": key})
}
func (s *Server) socket(c *forest.Ctx) error {
	if credential := c.Query("ticket"); credential != "" {
		data, err := TakeChallenge(c.Context(), s.opts.Sessions, "ws", credential)
		if err != nil {
			return err
		}
		bearer, ok := strings.CutPrefix(string(data), "bearer:")
		if !ok {
			return forest.Unauthorized("invalid socket ticket")
		}
		c.Request().Header.Del("Authorization")
		if bearer != "" {
			c.Request().Header.Set("Authorization", "Bearer "+bearer)
		}
	} else if c.BearerToken() == "" {
		return forest.Unauthorized("socket ticket required")
	}
	p, _, err := s.streamUser(c)
	if err != nil {
		return err
	}
	conn, err := c.UpgradeWebSocket()
	if err != nil {
		return err
	}
	defer conn.Close()
	ctx, cancel := context.WithCancel(c.Context())
	defer cancel()
	c.WithContext(ctx)
	go func() { defer cancel(); _, _, _ = conn.ReadMessage() }()
	return s.runStream(c, p, func(e Event) error { return conn.WriteJSON(e) }, func() error { return conn.WriteFrame(forest.WSPing, nil) })
}

type outbound struct {
	Channel string          `json:"channel"`
	Event   string          `json:"event"`
	Data    json.RawMessage `json:"data"`
}

func (s *Server) send(c *forest.Ctx, r outbound) (map[string]bool, error) {
	p, err := s.require(c)
	if err != nil {
		return nil, err
	}
	if !roomName.MatchString(r.Channel) || !slices.Contains([]string{"broadcast", "presence", "typing"}, r.Event) {
		return nil, forest.BadRequest("invalid channel or event")
	}
	if s.opts.AuthorizeChannel == nil || s.opts.AuthorizeChannel(c.Context(), p, r.Channel, r.Event) != nil {
		return nil, forest.Forbidden("channel access denied")
	}
	data, err := json.Marshal(map[string]any{"sender": p.ID, "payload": r.Data})
	if err != nil {
		return nil, forest.BadRequest("invalid payload")
	}
	if err = s.publish(c.Context(), p.TenantID, Event{Channel: r.Channel, Event: r.Event, Data: data}); err != nil {
		return nil, forest.ServiceUnavailable("broker unavailable")
	}
	return map[string]bool{"sent": true}, nil
}
