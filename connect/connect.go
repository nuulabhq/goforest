// Package connect provides a Go alternative to Vercel Connect (@vercel/connect):
// managed third-party Connectors, multi-tenant Installations, Project/Environment
// Links, short-lived scoped runtime credentials (GetToken), and verified inbound
// webhook Triggers.
package connect

import (
	"context"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nuulabhq/goforest/postgres"
)

// AuthType describes how a Connector authenticates with a third-party provider.
type AuthType string

const (
	AuthOAuth2 AuthType = "oauth2"
	AuthAPIKey AuthType = "api_key"
	AuthMCP    AuthType = "mcp"
)

// Subject identifies the actor (app, user, or org) requesting a runtime token.
type Subject struct {
	Type string `json:"type"` // "app", "user", "org"
	ID   string `json:"id,omitempty"`
}

// ErrNotFound is returned (wrapped) when a connector reference does not
// match any connector.
var ErrNotFound = errors.New("connect: connector not found")

// ErrAmbiguousRef is returned (wrapped) when a bare connector name matches
// connectors of several providers.
var ErrAmbiguousRef = errors.New("connect: ambiguous connector reference")

// Connector represents a managed third-party integration record. Its JSON
// form includes a read-only "ref" field ("<provider>/<name>").
type Connector struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"`
	// TeamID is an informational owner label (set with SetConnectorTeam,
	// filter with ListConnectorsByTeam). It is not used for access control.
	TeamID        string            `json:"team_id,omitempty"`
	AuthType      AuthType          `json:"auth_type"`
	DefaultScopes []string          `json:"default_scopes,omitempty"`
	Metadata      map[string]string `json:"metadata,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
}

// Ref returns the canonical "<provider>/<name>" reference used by GetToken.
func (c *Connector) Ref() string {
	return c.Provider + "/" + c.Name
}

// MarshalJSON adds the computed "ref" field.
func (c Connector) MarshalJSON() ([]byte, error) {
	type plain Connector
	return json.Marshal(struct {
		Ref string `json:"ref"`
		plain
	}{Ref: c.Ref(), plain: plain(c)})
}

// Installation stores provider credentials for a connector/subject.
type Installation struct {
	ID           string  `json:"id"`
	ConnectorRef string  `json:"connector_ref"`
	Subject      Subject `json:"subject"`
	AccessToken  string  `json:"access_token"`
	RefreshToken string  `json:"refresh_token,omitempty"`
	// TokenType defaults to "Bearer".
	TokenType string   `json:"token_type,omitempty"`
	Scopes    []string `json:"scopes,omitempty"`
	// ExpiresAt is when AccessToken expires; zero means it does not. After
	// it passes, GetToken calls the TokenRefresher.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
}

// Redacted returns a copy without AccessToken and RefreshToken.
func (i Installation) Redacted() Installation {
	i.AccessToken = ""
	i.RefreshToken = ""
	return i
}

// ProjectLink restricts which project and environment can request tokens.
type ProjectLink struct {
	ConnectorRef string    `json:"connector_ref"`
	ProjectID    string    `json:"project_id"`
	Environment  string    `json:"environment"` // production, preview, development
	LinkedAt     time.Time `json:"linked_at"`
}

// Trigger defines an inbound webhook routing rule (up to 3 destinations per connector).
type Trigger struct {
	ID           string `json:"id"`
	ConnectorRef string `json:"connector_ref"`
	// Event filters dispatch by event name ("" or "*" = any).
	Event string `json:"event"`
	// Environment filters dispatch by environment ("" or "*" = any). See
	// TriggerEvent.Environment.
	Environment string `json:"environment"`
	// Path is the destination route this trigger delivers to (for example
	// "/api/hooks/github"). The Manager does not interpret it; it is passed
	// to the TriggerHandler with the Trigger so the handler can route.
	Path          string `json:"path"`
	SigningSecret string `json:"signing_secret,omitempty"`
	// HasSigningSecret is set by Redacted so redacted views still show that
	// a secret is configured.
	HasSigningSecret bool `json:"has_signing_secret,omitempty"`
}

// Redacted returns a copy safe to return from an API: SigningSecret is
// cleared and HasSigningSecret reports whether one was set.
func (t Trigger) Redacted() Trigger {
	t.HasSigningSecret = t.SigningSecret != ""
	t.SigningSecret = ""
	return t
}

// TriggerEvent is an inbound event for DispatchTrigger.
type TriggerEvent struct {
	// ConnectorRef is resolved like any other ref (exact ref, ID or bare name).
	ConnectorRef string
	// Event is the event name, matched against Trigger.Event.
	Event string
	// Environment, when set, only dispatches to triggers whose Environment
	// is empty, "*" or equal. When empty, environment is not checked.
	Environment string
	// Signature is the "sha256=<hex>" HMAC of Body (checked for triggers
	// with a SigningSecret).
	Signature string
	Body      []byte
}

// TokenRequest configures a runtime GetToken call.
type TokenRequest struct {
	Subject     Subject  `json:"subject"`
	ProjectID   string   `json:"project_id,omitempty"`
	Environment string   `json:"environment,omitempty"`
	Scopes      []string `json:"scopes,omitempty"`
}

// TokenResponse represents a short-lived runtime credential returned by GetToken.
type TokenResponse struct {
	Token     string    `json:"token"`
	TokenType string    `json:"token_type"`
	ExpiresAt time.Time `json:"expires_at"`
	Scopes    []string  `json:"scopes,omitempty"`
	Connector string    `json:"connector"`
}

// CatalogEntry describes a discoverable integration provider.
type CatalogEntry struct {
	Provider      string   `json:"provider"`
	DisplayName   string   `json:"display_name"`
	Category      string   `json:"category"`
	AuthType      AuthType `json:"auth_type"`
	DefaultScopes []string `json:"default_scopes"`
}

// TokenRefresher refreshes an expired OAuth2 installation token.
type TokenRefresher func(ctx context.Context, conn *Connector, inst *Installation) (*Installation, error)

// TriggerHandler processes verified inbound trigger events.
type TriggerHandler func(ctx context.Context, trigger Trigger, payload []byte) error

type stateSnapshot struct {
	Connectors    map[string]*Connector      `json:"connectors"`
	Installations map[string][]*Installation `json:"installations"`
	Links         map[string][]ProjectLink   `json:"links"`
	Triggers      map[string][]Trigger       `json:"triggers"`
}

// Manager manages Connectors, Installations, ProjectLinks, Tokens, and Triggers.
type Manager struct {
	mu            sync.RWMutex
	refreshMu     sync.Mutex
	refreshLocks  map[string]*sync.Mutex
	connectors    map[string]*Connector
	installations map[string][]*Installation
	links         map[string][]ProjectLink
	triggers      map[string][]Trigger
	refresher     TokenRefresher
	triggerHook   TriggerHandler
	storePath     string
	database      *postgres.Store
	aead          cipher.AEAD
	loadedStamp   fileStamp
	loadErr       error
}

// NewManager creates an in-memory Connect Manager (optionally persisted to storePath).
//
// With a storePath, the JSON file is shared safely between processes (for
// example the CLI and the server): every change takes an exclusive lock on
// "<storePath>.lock", reloads the file, applies the change and writes it
// atomically (temp file + rename). Reads reload the file when it changed.
// If the file exists but cannot be parsed, changes fail with an error
// instead of overwriting it (see LoadError).
func NewManager(storePath ...string) *Manager {
	m := &Manager{
		refreshLocks:  make(map[string]*sync.Mutex),
		connectors:    make(map[string]*Connector),
		installations: make(map[string][]*Installation),
		links:         make(map[string][]ProjectLink),
		triggers:      make(map[string][]Trigger),
	}
	if len(storePath) > 0 && storePath[0] != "" {
		m.storePath = storePath[0]
		m.mu.Lock()
		if err := m.reloadLocked(); err != nil && !errors.Is(err, os.ErrNotExist) {
			m.loadErr = err
		}
		m.mu.Unlock()
	}
	return m
}

// LoadError returns the error from the last failed attempt to read the
// store file (nil when it loaded or does not exist yet).
func (m *Manager) LoadError() error {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.loadErr
}

// resolveLocked maps a reference to the canonical "<provider>/<name>" key.
// Accepted forms, in order: exact ref, ref with a differently-cased
// provider, connector ID, bare connector name (must be unique).
func (m *Manager) resolveLocked(ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", fmt.Errorf("%w: empty reference", ErrNotFound)
	}
	if _, ok := m.connectors[ref]; ok {
		return ref, nil
	}
	if i := strings.Index(ref, "/"); i > 0 {
		norm := strings.ToLower(ref[:i]) + ref[i:]
		if _, ok := m.connectors[norm]; ok {
			return norm, nil
		}
	}
	for key, c := range m.connectors {
		if c.ID == ref {
			return key, nil
		}
	}
	var matches []string
	for key, c := range m.connectors {
		if c.Name == ref {
			matches = append(matches, key)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", fmt.Errorf("%w: %q", ErrNotFound, ref)
	default:
		sort.Strings(matches)
		return "", fmt.Errorf("%w: %q matches %s", ErrAmbiguousRef, ref, strings.Join(matches, ", "))
	}
}

// ResolveRef returns the canonical "<provider>/<name>" ref for a connector
// referenced by exact ref, ID or bare name. Every Manager method that takes
// a connectorRef resolves it this way. Errors wrap ErrNotFound or
// ErrAmbiguousRef.
func (m *Manager) ResolveRef(ref string) (string, error) {
	m.refresh()
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.resolveLocked(ref)
}

// Resolve returns a copy of the connector referenced by exact ref, ID or
// bare name (see ResolveRef).
func (m *Manager) Resolve(ref string) (*Connector, error) {
	m.refresh()
	m.mu.RLock()
	defer m.mu.RUnlock()
	key, err := m.resolveLocked(ref)
	if err != nil {
		return nil, err
	}
	c := *m.connectors[key]
	return &c, nil
}

// SetTokenRefresher configures a custom OAuth2 token refresh callback.
func (m *Manager) SetTokenRefresher(fn TokenRefresher) {
	m.mu.Lock()
	m.refresher = fn
	m.mu.Unlock()
}

// SetTriggerHandler registers the callback invoked when verified inbound triggers fire.
func (m *Manager) SetTriggerHandler(fn TriggerHandler) {
	m.mu.Lock()
	m.triggerHook = fn
	m.mu.Unlock()
}

// Discover searches available connector catalog entries matching query.
func (m *Manager) Discover(query string) []CatalogEntry {
	catalog := []CatalogEntry{
		{Provider: "github", DisplayName: "GitHub", Category: "code", AuthType: AuthOAuth2, DefaultScopes: []string{"repo", "read:org"}},
		{Provider: "slack", DisplayName: "Slack", Category: "messaging", AuthType: AuthOAuth2, DefaultScopes: []string{"chat:write", "channels:read"}},
		{Provider: "linear", DisplayName: "Linear", Category: "project_management", AuthType: AuthOAuth2, DefaultScopes: []string{"read", "write"}},
		{Provider: "notion", DisplayName: "Notion", Category: "knowledge", AuthType: AuthOAuth2, DefaultScopes: []string{"read_content"}},
		{Provider: "stripe", DisplayName: "Stripe", Category: "payments", AuthType: AuthAPIKey, DefaultScopes: []string{"read_write"}},
		{Provider: "snowflake", DisplayName: "Snowflake", Category: "data", AuthType: AuthOAuth2, DefaultScopes: []string{"session:role-any"}},
		{Provider: "salesforce", DisplayName: "Salesforce", Category: "crm", AuthType: AuthOAuth2, DefaultScopes: []string{"api", "refresh_token"}},
		{Provider: "mcp", DisplayName: "MCP Server", Category: "tools", AuthType: AuthMCP, DefaultScopes: []string{"tools:call"}},
	}

	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return catalog
	}
	out := []CatalogEntry{}
	for _, item := range catalog {
		if strings.Contains(strings.ToLower(item.Provider+" "+item.DisplayName+" "+item.Category), q) {
			out = append(out, item)
		}
	}
	return out
}

// CreateConnector registers a new Connector record.
func (m *Manager) CreateConnector(provider, name string, authType AuthType, scopes ...string) (*Connector, error) {
	provider = strings.ToLower(strings.TrimSpace(provider))
	name = strings.TrimSpace(name)
	if provider == "" || name == "" {
		return nil, fmt.Errorf("connect: provider and name are required")
	}
	if strings.Contains(provider, "/") || strings.Contains(name, "/") {
		return nil, fmt.Errorf("connect: provider and name must not contain '/'")
	}
	if authType == "" {
		authType = AuthOAuth2
	}

	ref := provider + "/" + name
	var out Connector
	err := m.mutate(func() error {
		if _, exists := m.connectors[ref]; exists {
			return fmt.Errorf("connect: connector %q already exists", ref)
		}
		conn := &Connector{
			ID:            randomID("conn"),
			Name:          name,
			Provider:      provider,
			AuthType:      authType,
			DefaultScopes: scopes,
			Metadata:      make(map[string]string),
			CreatedAt:     time.Now(),
		}
		m.connectors[ref] = conn
		out = *conn
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// SetConnectorTeam sets the informational TeamID of a connector.
func (m *Manager) SetConnectorTeam(ref, teamID string) error {
	return m.mutate(func() error {
		key, err := m.resolveLocked(ref)
		if err != nil {
			return err
		}
		m.connectors[key].TeamID = teamID
		return nil
	})
}

// ListConnectors returns all connectors sorted by ref.
func (m *Manager) ListConnectors() []*Connector {
	return m.ListConnectorsByTeam("")
}

// ListConnectorsByTeam returns the connectors whose TeamID equals teamID,
// sorted by ref. An empty teamID returns all connectors. Never nil.
func (m *Manager) ListConnectorsByTeam(teamID string) []*Connector {
	m.refresh()
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*Connector, 0, len(m.connectors))
	for _, c := range m.connectors {
		if teamID != "" && c.TeamID != teamID {
			continue
		}
		cc := *c
		out = append(out, &cc)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref() < out[j].Ref() })
	return out
}

// GetConnector returns a copy of a connector by exact ref, ID or bare name
// (see ResolveRef). It reports false when not found or ambiguous.
func (m *Manager) GetConnector(ref string) (*Connector, bool) {
	c, err := m.Resolve(ref)
	return c, err == nil
}

// DeleteConnector deletes a connector (referenced by exact ref, ID or bare
// name) and its installations, links, and triggers.
func (m *Manager) DeleteConnector(ref string) error {
	return m.mutate(func() error {
		key, err := m.resolveLocked(ref)
		if err != nil {
			return err
		}
		delete(m.connectors, key)
		delete(m.installations, key)
		delete(m.links, key)
		delete(m.triggers, key)
		return nil
	})
}

// Install stores or updates an installation credential for a connector &
// subject. TokenType defaults to "Bearer"; set ExpiresAt for tokens that
// expire (GetToken then refreshes them through the TokenRefresher).
func (m *Manager) Install(connectorRef string, inst Installation) error {
	return m.mutate(func() error {
		key, err := m.resolveLocked(connectorRef)
		if err != nil {
			return err
		}
		if inst.ID == "" {
			inst.ID = randomID("inst")
		}
		if inst.TokenType == "" {
			inst.TokenType = "Bearer"
		}
		inst.ConnectorRef = key

		list := m.installations[key]
		for i := range list {
			if list[i].Subject.Type == inst.Subject.Type && list[i].Subject.ID == inst.Subject.ID {
				list[i] = &inst
				return nil
			}
		}
		m.installations[key] = append(list, &inst)
		return nil
	})
}

// Attach links a connector to a project & environment (production, preview, development).
func (m *Manager) Attach(connectorRef, projectID, environment string) error {
	return m.mutate(func() error {
		key, err := m.resolveLocked(connectorRef)
		if err != nil {
			return err
		}
		if environment == "" {
			environment = "production"
		}
		for _, l := range m.links[key] {
			if l.ProjectID == projectID && l.Environment == environment {
				return nil
			}
		}
		m.links[key] = append(m.links[key], ProjectLink{
			ConnectorRef: key,
			ProjectID:    projectID,
			Environment:  environment,
			LinkedAt:     time.Now(),
		})
		return nil
	})
}

// Detach unbinds a connector from a project & environment (all
// environments when environment is empty).
func (m *Manager) Detach(connectorRef, projectID, environment string) error {
	return m.mutate(func() error {
		key, err := m.resolveLocked(connectorRef)
		if err != nil {
			return err
		}
		links := m.links[key]
		filtered := make([]ProjectLink, 0, len(links))
		for _, l := range links {
			if l.ProjectID == projectID && (environment == "" || l.Environment == environment) {
				continue
			}
			filtered = append(filtered, l)
		}
		m.links[key] = filtered
		return nil
	})
}

// GetToken requests a short-lived runtime token for a connector & subject.
func (m *Manager) GetToken(ctx context.Context, connectorRef string, req TokenRequest) (*TokenResponse, error) {
	m.refresh()
	m.mu.RLock()
	key, err := m.resolveLocked(connectorRef)
	if err != nil {
		m.mu.RUnlock()
		return nil, err
	}
	conn := m.connectors[key]

	// Enforce project/environment link if project context is provided.
	if req.ProjectID != "" {
		env := req.Environment
		if env == "" {
			env = "production"
		}
		linked := false
		for _, l := range m.links[key] {
			if l.ProjectID == req.ProjectID && (l.Environment == env || l.Environment == "*") {
				linked = true
				break
			}
		}
		if !linked {
			m.mu.RUnlock()
			return nil, fmt.Errorf("connect: connector %q is not attached to project %q (%s)", key, req.ProjectID, env)
		}
	}

	var matched *Installation
	for _, inst := range m.installations[key] {
		if inst.Subject.Type == req.Subject.Type && inst.Subject.ID == req.Subject.ID {
			matched = inst
			break
		}
	}
	// Fallback to app-level installation if subject type omitted
	if matched == nil && req.Subject.Type == "" && len(m.installations[key]) > 0 {
		matched = m.installations[key][0]
	}
	if matched == nil {
		m.mu.RUnlock()
		return nil, fmt.Errorf("connect: no installation found for %q (subject %s:%s)", key, req.Subject.Type, req.Subject.ID)
	}

	needsRefresh := !matched.ExpiresAt.IsZero() && time.Now().After(matched.ExpiresAt)
	refresher := m.refresher
	instCopy := *matched
	connCopy := *conn
	m.mu.RUnlock()

	if needsRefresh {
		if refresher == nil {
			return nil, fmt.Errorf("connect: token expired for %q and no refresher configured", key)
		}
		lockKey := key + ":" + instCopy.ID
		lk := m.getRefreshLock(lockKey)
		lk.Lock()
		// Re-check under lock in case a concurrent caller already refreshed the token.
		m.mu.RLock()
		var current *Installation
		for _, inst := range m.installations[key] {
			if inst.ID == instCopy.ID {
				cp := *inst
				current = &cp
				break
			}
		}
		m.mu.RUnlock()
		if current != nil && (current.ExpiresAt.IsZero() || !time.Now().After(current.ExpiresAt)) {
			instCopy = *current
			lk.Unlock()
		} else {
			if current != nil {
				instCopy = *current
			}
			updated, err := refresher(ctx, &connCopy, &instCopy)
			if err != nil {
				lk.Unlock()
				return nil, fmt.Errorf("connect: token refresh failed: %w", err)
			}
			if err := m.Install(key, *updated); err != nil {
				lk.Unlock()
				return nil, err
			}
			instCopy = *updated
			lk.Unlock()
		}
	}

	granted := instCopy.Scopes
	if len(granted) == 0 {
		granted = connCopy.DefaultScopes
	}
	scopes := req.Scopes
	if len(scopes) == 0 {
		scopes = granted
	} else if len(granted) > 0 {
		allowed := make(map[string]struct{}, len(granted))
		for _, s := range granted {
			allowed[s] = struct{}{}
		}
		for _, want := range scopes {
			if _, ok := allowed[want]; !ok {
				return nil, fmt.Errorf("connect: requested scope %q is not granted for %q", want, key)
			}
		}
	}
	exp := instCopy.ExpiresAt
	if exp.IsZero() {
		exp = time.Now().Add(15 * time.Minute)
	}
	tokenType := instCopy.TokenType
	if tokenType == "" {
		tokenType = "Bearer"
	}

	return &TokenResponse{
		Token:     instCopy.AccessToken,
		TokenType: tokenType,
		ExpiresAt: exp,
		Scopes:    scopes,
		Connector: key,
	}, nil
}

func (m *Manager) getRefreshLock(lockKey string) *sync.Mutex {
	m.refreshMu.Lock()
	defer m.refreshMu.Unlock()
	if m.refreshLocks == nil {
		m.refreshLocks = make(map[string]*sync.Mutex)
	}
	lk, ok := m.refreshLocks[lockKey]
	if !ok {
		lk = &sync.Mutex{}
		m.refreshLocks[lockKey] = lk
	}
	return lk
}

// TokenSource returns a dynamic function-form credential provider (e.g. for adapters/tools)
// that fetches a fresh short-lived token on demand via GetToken.
func (m *Manager) TokenSource(connectorRef string, req TokenRequest) func(ctx context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		resp, err := m.GetToken(ctx, connectorRef, req)
		if err != nil {
			return "", err
		}
		return resp.Token, nil
	}
}

// keysForListLocked returns the connector keys a list call covers: all of
// them (sorted) for an empty ref, the resolved key otherwise, or nil when
// the ref does not resolve.
func (m *Manager) keysForListLocked(connectorRef string) []string {
	if strings.TrimSpace(connectorRef) == "" {
		seen := map[string]bool{}
		var keys []string
		add := func(k string) {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
		for k := range m.connectors {
			add(k)
		}
		// Include orphaned entries too, so nothing is hidden.
		for k := range m.installations {
			add(k)
		}
		for k := range m.links {
			add(k)
		}
		for k := range m.triggers {
			add(k)
		}
		sort.Strings(keys)
		return keys
	}
	key, err := m.resolveLocked(connectorRef)
	if err != nil {
		return nil
	}
	return []string{key}
}

// ListLinks returns the project/environment links for a connector, or for
// all connectors when connectorRef is empty. Never nil.
func (m *Manager) ListLinks(connectorRef string) []ProjectLink {
	m.refresh()
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []ProjectLink{}
	for _, key := range m.keysForListLocked(connectorRef) {
		out = append(out, m.links[key]...)
	}
	return out
}

// ListTriggers returns the triggers for a connector, or for all connectors
// when connectorRef is empty. Never nil. The result includes signing
// secrets; use ListTriggersRedacted (or Trigger.Redacted) for API output.
func (m *Manager) ListTriggers(connectorRef string) []Trigger {
	m.refresh()
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Trigger{}
	for _, key := range m.keysForListLocked(connectorRef) {
		out = append(out, m.triggers[key]...)
	}
	return out
}

// ListTriggersRedacted is ListTriggers with every trigger Redacted.
func (m *Manager) ListTriggersRedacted(connectorRef string) []Trigger {
	trigs := m.ListTriggers(connectorRef)
	for i := range trigs {
		trigs[i] = trigs[i].Redacted()
	}
	return trigs
}

// ListInstallations returns installation summaries (access and refresh
// tokens removed) for a connector, or for all connectors when connectorRef
// is empty. Never nil.
func (m *Manager) ListInstallations(connectorRef string) []Installation {
	m.refresh()
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := []Installation{}
	for _, key := range m.keysForListLocked(connectorRef) {
		for _, inst := range m.installations[key] {
			out = append(out, inst.Redacted())
		}
	}
	return out
}

// RegisterTrigger registers an inbound webhook trigger destination (max 3 per connector).
func (m *Manager) RegisterTrigger(connectorRef string, trig Trigger) (*Trigger, error) {
	var out Trigger
	err := m.mutate(func() error {
		key, err := m.resolveLocked(connectorRef)
		if err != nil {
			return err
		}
		if len(m.triggers[key]) >= 3 {
			return fmt.Errorf("connect: maximum of 3 triggers reached for %q", key)
		}
		if trig.ID == "" {
			trig.ID = randomID("trig")
		}
		trig.ConnectorRef = key
		trig.HasSigningSecret = false
		m.triggers[key] = append(m.triggers[key], trig)
		out = trig
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// DeleteTrigger removes a trigger by ID.
func (m *Manager) DeleteTrigger(triggerID string) error {
	return m.mutate(func() error {
		for key, list := range m.triggers {
			for i, t := range list {
				if t.ID == triggerID {
					m.triggers[key] = append(list[:i:i], list[i+1:]...)
					return nil
				}
			}
		}
		return fmt.Errorf("connect: trigger %q not found", triggerID)
	})
}

// VerifyAndDispatchTrigger validates HMAC-SHA256 signature (if configured)
// and dispatches matching triggers. It is DispatchTrigger without an
// environment filter.
func (m *Manager) VerifyAndDispatchTrigger(ctx context.Context, connectorRef, eventName, signature string, body []byte) (int, error) {
	return m.DispatchTrigger(ctx, TriggerEvent{
		ConnectorRef: connectorRef,
		Event:        eventName,
		Signature:    signature,
		Body:         body,
	})
}

// DispatchTrigger sends an inbound event to every trigger of the connector
// whose Event and Environment match, after verifying the HMAC signature of
// triggers that have a SigningSecret. It returns how many triggers were
// dispatched; it fails on the first invalid signature or handler error.
func (m *Manager) DispatchTrigger(ctx context.Context, ev TriggerEvent) (int, error) {
	m.refresh()
	m.mu.RLock()
	key, err := m.resolveLocked(ev.ConnectorRef)
	if err != nil {
		m.mu.RUnlock()
		return 0, err
	}
	trigs := append([]Trigger(nil), m.triggers[key]...)
	handler := m.triggerHook
	m.mu.RUnlock()

	if len(trigs) == 0 {
		return 0, fmt.Errorf("connect: no triggers registered for %q", key)
	}

	dispatched := 0
	for _, t := range trigs {
		if t.Event != "" && t.Event != "*" && t.Event != ev.Event {
			continue
		}
		if ev.Environment != "" && t.Environment != "" && t.Environment != "*" && t.Environment != ev.Environment {
			continue
		}
		if t.SigningSecret != "" {
			if !verifyHMAC(ev.Body, ev.Signature, t.SigningSecret) {
				return dispatched, fmt.Errorf("connect: invalid trigger signature for %q", t.ID)
			}
		}
		if handler != nil {
			if err := handler(ctx, t, ev.Body); err != nil {
				return dispatched, err
			}
		}
		dispatched++
	}
	return dispatched, nil
}

func verifyHMAC(body []byte, sig, secret string) bool {
	if sig == "" {
		return false
	}
	sig = strings.TrimPrefix(sig, "sha256=")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(sig), []byte(expected))
}

func randomID(prefix string) string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "_" + hex.EncodeToString(b)
}
