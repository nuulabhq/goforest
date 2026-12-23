package orm

import (
	"database/sql/driver"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Vector is a native pgvector-compatible float32 embedding slice that implements
// database/sql's driver.Valuer and sql.Scanner interfaces (Prisma 8 pgvector extension style).
//
// Tag struct fields with `orm:"vector:1536"` to emit `vector(1536)` DDL on PostgreSQL.
type Vector []float32

// Dims returns the number of dimensions in the vector.
func (v Vector) Dims() int { return len(v) }

// String formats v in pgvector text format: "[0.1,0.2,0.3]".
func (v Vector) String() string {
	if len(v) == 0 {
		return "[]"
	}
	var b strings.Builder
	b.Grow(len(v)*10 + 2)
	b.WriteByte('[')
	for i, x := range v {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(strconv.FormatFloat(float64(x), 'f', -1, 32))
	}
	b.WriteByte(']')
	return b.String()
}

// Value implements driver.Valuer, encoding the vector into pgvector text wire format.
func (v Vector) Value() (driver.Value, error) {
	if v == nil {
		return nil, nil
	}
	return v.String(), nil
}

// Scan implements sql.Scanner, decoding pgvector "[0.1,0.2,...]" strings or byte slices.
func (v *Vector) Scan(src any) error {
	if src == nil {
		*v = nil
		return nil
	}
	var raw string
	switch s := src.(type) {
	case string:
		raw = s
	case []byte:
		raw = string(s)
	case Vector:
		cp := make(Vector, len(s))
		copy(cp, s)
		*v = cp
		return nil
	case []float32:
		cp := make(Vector, len(s))
		copy(cp, s)
		*v = cp
		return nil
	default:
		return fmt.Errorf("orm: cannot scan %T into orm.Vector", src)
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "[]" {
		*v = Vector{}
		return nil
	}
	if !strings.HasPrefix(raw, "[") || !strings.HasSuffix(raw, "]") {
		return fmt.Errorf("orm: invalid pgvector literal %q", raw)
	}
	parts := strings.Split(raw[1:len(raw)-1], ",")
	out := make(Vector, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		f, err := strconv.ParseFloat(p, 32)
		if err != nil {
			return fmt.Errorf("orm: invalid vector element %q: %w", p, err)
		}
		out = append(out, float32(f))
	}
	*v = out
	return nil
}

// Normalize returns a unit-length copy of v (L2 norm = 1).
func (v Vector) Normalize() Vector {
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	norm := math.Sqrt(sum)
	out := make(Vector, len(v))
	if norm == 0 {
		return out
	}
	for i, x := range v {
		out[i] = float32(float64(x) / norm)
	}
	return out
}

// CosineSimilarity computes the cosine similarity between v and other in pure Go.
func (v Vector) CosineSimilarity(other Vector) float32 {
	if len(v) == 0 || len(v) != len(other) {
		return 0
	}
	var dot, normA, normB float64
	for i := range v {
		a, b := float64(v[i]), float64(other[i])
		dot += a * b
		normA += a * a
		normB += b * b
	}
	denom := math.Sqrt(normA) * math.Sqrt(normB)
	if denom == 0 {
		return 0
	}
	return float32(dot / denom)
}

/* ───────────────────────── Typed Vector Column & Distance Expressions ───────────────────────── */

// VectorCol is a type-safe pgvector column handle for cosine, L2, and inner-product search.
type VectorCol struct {
	table string
	name  string
}

// VectorColumn creates a typed pgvector column handle (e.g. `var Embedding = orm.VectorColumn("embedding")`).
func VectorColumn(name string) VectorCol {
	return VectorCol{name: name}
}

// TableVectorColumn creates a table-qualified pgvector column handle.
func TableVectorColumn(table, name string) VectorCol {
	return VectorCol{table: table, name: name}
}

// CosineDistanceLt matches `("col" <=> $1) < $2` (pgvector cosine distance threshold).
func (c VectorCol) CosineDistanceLt(target Vector, maxDist float64) Expr {
	return vectorDistExpr{table: c.table, name: c.name, op: "<=>", target: target, maxDist: maxDist}
}

// L2DistanceLt matches `("col" <-> $1) < $2` (pgvector Euclidean L2 distance threshold).
func (c VectorCol) L2DistanceLt(target Vector, maxDist float64) Expr {
	return vectorDistExpr{table: c.table, name: c.name, op: "<->", target: target, maxDist: maxDist}
}

// InnerProductLt matches `("col" <#> $1) < $2` (pgvector negative inner product threshold).
func (c VectorCol) InnerProductLt(target Vector, maxDist float64) Expr {
	return vectorDistExpr{table: c.table, name: c.name, op: "<#>", target: target, maxDist: maxDist}
}

// OrderByCosine builds a parameterized ORDER BY clause sorting nearest neighbors first (`"col" <=> $1 ASC`).
func (c VectorCol) OrderByCosine(target Vector) OrderExpr {
	return OrderExpr{Column: c.name, Table: c.table, VectorOp: "<=>", Args: []any{target.String()}, Dir: Asc}
}

// OrderByL2 builds a parameterized ORDER BY clause sorting by Euclidean L2 distance (`"col" <-> $1 ASC`).
func (c VectorCol) OrderByL2(target Vector) OrderExpr {
	return OrderExpr{Column: c.name, Table: c.table, VectorOp: "<->", Args: []any{target.String()}, Dir: Asc}
}

// OrderByInnerProduct builds a parameterized ORDER BY clause sorting by negative inner product (`"col" <#> $1 ASC`).
func (c VectorCol) OrderByInnerProduct(target Vector) OrderExpr {
	return OrderExpr{Column: c.name, Table: c.table, VectorOp: "<#>", Args: []any{target.String()}, Dir: Asc}
}

type vectorDistExpr struct {
	table   string
	name    string
	op      string
	target  Vector
	maxDist float64
}

func (e vectorDistExpr) toSQL(d Dialect, offset int) (string, []any, int) {
	n1, n2 := offset+1, offset+2
	ref := quoteColRef(d, e.table, e.name)
	return fmt.Sprintf("(%s %s %s) < %s", ref, e.op, d.Placeholder(n1), d.Placeholder(n2)),
		[]any{e.target.String(), e.maxDist}, n2
}

/* ───────────────────────── Vector Index DDL (HNSW / IVFFlat) ───────────────────────── */

// VectorIndexMethod selects the pgvector ANN index algorithm.
type VectorIndexMethod string

const (
	VectorIndexHNSW    VectorIndexMethod = "hnsw"
	VectorIndexIVFFlat VectorIndexMethod = "ivfflat"
)

// VectorOpClass selects the pgvector operator class for an ANN index.
type VectorOpClass string

const (
	VectorOpsCosine VectorOpClass = "vector_cosine_ops"
	VectorOpsL2     VectorOpClass = "vector_l2_ops"
	VectorOpsIP     VectorOpClass = "vector_ip_ops"
)

// VectorIndexOptions configures pgvector HNSW or IVFFlat index generation.
type VectorIndexOptions struct {
	Name           string
	Method         VectorIndexMethod // default VectorIndexHNSW
	OpClass        VectorOpClass     // default VectorOpsCosine
	M              int               // HNSW max connections per layer (default 16)
	EfConstruction int               // HNSW build-time candidate list (default 64)
	Lists          int               // IVFFlat inverted lists (default 100)
}

// VectorIndexDDL renders a PostgreSQL CREATE INDEX IF NOT EXISTS statement for a pgvector column.
func VectorIndexDDL(d Dialect, table, column string, opts ...VectorIndexOptions) string {
	if d == nil {
		d = PostgresDialect{}
	}
	o := VectorIndexOptions{
		Method:  VectorIndexHNSW,
		OpClass: VectorOpsCosine,
	}
	if len(opts) > 0 {
		in := opts[0]
		if in.Name != "" {
			o.Name = in.Name
		}
		if in.Method != "" {
			o.Method = in.Method
		}
		if in.OpClass != "" {
			o.OpClass = in.OpClass
		}
		o.M = in.M
		o.EfConstruction = in.EfConstruction
		o.Lists = in.Lists
	}
	if o.Name == "" {
		o.Name = fmt.Sprintf("idx_%s_%s_%s", table, column, o.Method)
	}
	var withParts []string
	switch o.Method {
	case VectorIndexIVFFlat:
		if o.Lists > 0 {
			withParts = append(withParts, fmt.Sprintf("lists = %d", o.Lists))
		}
	default:
		if o.M > 0 {
			withParts = append(withParts, fmt.Sprintf("m = %d", o.M))
		}
		if o.EfConstruction > 0 {
			withParts = append(withParts, fmt.Sprintf("ef_construction = %d", o.EfConstruction))
		}
	}
	stmt := fmt.Sprintf("CREATE INDEX IF NOT EXISTS %s ON %s USING %s (%s %s)",
		d.QuoteIdent(o.Name),
		d.QuoteIdent(table),
		o.Method,
		d.QuoteIdent(column),
		o.OpClass,
	)
	if len(withParts) > 0 {
		stmt += " WITH (" + strings.Join(withParts, ", ") + ")"
	}
	return stmt
}
