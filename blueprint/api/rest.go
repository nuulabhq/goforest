package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
)

type endpoint struct {
	model, method, path, action, relation string
	status                                int
}

func endpoints(doc blueprint.Document) []endpoint {
	var out []endpoint
	for _, name := range keys(doc.Models) {
		m := doc.Models[name]
		if !CanRead(m) {
			continue
		}
		path := "/api/" + m.Table
		out = append(out, endpoint{name, "GET", path, "list", "", 200}, endpoint{name, "GET", path + "/:id", "get", "", 200})
		for _, field := range keys(m.Relations) {
			if CanRead(doc.Models[m.Relations[field].Model]) {
				out = append(out, endpoint{name, "GET", path + "/:id/" + field, "get", field, 200})
			}
		}
		if CanWrite(m) {
			out = append(out, endpoint{name, "PATCH", path + "/:id", "update", "", 200}, endpoint{name, "DELETE", path + "/:id", "delete", "", 204})
			if CanCreate(m) {
				out = append(out, endpoint{name, "POST", path, "create", "", 201})
			}
		}
	}
	return out
}

func (s *Server) registerREST(router *forest.Router) {
	for _, ep := range endpoints(s.doc) {
		var handler any = func(c *forest.Ctx) error { return s.rest(c, ep, nil) }
		if ep.action == "create" || ep.action == "update" {
			handler = forest.StrictJSON(func(c *forest.Ctx, raw map[string]json.RawMessage) (any, error) {
				data, err := numbers(raw)
				if err != nil {
					return nil, err
				}
				return nil, s.rest(c, ep, data)
			})
		}
		router.Add(ep.method, ep.path, handler).Tags(ep.model).Summary(ep.action+" "+ep.model).Response(ep.status, "Success")
	}
}

// StrictJSON rejects duplicate keys and oversized requests. Decode the
// opaque values with UseNumber to preserve 64-bit identities and decimals.
func numbers(raw map[string]json.RawMessage) (record, error) {
	out := record{}
	for key, b := range raw {
		dec := json.NewDecoder(bytes.NewReader(b))
		dec.UseNumber()
		var v any
		if err := dec.Decode(&v); err != nil {
			return nil, forest.BadRequest("invalid JSON value")
		}
		out[key] = v
	}
	return out, nil
}

func (s *Server) rest(c *forest.Ctx, e endpoint, input record) error {
	req, err := s.start(c)
	if err != nil {
		return err
	}
	if err := req.allow(e.model, "read"); err != nil {
		return err
	}
	var result any
	if e.method == "GET" {
		result, err = req.get(e, c.Param("id"), c.Request().URL.RawQuery)
	} else {
		if err := req.allow(e.model, e.action); err != nil {
			return err
		}
		result, err = req.write(input, func() (record, error) {
			row, err := req.mutate(e.model, e.action, c.Param("id"), input)
			if err != nil || row == nil {
				return nil, err
			}
			return exposed(s.doc.Models[e.model], row), nil
		})
	}
	if err != nil {
		return publicError(err)
	}
	if e.status == 204 {
		return c.NoContent()
	}
	return c.JSON(e.status, result)
}

func (r *request) get(e endpoint, id, rawQuery string) (any, error) {
	m := r.doc.Models[e.model]
	rel := m.Relations[e.relation]
	target := m
	name := e.model
	if e.relation != "" {
		if err := r.allow(rel.Model, "read"); err != nil {
			return nil, err
		}
		target = r.doc.Models[rel.Model]
		name = rel.Model
	}
	params, err := url.ParseQuery(rawQuery)
	if err != nil {
		return nil, forest.BadRequest("invalid query string")
	}
	include, hasInclude := params["include"]
	delete(params, "include")
	p := page{limit: 1}
	list := e.action == "list" || many(rel)
	if list {
		p, err = restPage(target, params)
		if err != nil {
			return nil, err
		}
	} else if len(params) > 0 {
		return nil, forest.BadRequest("invalid item arguments")
	}
	if hasInclude {
		if len(include) != 1 {
			return nil, forest.BadRequest("duplicate include")
		}
		p.requested, err = r.includePlan(name, include[0], p.limit)
		if err != nil {
			return nil, err
		}
	}
	if e.action == "list" {
		groups, err := r.read(m, p, nil)
		if err != nil {
			return nil, err
		}
		return r.restResult(name, m, groups[""], p, true)
	}
	requested := p.requested
	if e.relation != "" {
		requested = []selection{{key: e.relation}}
	}
	item, err := r.item(m, id, requested)
	if err != nil {
		return nil, err
	}
	if e.relation == "" {
		return r.restResult(name, m, []record{item}, p, false)
	}
	groups, err := r.related(m, []record{item}, rel, p)
	if err != nil {
		return nil, err
	}
	rows := groups[fmt.Sprint(item[sourceKey(m, rel)])]
	return r.restResult(name, target, rows, p, list)
}

func restPage(m blueprint.Model, params url.Values) (page, error) {
	filter := record{}
	args := record{}
	for name, vals := range params {
		if len(vals) != 1 {
			return page{}, forest.BadRequest("duplicate query argument")
		}
		if strings.HasPrefix(name, "filter[") && strings.HasSuffix(name, "]") {
			filter[name[7:len(name)-1]] = vals[0]
		} else {
			args[name] = vals[0]
		}
	}
	if len(filter) > 0 {
		args["filter"] = filter
	}
	return listArgs(m, args, true)
}
