package api

import (
	"strings"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
)

// includeTree merges shared prefixes before selecting any rows. There is one
// batched relation read per edge, even if many included paths share that edge.
type includeTree map[string]includeTree

func (r *request) includePlan(name, include string, width int) ([]selection, error) {
	root := includeTree{}
	if len(include) > 4096 || strings.Count(include, ",") >= 32 {
		return nil, forest.BadRequest("too many includes")
	}
	for _, path := range strings.Split(include, ",") {
		node := root
		for i, key := range strings.Split(path, ".") {
			if key == "" {
				return nil, forest.BadRequest("invalid include path")
			}
			if i+2 > r.options.MaxDepth {
				return nil, forest.BadRequest("include depth exceeded")
			}
			if node[key] == nil {
				node[key] = includeTree{}
			}
			node = node[key]
		}
	}
	budget := r.options.MaxCost
	var visit func(string, includeTree, int) ([]selection, error)
	visit = func(model string, tree includeTree, count int) ([]selection, error) {
		m := r.doc.Models[model]
		fields := m.Policy.Fields
		if budget/count < len(fields)+len(tree) {
			return nil, forest.BadRequest("include cost exceeded")
		}
		budget -= count * (len(fields) + len(tree))
		out := make([]selection, 0, len(fields)+len(tree))
		for _, k := range fields {
			out = append(out, selection{key: k, alias: k})
		}
		for _, alias := range keys(tree) {
			rel, ok := m.Relations[alias]
			if !ok || !CanRead(r.doc.Models[rel.Model]) {
				return nil, forest.BadRequest("unknown relation")
			}
			if err := r.allow(rel.Model, "read"); err != nil {
				return nil, err
			}
			limit := 1
			if many(rel) {
				limit = 20
			}
			if budget/count < limit {
				return nil, forest.BadRequest("include cost exceeded")
			}
			children, err := visit(rel.Model, tree[alias], limit*count)
			if err != nil {
				return nil, err
			}
			out = append(out, selection{key: alias, alias: alias, model: rel.Model, children: children, page: page{limit: limit, requested: children}})
		}
		return out, nil
	}
	return visit(name, root, width)
}

// The GraphQL projector already applies the field allowlist and batches
// reads across all parent records. REST uses the same planner output shape.
func (r *request) restResult(name string, m blueprint.Model, rows []record, p page, list bool) (any, error) {
	n := min(len(rows), p.limit)
	var items []record
	if p.requested != nil {
		var err error
		items, err = r.project(name, rows[:n], p.requested)
		if err != nil {
			return nil, err
		}
	} else {
		items = make([]record, n)
		for i := range items {
			items[i] = exposed(m, rows[i])
		}
	}
	if !list {
		if len(items) == 0 {
			return nil, forest.NotFound("related record not found")
		}
		return items[0], nil
	}
	result := record{"items": items, "limit": p.limit, "offset": p.offset, "has_more": len(rows) > p.limit}
	if p.cursor {
		result["next_cursor"] = p.nextCursor(m, rows)
	}
	return result, nil
}
