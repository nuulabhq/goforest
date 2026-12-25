# Search embeddings with pgvector

Store a document vector, find similar documents in PostgreSQL and check that the index and the query use the same distance metric.

## Define the embedding contract

A guide search should find a chapter about bridge maintenance even when the reader uses different words. Generate vectors for each chapter and for the query with a compatible embedding model. Store the model identity alongside the vector. Two models can produce vectors of the same length with entirely different meanings.

The example uses three coordinates so that the expected order is easy to verify. For production, set the dimension tag and validation to the dimension your embedder returns. Provision the PostgreSQL `vector` extension before creating the table. Forest generates a column definition and index SQL. The database still needs the extension installed.

## Write and query the same representation

```go
package example

import (
	"context"
	"errors"
	"math"

	"github.com/nuulabhq/goforest/orm"
)

type Chapter struct {
	orm.Model
	Title     string     `orm:"notNull"`
	ModelKey  string     `orm:"notNull,index"`
	Embedding orm.Vector `orm:"vector:3,notNull" json:"-"`
}

func usable(v orm.Vector) bool {
	if v.Dims() != 3 {
		return false
	}
	nonzero := false
	for _, x := range v {
		if math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) {
			return false
		}
		if x != 0 {
			nonzero = true
		}
	}
	return nonzero
}

func IndexChapter(ctx context.Context, engine *orm.Engine, row *Chapter) error {
	if row == nil || row.ModelKey == "" || !usable(row.Embedding) {
		return errors.New("expected a model and a finite, nonzero 3D embedding")
	}
	return orm.NewRepository[Chapter](engine).Create(ctx, row)
}

func Similar(ctx context.Context, engine *orm.Engine, model string, query orm.Vector) ([]Chapter, error) {
	if model == "" || !usable(query) {
		return nil, errors.New("invalid query vector or model")
	}
	embedding := orm.VectorColumn("embedding")
	return orm.Query[Chapter](engine).
		Select("id", "title", "model_key").
		WhereEq("model_key", model).
		Filter(embedding.CosineDistanceLt(query, 0.35)).
		OrderByExpr(embedding.OrderByCosine(query)).
		Limit(10).All(ctx)
}

func CosineIndex() string {
	return orm.VectorIndexDDL(orm.PostgresDialect{}, "chapters", "embedding",
		orm.VectorIndexOptions{Method: orm.VectorIndexHNSW, OpClass: orm.VectorOpsCosine,
			M: 16, EfConstruction: 64})
}
```

The result omits the vector to reduce response size. Treat it as a read projection. Sending the projected entity back through `Repository.Update` would try to write an absent embedding.

## Prove the distance filter before indexing

After migrating `chapters` in a scratch database, insert two rows using `IndexChapter`. The vectors below are hand-picked test data.

```go
for _, row := range []Chapter{
    {Title:"Bridge inspection",ModelKey:"fixture",Embedding:orm.Vector{1,0,0}},
    {Title:"Winter permits",ModelKey:"fixture",Embedding:orm.Vector{0,1,0}},
} {
    if err := IndexChapter(ctx,engine,&row); err != nil { return nil,err }
}
return Similar(ctx,engine,"fixture",orm.Vector{1,0,0})
```

Expect only **Bridge inspection**. Its cosine distance is zero. The other row's distance is one. The filter uses a strict less-than comparison, so a result exactly at the threshold is excluded. In SQL the query vector is bound twice, once for filtering and again for ordering. This is expected.

## Match the operator and index

| Search | Ordering helper | PostgreSQL operator | Operator class |
| --- | --- | --- | --- |
| Cosine distance | `OrderByCosine` | `<=>` | `VectorOpsCosine` |
| Euclidean distance | `OrderByL2` | `<->` | `VectorOpsL2` |
| Negative inner product | `OrderByInnerProduct` | `<#>` | `VectorOpsIP` |

[VectorIndexDDL](/reference/orm#VectorIndexDDL) returns text. Review `CosineIndex()` in a migration before executing it. HNSW options include `M` and `EfConstruction`. For `VectorIndexIVFFlat` use `Lists`. A generated statement uses `IF NOT EXISTS`. Changing the desired operator class under an existing index name will not rebuild it. Use a separate migration when changing index definitions.

## Diagnose poor matches

Check the vector dimension and model key first. [CosineSimilarity](/reference/orm#Vector.CosineSimilarity) in Go returns zero for incompatible dimensions or zero norms, so validate vectors before comparing scores. A similarity score and a distance threshold point in opposite directions. Compare a small set of known queries with and without the index and inspect the execution plan at realistic volume.

For embedding generation, see [Gemini document and query vectors](/docs/ai-workflows-mcp/gemini) or [OpenAI embeddings](/docs/ai-workflows-mcp/openai).

```bash
go test ./orm -run TestORMPgvectorTypeExpressionsAndIndexDDL -v
```
