package workflowkit

import (
	"fmt"
	"sort"
)

// exitNode is the virtual end of every workflow in graph analysis.
const exitNode = "$end"

// graph indexes a definition's nodes and edges.
type graph struct {
	def   *Definition
	nodes map[string]*Node
	order map[string]int // node position in def.Nodes, for stable output
	out   map[string][]Edge
	in    map[string][]Edge
}

func newGraph(def *Definition) *graph {
	g := &graph{
		def:   def,
		nodes: make(map[string]*Node, len(def.Nodes)),
		order: make(map[string]int, len(def.Nodes)),
		out:   map[string][]Edge{},
		in:    map[string][]Edge{},
	}
	for i := range def.Nodes {
		n := &def.Nodes[i]
		if _, dup := g.nodes[n.ID]; !dup {
			g.nodes[n.ID] = n
			g.order[n.ID] = i
		}
	}
	for _, e := range def.Edges {
		g.out[e.From] = append(g.out[e.From], e)
		g.in[e.To] = append(g.in[e.To], e)
	}
	for k := range g.out {
		edges := g.out[k]
		sort.SliceStable(edges, func(i, j int) bool {
			hi, hj := handleRank(edges[i].Handle), handleRank(edges[j].Handle)
			if hi != hj {
				return hi < hj
			}
			return g.order[edges[i].To] < g.order[edges[j].To]
		})
	}
	return g
}

func handleRank(h string) int {
	switch h {
	case HandleTrue:
		return 0
	case HandleFalse:
		return 1
	}
	return 2
}

// target returns the node an edge from id with handle leads to ("" if none).
func (g *graph) target(id, handle string) string {
	for _, e := range g.out[id] {
		if e.Handle == handle {
			if _, ok := g.nodes[e.To]; ok {
				return e.To
			}
		}
	}
	return ""
}

// successors returns the nodes reached from id in execution order, with
// exitNode standing for "the run ends here" on a branch with no edge.
func (g *graph) successors(id string) []string {
	if id == TriggerSource {
		if t := g.firstTarget(id); t != "" {
			return []string{t}
		}
		return []string{exitNode}
	}
	n := g.nodes[id]
	if n == nil {
		return nil
	}
	switch n.Type {
	case NodeCondition:
		out := []string{orExit(g.target(id, HandleTrue)), orExit(g.target(id, HandleFalse))}
		return out
	case NodeParallel:
		var out []string
		seen := map[string]bool{}
		for _, e := range g.out[id] {
			if _, ok := g.nodes[e.To]; ok && !seen[e.To] {
				seen[e.To] = true
				out = append(out, e.To)
			}
		}
		if len(out) == 0 {
			return []string{exitNode}
		}
		return out
	}
	return []string{orExit(g.firstTarget(id))}
}

func (g *graph) firstTarget(id string) string {
	for _, e := range g.out[id] {
		if _, ok := g.nodes[e.To]; ok {
			return e.To
		}
	}
	return ""
}

func orExit(id string) string {
	if id == "" {
		return exitNode
	}
	return id
}

// reachable returns the nodes reachable from the trigger.
func (g *graph) reachable() map[string]bool {
	seen := map[string]bool{}
	stack := []string{TriggerSource}
	for len(stack) > 0 {
		id := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, e := range g.out[id] {
			if _, ok := g.nodes[e.To]; ok && !seen[e.To] {
				seen[e.To] = true
				stack = append(stack, e.To)
			}
		}
	}
	return seen
}

// cycle returns the edges of one cycle, or nil when the graph is acyclic.
func (g *graph) cycle() []Edge {
	const (
		white = iota
		grey
		black
	)
	color := map[string]int{}
	var path []Edge
	var found []Edge
	var visit func(id string) bool
	visit = func(id string) bool {
		color[id] = grey
		for _, e := range g.out[id] {
			if _, ok := g.nodes[e.To]; !ok {
				continue
			}
			switch color[e.To] {
			case grey:
				// The cycle is the path suffix starting at e.To, plus e.
				start := len(path)
				for i := len(path) - 1; i >= 0; i-- {
					if path[i].From == e.To {
						start = i
						break
					}
				}
				found = append(append([]Edge{}, path[start:]...), e)
				return true
			case white:
				path = append(path, e)
				if visit(e.To) {
					return true
				}
				path = path[:len(path)-1]
			}
		}
		color[id] = black
		return false
	}
	ids := append([]string{TriggerSource}, g.sortedIDs()...)
	for _, id := range ids {
		if color[id] == white && visit(id) {
			return found
		}
	}
	return nil
}

func (g *graph) sortedIDs() []string {
	ids := make([]string, 0, len(g.nodes))
	for id := range g.nodes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return g.order[ids[i]] < g.order[ids[j]] })
	return ids
}

// topo returns the reachable nodes (plus the trigger) in topological order.
// The graph must be acyclic.
func (g *graph) topo() []string {
	var order []string
	seen := map[string]bool{}
	var visit func(id string)
	visit = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		for _, s := range g.successors(id) {
			if s != exitNode {
				visit(s)
			}
		}
		order = append(order, id)
	}
	visit(TriggerSource)
	for i, j := 0, len(order)-1; i < j; i, j = i+1, j-1 {
		order[i], order[j] = order[j], order[i]
	}
	return order
}

// postDominators computes, for each reachable node, the set of nodes that
// lie on every path from it to the end. The graph must be acyclic.
func (g *graph) postDominators(topo []string) map[string]map[string]bool {
	pdom := map[string]map[string]bool{exitNode: {exitNode: true}}
	for i := len(topo) - 1; i >= 0; i-- {
		id := topo[i]
		var acc map[string]bool
		for _, s := range g.successors(id) {
			ps := pdom[s]
			if acc == nil {
				acc = make(map[string]bool, len(ps))
				for k := range ps {
					acc[k] = true
				}
				continue
			}
			for k := range acc {
				if !ps[k] {
					delete(acc, k)
				}
			}
		}
		if acc == nil {
			acc = map[string]bool{exitNode: true}
		}
		acc[id] = true
		pdom[id] = acc
	}
	return pdom
}

// ipdom is the immediate post-dominator: where the branches of id join.
func ipdom(id string, pdom map[string]map[string]bool) string {
	best, bestSize := exitNode, -1
	for p := range pdom[id] {
		if p == id {
			continue
		}
		// Post-dominators form a chain; the nearest has the largest set.
		if n := len(pdom[p]); n > bestSize || (n == bestSize && p < best) {
			best, bestSize = p, n
		}
	}
	return best
}

// planItem is one node in the structured execution plan. Conditions have
// two branches (then, else); parallel nodes have one branch per lane. The
// run continues after the item at the join node.
type planItem struct {
	Node     *Node
	Branches [][]*planItem
}

// planError is a structural problem found while planning.
type planError struct {
	NodeID string
	Code   string
	Msg    string
}

func (e *planError) Error() string { return e.Msg }

// plan turns the acyclic graph into nested sequences: a condition runs one
// branch, a parallel node runs all lanes, and both continue at the node where
// their branches meet (the immediate post-dominator).
func (g *graph) plan() ([]*planItem, error) {
	topo := g.topo()
	pdom := g.postDominators(topo)
	budget := 20*len(g.nodes) + 100
	var build func(start, stop string) ([]*planItem, error)
	build = func(start, stop string) ([]*planItem, error) {
		var seq []*planItem
		cur := start
		for cur != stop && cur != exitNode && cur != "" {
			if budget--; budget < 0 {
				return nil, &planError{Code: "too_complex", Msg: "the workflow's branches are too tangled to run; simplify how branches merge"}
			}
			n := g.nodes[cur]
			item := &planItem{Node: n}
			switch n.Type {
			case NodeCondition, NodeParallel:
				join := ipdom(cur, pdom)
				var laneSets []map[string]bool
				for _, s := range g.successors(cur) {
					branch, err := build(s, join)
					if err != nil {
						return nil, err
					}
					item.Branches = append(item.Branches, branch)
					if n.Type == NodeParallel {
						set := map[string]bool{}
						collectIDs(branch, set)
						laneSets = append(laneSets, set)
					}
				}
				for i := 0; i < len(laneSets); i++ {
					for j := i + 1; j < len(laneSets); j++ {
						for id := range laneSets[i] {
							if laneSets[j][id] {
								return nil, &planError{NodeID: cur, Code: "lanes_overlap", Msg: fmt.Sprintf("parallel lanes must only meet at one node where they all join; %q is reached from two lanes", id)}
							}
						}
					}
				}
				seq = append(seq, item)
				cur = join
			default:
				seq = append(seq, item)
				cur = g.successors(cur)[0]
			}
		}
		return seq, nil
	}
	return build(g.successors(TriggerSource)[0], exitNode)
}

func collectIDs(items []*planItem, set map[string]bool) {
	for _, it := range items {
		set[it.Node.ID] = true
		for _, b := range it.Branches {
			collectIDs(b, set)
		}
	}
}

// guaranteed computes, for every node in the plan, the nodes certain to have
// completed before it runs (their outputs are always available).
func guaranteed(items []*planItem) map[string]map[string]bool {
	out := map[string]map[string]bool{}
	var walk func(items []*planItem, before map[string]bool) map[string]bool
	walk = func(items []*planItem, before map[string]bool) map[string]bool {
		cur := copySet(before)
		for _, it := range items {
			id := it.Node.ID
			if prev, ok := out[id]; ok {
				for k := range prev {
					if !cur[k] {
						delete(prev, k)
					}
				}
			} else {
				out[id] = copySet(cur)
			}
			switch it.Node.Type {
			case NodeParallel:
				after := copySet(cur)
				after[id] = true
				for _, lane := range it.Branches {
					for k := range walk(lane, after) {
						after[k] = true
					}
				}
				cur = after
			case NodeCondition:
				inner := copySet(cur)
				inner[id] = true
				for _, b := range it.Branches {
					walk(b, inner)
				}
				cur = inner
			default:
				cur[id] = true
			}
		}
		return cur
	}
	walk(items, map[string]bool{})
	return out
}

func copySet(s map[string]bool) map[string]bool {
	c := make(map[string]bool, len(s))
	for k := range s {
		c[k] = true
	}
	return c
}

// ancestors returns the nodes that can reach id.
func (g *graph) ancestors(id string) map[string]bool {
	seen := map[string]bool{}
	stack := []string{id}
	for len(stack) > 0 {
		cur := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, e := range g.in[cur] {
			if _, ok := g.nodes[e.From]; ok && !seen[e.From] {
				seen[e.From] = true
				stack = append(stack, e.From)
			}
		}
	}
	delete(seen, id)
	return seen
}
