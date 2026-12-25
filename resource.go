package forest

import (
	"net/url"
	"strconv"
	"strings"
)

// ResourceHandlers maps HTTP operations to handlers accepted by [Router.Add].
// Leave an operation nil to omit that route entirely.
type ResourceHandlers struct {
	List   any // GET    /collection
	Get    any // GET    /collection/:id
	Create any // POST   /collection
	Update any // PUT    /collection/:id
	Delete any // DELETE /collection/:id
}

// Resource registers only the supplied operations. Use [Router.Group] to
// share guards, interceptors, pipes or tags. Each handler owns its storage
// and action-specific authorization. The item parameter is named "id".
func Resource(r *Router, path string, h ResourceHandlers) {
	group := r.Group(path)
	if h.List != nil {
		group.GET("", h.List)
	}
	if h.Get != nil {
		group.GET("/:id", h.Get)
	}
	if h.Create != nil {
		group.POST("", h.Create)
	}
	if h.Update != nil {
		group.PUT("/:id", h.Update)
	}
	if h.Delete != nil {
		group.DELETE("/:id", h.Delete)
	}
}

// TenantResource registers [Resource] behind a guard. The tenant callback
// must return the authenticated principal's tenant, never a value taken
// directly from the URL or a client-supplied tenant header. Errors propagate,
// an empty tenant yields 401 and a path mismatch yields 404 before binding.
// Scope every storage operation to c.Param(param), including item lookups.
// The full route must capture param exactly once, separately from "id".
func TenantResource(r *Router, path, param string, tenant func(*Ctx) (string, error), h ResourceHandlers) {
	group := r.Group(path)
	count := 0
	for _, segment := range splitPath(group.prefix) {
		if strings.HasPrefix(segment, "*") {
			panic("forest: tenant resource cannot have a wildcard prefix")
		}
		if name, ok := parseParamSegment(segment); ok && name == param {
			count++
		}
	}
	if count != 1 || param == "id" || strings.TrimSpace(param) == "" || tenant == nil {
		panic("forest: tenant resource requires a tenant resolver and a unique tenant parameter distinct from id")
	}
	group.Guards(GuardFunc(func(c *Ctx) (bool, error) {
		id, err := tenant(c)
		if err != nil {
			return false, err
		}
		if strings.TrimSpace(id) == "" {
			return false, Unauthorized("invalid credentials")
		}
		if !matchesTenant(param, c.Param(param), id) {
			return false, NotFound("not found")
		}
		return true, nil
	}))
	Resource(group, "", h)
}

// Page is a numbered in-memory page with the same JSON shape as orm.Page.
type Page[T any] struct {
	Items      []T   `json:"items"`
	Total      int64 `json:"total"`
	Page       int   `json:"page"`
	PerPage    int   `json:"per_page"`
	TotalPages int   `json:"total_pages"`
	HasNext    bool  `json:"has_next"`
	HasPrev    bool  `json:"has_prev"`
}

// Paginate copies a page of a pre-filtered, stably ordered slice. It accepts
// positive page (default 1) and per_page (default 20, maximum 100). Invalid
// or repeated parameters yield 400. Pages beyond the end return an empty
// array. Use orm.QueryBuilder.Paginate for database-backed collections.
func Paginate[T any](c *Ctx, items []T) (Page[T], error) {
	values, err := url.ParseQuery(c.Request().URL.RawQuery)
	if err != nil {
		return Page[T]{}, BadRequest("invalid query string")
	}
	number := func(name string, fallback int) int {
		v, ok := values[name]
		if !ok {
			return fallback
		}
		if len(v) != 1 {
			return 0
		}
		n, err := strconv.Atoi(v[0])
		if err != nil {
			return 0
		}
		return n
	}
	page, size := number("page", 1), number("per_page", 20)
	if page < 1 || size < 1 || size > 100 {
		return Page[T]{}, BadRequest("page must be positive and per_page must be between 1 and 100")
	}

	total, pages := len(items), 0
	if total > 0 {
		pages = 1 + (total-1)/size
	}
	result := Page[T]{
		Items: []T{}, Page: page, PerPage: size, Total: int64(total),
		TotalPages: pages, HasNext: page < pages, HasPrev: page > 1,
	}
	// Compare page numbers before multiplying an untrusted page by size.
	if page <= pages {
		start := (page - 1) * size
		result.Items = append(result.Items, items[start:start+min(size, total-start)]...)
	}
	return result, nil
}
