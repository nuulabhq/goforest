package main

import (
	"github.com/nuulabhq/goforest/auth"
	"github.com/nuulabhq/goforest/orm"
)

/* ───────────────────────── Domain Entities (Real SQLite / Postgres ORM) ───────────────────────── */

type Tenant struct {
	orm.Model
	Name   string `orm:"notNull" json:"name"`
	Slug   string `orm:"unique,notNull,index" json:"slug"`
	Plan   string `orm:"notNull,default:'free'" json:"plan"` // free | pro | enterprise
	APIKey string `orm:"unique,notNull,index" json:"api_key" serialize:"-"`
}

func (Tenant) TableName() string { return "tenants" }

type User struct {
	orm.Model
	TenantID     int64   `orm:"notNull,index,fk:tenants(id),onDelete:CASCADE" json:"tenant_id"`
	Email        string  `orm:"unique,notNull,index" json:"email"`
	Name         string  `orm:"notNull" json:"name"`
	PasswordHash string  `orm:"notNull" json:"password_hash" serialize:"-"`
	Role         string  `orm:"notNull,default:'agent'" json:"role"` // admin | agent | customer
	Verified     bool    `orm:"notNull,default:false" json:"verified"`
	Tenant       *Tenant `orm:"belongsTo,foreignKey:tenant_id" json:"tenant,omitempty"`
}

func (User) TableName() string { return "users" }

// ToPrincipal syncs hydrated Passport User into Forest's Principal for RolesGuard / CASL PolicyGuard.
func (u User) ToPrincipal() *auth.Principal {
	return &auth.Principal{
		Subject: u.Email,
		Roles:   []string{u.Role},
		Meta: map[string]any{
			"user_id":   u.ID,
			"tenant_id": u.TenantID,
			"verified":  u.Verified,
		},
	}
}

type Ticket struct {
	orm.SoftDeleteModel
	TenantID    int64        `orm:"notNull,index,fk:tenants(id),onDelete:CASCADE" json:"tenant_id"`
	AuthorID    int64        `orm:"notNull,index,fk:users(id),onDelete:CASCADE" json:"author_id"`
	Title       string       `orm:"notNull" json:"title"`
	Body        string       `orm:"notNull" json:"body"`
	Status      string       `orm:"notNull,index,default:'open'" json:"status"` // open | in_progress | resolved
	Priority    string       `orm:"notNull,default:'medium'" json:"priority"`   // low | medium | high | urgent
	Version     int64        `orm:"version" json:"version"`
	Tags        []string     `orm:"json" json:"tags,omitempty"`
	Author      *User        `orm:"belongsTo,foreignKey:author_id" json:"author,omitempty"`
	Comments    []Comment    `orm:"hasMany,foreignKey:ticket_id" json:"comments,omitempty"`
	Attachments []Attachment `orm:"hasMany,foreignKey:ticket_id" json:"attachments,omitempty"`
}

func (Ticket) TableName() string { return "tickets" }

type Comment struct {
	orm.Model
	TicketID int64  `orm:"notNull,index,fk:tickets(id),onDelete:CASCADE" json:"ticket_id"`
	AuthorID int64  `orm:"notNull,fk:users(id),onDelete:CASCADE" json:"author_id"`
	Body     string `orm:"notNull" json:"body"`
	Internal bool   `orm:"notNull,default:false" json:"internal"`
}

func (Comment) TableName() string { return "comments" }

type Attachment struct {
	orm.Model
	TicketID    int64  `orm:"notNull,index,fk:tickets(id),onDelete:CASCADE" json:"ticket_id"`
	Filename    string `orm:"notNull" json:"filename"`
	StorageKey  string `orm:"notNull" json:"storage_key"`
	ContentType string `orm:"notNull" json:"content_type"`
	Size        int64  `orm:"notNull" json:"size"`
}

func (Attachment) TableName() string { return "attachments" }

type Invoice struct {
	orm.Model
	TenantID    int64  `orm:"notNull,index,fk:tenants(id),onDelete:CASCADE" json:"tenant_id"`
	ExternalID  string `orm:"unique,notNull" json:"external_id"`
	AmountCents int64  `orm:"notNull" json:"amount_cents"`
	Plan        string `orm:"notNull" json:"plan"`
	Status      string `orm:"notNull,default:'paid'" json:"status"`
}

func (Invoice) TableName() string { return "invoices" }

/* ───────────────────────── Drizzle-Style Typed Columns & Reusable Scopes ───────────────────────── */

var (
	ColTenantSlug     = orm.Column[string]("slug")
	ColTenantAPIKey   = orm.Column[string]("api_key")
	ColUserEmail      = orm.Column[string]("email")
	ColTicketTenantID = orm.Column[int64]("tenant_id")
	ColTicketStatus   = orm.Column[string]("status")
	ColTicketPriority = orm.Column[string]("priority")
	ColTicketID       = orm.Column[int64]("id")
	ColInvoiceTenant  = orm.Column[int64]("tenant_id")
)

func ScopeForTenant(tenantID int64) orm.Scope[Ticket] {
	return func(q *orm.QueryBuilder[Ticket]) *orm.QueryBuilder[Ticket] {
		return q.Filter(ColTicketTenantID.Eq(tenantID))
	}
}

func ScopeOpenTickets() orm.Scope[Ticket] {
	return func(q *orm.QueryBuilder[Ticket]) *orm.QueryBuilder[Ticket] {
		return q.Filter(ColTicketStatus.Neq("resolved"))
	}
}
