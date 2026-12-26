package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	forest "github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/blueprint"
	"github.com/vektah/gqlparser/v2"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
	"github.com/vektah/gqlparser/v2/validator"
)

// SDL generates the schema used to validate GraphQL requests, including
// only accessible fields, relations and operations. Introspection is disabled.
func SDL(input blueprint.Document) (string, error) {
	doc, err := prepare(input)
	if err != nil {
		return "", err
	}
	text := sdl(doc)
	if _, err := gqlparser.LoadSchema(&ast.Source{Input: text}); err != nil {
		return "", err
	}
	return text, nil
}

func scalar(f blueprint.Field) string {
	switch kind(f) {
	case "bool":
		return "Boolean"
	case "int":
		return "Int"
	case "bigint":
		return "BigInt"
	case "decimal":
		return "Decimal"
	case "float":
		return "Float"
	case "json":
		return "JSON"
	default:
		return "String"
	}
}

func listArguments(name string) string {
	return "(limit: Int, offset: Int, sort: String, filter: " + name + "Filter, where: JSON, cursor: String)"
}

func listSignature(name string) string {
	return listArguments(name) + ": [" + name + "!]!"
}

func sdl(doc blueprint.Document) string {
	var out, query, mutation strings.Builder
	out.WriteString("scalar BigInt\nscalar Decimal\nscalar JSON\n\n")
	for _, name := range keys(doc.Models) {
		m := doc.Models[name]
		if !CanRead(m) {
			continue
		}
		fmt.Fprintf(&query, "  get%s(id: ID!): %s\n  list%s%s\n", name, name, name, listSignature(name))
		fmt.Fprintf(&query, "  page%s%s: _ForestPage%s!\n", name, listArguments(name), name)
		fmt.Fprintf(&out, "type _ForestPage%s {\n  items: [%s!]!\n  limit: Int!\n  offset: Int!\n  has_more: Boolean!\n  next_cursor: String\n}\n\n", name, name)
		fmt.Fprintf(&out, "type %s {\n", name)
		var filter strings.Builder
		for _, k := range m.Policy.Fields {
			f := m.Fields[k]
			line := "  " + k + ": " + scalar(f)
			filter.WriteString(line + "\n")
			if !f.Nullable {
				line += "!"
			}
			out.WriteString(line + "\n")
		}
		for _, field := range keys(m.Relations) {
			rel := m.Relations[field]
			if !CanRead(doc.Models[rel.Model]) {
				continue
			}
			signature := ": " + rel.Model
			if many(rel) {
				signature = listSignature(rel.Model)
			}
			fmt.Fprintf(&out, "  %s%s\n", field, signature)
		}
		fmt.Fprintf(&out, "}\n\ninput %sFilter {\n%s}\n\n", name, filter.String())
		if !CanWrite(m) {
			continue
		}
		fmt.Fprintf(&out, "input %sInput {\n", name)
		for _, k := range m.Policy.Writable {
			fmt.Fprintf(&out, "  %s: %s\n", k, scalar(m.Fields[k]))
		}
		out.WriteString("}\n\n")
		if CanCreate(m) {
			fmt.Fprintf(&mutation, "  create%s(input: %sInput!): %s!\n", name, name, name)
		}
		fmt.Fprintf(&mutation, "  update%s(id: ID!, input: %sInput!): %s!\n  delete%s(id: ID!): Boolean!\n", name, name, name, name)
	}
	if query.Len() == 0 {
		query.WriteString("  blueprintReady: Boolean!\n")
	}
	fmt.Fprintf(&out, "type Query {\n%s}\n", query.String())
	if mutation.Len() > 0 {
		fmt.Fprintf(&out, "\ntype Mutation {\n%s}\n", mutation.String())
	}
	return out.String()
}

type graphInput struct {
	Query         string                     `json:"query"`
	Variables     map[string]json.RawMessage `json:"variables"`
	OperationName string                     `json:"operationName"`
}

func (s *Server) graphql(c *forest.Ctx, input graphInput) (any, error) {
	req, err := s.start(c)
	var data record
	if err == nil {
		data, err = req.execute(input)
	}
	if err != nil {
		e := publicError(err)
		return nil, c.JSON(e.Status, record{"errors": []record{{"message": e.Message, "extensions": record{"code": e.Code}}}})
	}
	return nil, c.OK(record{"data": data})
}

func (r *request) execute(input graphInput) (record, error) {
	doc, err := parser.ParseQueryWithTokenLimit(&ast.Source{Input: input.Query}, 2048)
	if err != nil {
		return nil, forest.BadRequest("invalid GraphQL query")
	}
	if errs := validator.ValidateWithRules(r.schema, doc, nil); len(errs) > 0 {
		return nil, forest.BadRequest("%s", errs[0].Message)
	}
	op := doc.Operations.ForName(input.OperationName)
	if op == nil {
		return nil, forest.BadRequest("choose one GraphQL operation")
	}
	raw, err := numbers(input.Variables)
	if err != nil {
		return nil, err
	}
	vars, err := validator.VariableValues(r.schema, op, raw)
	if err != nil {
		return nil, forest.BadRequest("invalid GraphQL variables")
	}
	p := planner{request: r, vars: vars, budget: r.options.MaxCost}
	selections, err := p.plan("", op.SelectionSet, 1, 1)
	if err != nil {
		return nil, err
	}
	result := record{}
	run := func() error {
		for _, sel := range selections {
			var err error
			if sel.key == "__typename" {
				result[sel.alias] = "Query"
				if op.Operation == ast.Mutation {
					result[sel.alias] = "Mutation"
				}
			} else {
				result[sel.alias], err = r.resolve(sel)
				if err != nil {
					return err
				}
			}
		}
		return nil
	}
	if op.Operation == ast.Mutation {
		return r.write(input, func() (record, error) {
			err := run()
			return result, err
		})
	}
	err = run()
	return result, err
}

type selection struct {
	key, alias, model, action string
	args                      record
	page                      page
	children                  []selection
}

type planner struct {
	*request
	vars           record
	budget, visits int
}

// collect expands fragments, applies directives and merges repeated fields
// by response key. In particular a repeated mutation executes only once.
func (p *planner) collect(set ast.SelectionSet) ([]*ast.Field, error) {
	var fields []*ast.Field
	seen := map[string]*ast.Field{}
	var visit func(ast.SelectionSet) error
	visit = func(list ast.SelectionSet) error {
		for _, node := range list {
			p.visits++
			if p.visits > 1024 {
				return forest.BadRequest("too many GraphQL selections")
			}
			var dirs ast.DirectiveList
			var nested ast.SelectionSet
			switch n := node.(type) {
			case *ast.Field:
				dirs = n.Directives
			case *ast.FragmentSpread:
				dirs = n.Directives
				nested = n.Definition.SelectionSet
			case *ast.InlineFragment:
				dirs = n.Directives
				nested = n.SelectionSet
			}
			skip := false
			for _, d := range dirs {
				args, err := d.TryArgumentMap(p.vars)
				if err != nil {
					return forest.BadRequest("invalid directive")
				}
				if d.Name == "skip" && args["if"] == true || d.Name == "include" && args["if"] != true {
					skip = true
				}
			}
			if skip {
				continue
			}
			if field, ok := node.(*ast.Field); ok {
				if prior := seen[field.Alias]; prior != nil {
					prior.SelectionSet = append(prior.SelectionSet, field.SelectionSet...)
				} else {
					cp := *field
					cp.SelectionSet = append(ast.SelectionSet(nil), field.SelectionSet...)
					seen[cp.Alias] = &cp
					fields = append(fields, &cp)
				}
			} else if err := visit(nested); err != nil {
				return err
			}
		}
		return nil
	}
	err := visit(set)
	return fields, err
}

// plan authorizes every selected edge and counts the largest possible
// response before running SQL. Lists multiply the cost of all descendants.
func (p *planner) plan(parent string, set ast.SelectionSet, depth, width int) ([]selection, error) {
	if depth > p.options.MaxDepth {
		return nil, forest.BadRequest("GraphQL depth limit exceeded")
	}
	fields, err := p.collect(set)
	if err != nil {
		return nil, err
	}
	if depth == 1 && len(fields) > 32 {
		return nil, forest.BadRequest("too many GraphQL root fields")
	}
	out := make([]selection, 0, len(fields))
	for _, f := range fields {
		args, err := f.TryArgumentMap(p.vars)
		if err != nil {
			return nil, forest.BadRequest("invalid GraphQL arguments")
		}
		sel := selection{key: f.Name, alias: f.Alias, args: args, page: page{limit: 1}}
		list := false
		switch {
		case f.Name == "__typename":
		case f.Name == "__schema" || f.Name == "__type":
			return nil, forest.Forbidden("introspection is disabled")
		case parent == "" && f.Name != "blueprintReady":
			for _, action := range []string{"get", "list", "page", "create", "update", "delete"} {
				if name, ok := strings.CutPrefix(f.Name, action); ok {
					sel.model = name
					sel.action = action
					break
				}
			}
			if sel.model == "" {
				return nil, forest.BadRequest("invalid GraphQL field")
			}
			list = sel.action == "list" || sel.action == "page"
		case parent != "":
			if rel, ok := p.doc.Models[parent].Relations[f.Name]; ok {
				sel.model = rel.Model
				list = many(rel)
			}
		}
		if sel.model != "" {
			if err := p.allow(sel.model, "read"); err != nil {
				return nil, err
			}
			if sel.action == "update" || sel.action == "create" || sel.action == "delete" {
				if err := p.allow(sel.model, sel.action); err != nil {
					return nil, err
				}
			}
			if list {
				sel.page, err = listArgs(p.doc.Models[sel.model], args, false)
				if err != nil {
					return nil, err
				}
			}
		}
		if p.budget/width < sel.page.limit {
			return nil, forest.BadRequest("GraphQL cost limit exceeded")
		}
		cost := width * sel.page.limit
		p.budget -= cost
		if sel.action == "page" {
			if err := p.pageFields(&sel, f.SelectionSet, depth+1, cost); err != nil {
				return nil, err
			}
		} else if len(f.SelectionSet) > 0 {
			sel.children, err = p.plan(sel.model, f.SelectionSet, depth+1, cost)
			if err != nil {
				return nil, err
			}
			sel.page.requested = sel.children
		}
		out = append(out, sel)
	}
	return out, nil
}

func (r *request) resolve(sel selection) (any, error) {
	m := r.doc.Models[sel.model]
	id := fmt.Sprint(sel.args["id"])
	var row record
	var err error
	switch sel.action {
	case "":
		return true, nil // blueprintReady on a policy-empty schema
	case "get":
		row, err = r.item(m, id, sel.children)
		var e *forest.HTTPError
		if errors.As(err, &e) && e.Status == 404 {
			return nil, nil
		}
	case "list", "page":
		groups, err := r.read(m, sel.page, nil)
		if err != nil {
			return nil, err
		}
		rows := groups[""]
		if sel.action == "page" {
			return r.pageResult(sel, rows)
		}
		return r.project(sel.model, rows[:min(len(rows), sel.page.limit)], sel.children)
	default:
		input, _ := sel.args["input"].(record)
		row, err = r.mutate(sel.model, sel.action, id, input)
		if sel.action == "delete" {
			return true, err
		}
	}
	if err != nil {
		return nil, err
	}
	result, err := r.project(sel.model, []record{row}, sel.children)
	if err != nil {
		return nil, err
	}
	return result[0], nil
}

// project walks a level at a time. It never serializes a raw storage row.
func (r *request) project(name string, rows []record, fields []selection) ([]record, error) {
	m := r.doc.Models[name]
	out := make([]record, len(rows))
	for i := range out {
		out[i] = record{}
	}
	if len(rows) == 0 {
		return out, nil
	}
	for _, field := range fields {
		rel, ok := m.Relations[field.key]
		if !ok {
			for i, row := range rows {
				if field.key == "__typename" {
					out[i][field.alias] = name
				} else {
					out[i][field.alias] = row[field.key]
				}
			}
			continue
		}
		groups, err := r.related(m, rows, rel, field.page)
		if err != nil {
			return nil, err
		}
		// Flatten sibling sets for one batched call at the next depth.
		flat := []record{}
		offsets := []int{0}
		key := sourceKey(m, rel)
		for _, row := range rows {
			if row[key] != nil {
				group := groups[fmt.Sprint(row[key])]
				flat = append(flat, group[:min(len(group), field.page.limit)]...)
			}
			offsets = append(offsets, len(flat))
		}
		projected, err := r.project(rel.Model, flat, field.children)
		if err != nil {
			return nil, err
		}
		for i := range out {
			group := projected[offsets[i]:offsets[i+1]]
			if many(rel) {
				out[i][field.alias] = group
			} else if len(group) > 0 {
				out[i][field.alias] = group[0]
			} else {
				out[i][field.alias] = nil
			}
		}
	}
	return out, nil
}

// pageFields accounts for the envelope separately from its rows. Several
// aliases can select different projections while sharing a single root query.
func (p *planner) pageFields(sel *selection, set ast.SelectionSet, depth, width int) error {
	if depth > p.options.MaxDepth {
		return forest.BadRequest("GraphQL depth limit exceeded")
	}
	fields, err := p.collect(set)
	if err != nil {
		return err
	}
	if p.budget < len(fields) {
		return forest.BadRequest("GraphQL cost limit exceeded")
	}
	p.budget -= len(fields)
	sel.page.requested = []selection{}
	sel.page.cursor = true
	for _, f := range fields {
		child := selection{key: f.Name, alias: f.Alias}
		if f.Name == "items" {
			child.children, err = p.plan(sel.model, f.SelectionSet, depth+1, width)
			if err != nil {
				return err
			}
			sel.page.requested = append(sel.page.requested, child.children...)
		}
		sel.children = append(sel.children, child)
	}
	return nil
}

func (r *request) pageResult(sel selection, rows []record) (record, error) {
	p := sel.page
	out := record{}
	for _, f := range sel.children {
		switch f.key {
		case "__typename":
			out[f.alias] = "_ForestPage" + sel.model
		case "items":
			items, err := r.project(sel.model, rows[:min(len(rows), p.limit)], f.children)
			if err != nil {
				return nil, err
			}
			out[f.alias] = items
		case "limit":
			out[f.alias] = p.limit
		case "offset":
			out[f.alias] = p.offset
		case "has_more":
			out[f.alias] = len(rows) > p.limit
		case "next_cursor":
			out[f.alias] = p.nextCursor(r.doc.Models[sel.model], rows)
		}
	}
	return out, nil
}
