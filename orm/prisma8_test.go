package orm_test

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest/orm"
)

/* ───────────────────────── Minimal Mock Executor for Prisma 8 Feature Tests ───────────────────────── */

type p8RecordedSQL struct {
	SQL  string
	Args []any
}

type p8MockRows struct {
	cols   []string
	data   [][]any
	idx    int
	closed bool
}

func (r *p8MockRows) Next() bool {
	if r.closed || r.idx >= len(r.data) {
		return false
	}
	r.idx++
	return true
}
func (r *p8MockRows) Columns() ([]string, error) { return r.cols, nil }
func (r *p8MockRows) Scan(dest ...any) error {
	row := r.data[r.idx-1]
	for i := range dest {
		if i >= len(row) {
			break
		}
		switch d := dest[i].(type) {
		case *int64:
			*d = row[i].(int64)
		case *string:
			*d = row[i].(string)
		case *bool:
			*d = row[i].(bool)
		case *orm.Vector:
			if err := d.Scan(row[i]); err != nil {
				return err
			}
		case *any:
			*d = row[i]
		}
	}
	return nil
}
func (r *p8MockRows) Err() error   { return nil }
func (r *p8MockRows) Close() error { r.closed = true; return nil }

type p8MockRow struct{}

func (p8MockRow) Scan(_ ...any) error { return nil }

type p8MockExec struct {
	mu          sync.Mutex
	queries     []p8RecordedSQL
	queryDelay  time.Duration
	queryResult func(sql string, args []any) orm.Rows
}

func (m *p8MockExec) Exec(_ context.Context, sql string, args ...any) (orm.ExecResult, error) {
	if m.queryDelay > 0 {
		time.Sleep(m.queryDelay)
	}
	m.mu.Lock()
	m.queries = append(m.queries, p8RecordedSQL{SQL: sql, Args: args})
	m.mu.Unlock()
	return orm.ExecResult{RowsAffected: 1}, nil
}

func (m *p8MockExec) Query(_ context.Context, sql string, args ...any) (orm.Rows, error) {
	if m.queryDelay > 0 {
		time.Sleep(m.queryDelay)
	}
	m.mu.Lock()
	m.queries = append(m.queries, p8RecordedSQL{SQL: sql, Args: args})
	fn := m.queryResult
	m.mu.Unlock()
	if fn != nil {
		return fn(sql, args), nil
	}
	return &p8MockRows{cols: []string{"id", "tenant_id", "title", "active", "embedding"}}, nil
}

func (m *p8MockExec) QueryRow(_ context.Context, sql string, args ...any) orm.Row {
	m.mu.Lock()
	m.queries = append(m.queries, p8RecordedSQL{SQL: sql, Args: args})
	m.mu.Unlock()
	return p8MockRow{}
}

func (m *p8MockExec) Begin(_ context.Context) (orm.TxExecutor, error) { return &p8MockTx{m}, nil }
func (m *p8MockExec) Close() error                                    { return nil }

type p8MockTx struct{ *p8MockExec }

func (t *p8MockTx) Commit(context.Context) error   { return nil }
func (t *p8MockTx) Rollback(context.Context) error { return nil }

/* ───────────────────────── Test Entity with pgvector + RLS + AfterFind ───────────────────────── */

type KnowledgeDoc struct {
	ID        int64      `orm:"primaryKey,autoIncrement"`
	TenantID  string     `orm:"notNull,index"`
	Title     string     `orm:"notNull"`
	Active    bool       `orm:"notNull,default:true"`
	Embedding orm.Vector `orm:"vector:3"`
	Loaded    bool       `orm:"-"`
}

func (KnowledgeDoc) TableName() string { return "knowledge_docs" }

func (d *KnowledgeDoc) AfterFind(_ context.Context) error {
	d.Loaded = true
	return nil
}

func (KnowledgeDoc) RLSPolicies() []orm.RLSPolicy {
	return []orm.RLSPolicy{
		{
			Name:      "tenant_isolation",
			Command:   orm.RLSAll,
			Using:     "tenant_id = current_setting('app.tenant_id', true)",
			WithCheck: "tenant_id = current_setting('app.tenant_id', true)",
		},
	}
}

/* ───────────────────────── 1. Streaming Iterators & Scopes ───────────────────────── */

func TestORMStreamIteratorsAndReusableScopes(t *testing.T) {
	mock := &p8MockExec{
		queryResult: func(sql string, _ []any) orm.Rows {
			return &p8MockRows{
				cols: []string{"id", "tenant_id", "title", "active", "embedding"},
				data: [][]any{
					{int64(1), "t1", "Doc A", true, "[1,0,0]"},
					{int64(2), "t1", "Doc B", true, "[0,1,0]"},
					{int64(3), "t1", "Doc C", true, "[0,0,1]"},
				},
			}
		},
	}
	eng := orm.New(mock, orm.PostgresDialect{})

	activeScope := func(q *orm.QueryBuilder[KnowledgeDoc]) *orm.QueryBuilder[KnowledgeDoc] {
		return q.WhereEq("active", true)
	}
	tenantScope := func(tid string) orm.Scope[KnowledgeDoc] {
		return func(q *orm.QueryBuilder[KnowledgeDoc]) *orm.QueryBuilder[KnowledgeDoc] {
			return q.WhereEq("tenant_id", tid)
		}
	}

	repo := orm.NewRepository[KnowledgeDoc](eng).WithScopes(activeScope)

	// Stream row-by-row with iter.Seq2 + AfterFind hook + early break
	var streamed []KnowledgeDoc
	for doc, err := range repo.Scoped(tenantScope("t1")).Limit(10).Stream(t.Context()) {
		if err != nil {
			t.Fatalf("Stream error: %v", err)
		}
		streamed = append(streamed, doc)
		if len(streamed) == 2 {
			break
		}
	}
	if len(streamed) != 2 || !streamed[0].Loaded || streamed[1].Title != "Doc B" || streamed[0].Embedding.Dims() != 3 {
		t.Fatalf("unexpected streamed docs: %+v", streamed)
	}
	// Verify both repo default scope and one-off scope appeared in SQL
	if len(mock.queries) == 0 || !strings.Contains(mock.queries[0].SQL, `"active" = $1`) || !strings.Contains(mock.queries[0].SQL, `"tenant_id" = $2`) {
		t.Fatalf("expected scopes in SQL, got %+v", mock.queries)
	}

	// StreamBatches yields chunks of 2 then 1
	var batchSizes []int
	for batch, err := range repo.Query().Limit(10).StreamBatches(t.Context(), 2) {
		if err != nil {
			t.Fatalf("StreamBatches error: %v", err)
		}
		batchSizes = append(batchSizes, len(batch))
	}
	if len(batchSizes) != 2 || batchSizes[0] != 2 || batchSizes[1] != 1 {
		t.Fatalf("expected batch sizes [2, 1], got %v", batchSizes)
	}
}

/* ───────────────────────── 2. Query Budgets & Lints Middleware ───────────────────────── */

func TestORMQueryBudgetsAndLintMiddleware(t *testing.T) {
	mock := &p8MockExec{}
	var violations []orm.GuardrailError

	eng := orm.New(mock, orm.PostgresDialect{}).Use(
		orm.LintMiddleware(orm.LintConfig{
			DisallowUnboundedSelect: true,
			DisallowUnscopedWrite:   true,
			DisallowSelectStar:      true,
			Strict:                  true,
			OnViolation:             func(g orm.GuardrailError) { violations = append(violations, g) },
		}),
		orm.BudgetMiddleware(orm.BudgetConfig{
			MaxQueriesPerContext: 2,
			MaxDuration:          25 * time.Millisecond,
			Strict:               true,
		}),
	)
	repo := orm.NewRepository[KnowledgeDoc](eng)

	// 1. Unbounded SELECT rejected with ErrLintViolation
	if _, err := repo.FindAll(t.Context()); !errors.Is(err, orm.ErrLintViolation) {
		t.Fatalf("expected ErrLintViolation on unbounded SELECT, got %v", err)
	}

	// 2. Unscoped DELETE rejected with ErrLintViolation
	if _, err := eng.Exec(t.Context(), `DELETE FROM "knowledge_docs"`); !errors.Is(err, orm.ErrLintViolation) {
		t.Fatalf("expected ErrLintViolation on unscoped DELETE, got %v", err)
	}

	// 3. SELECT * rejected with ErrLintViolation
	if _, err := eng.Exec(t.Context(), `SELECT * FROM "knowledge_docs" LIMIT 5`); !errors.Is(err, orm.ErrLintViolation) {
		t.Fatalf("expected ErrLintViolation on SELECT *, got %v", err)
	}

	// 4. Per-context query budget catches N+1 burst (> 2 queries)
	bCtx, tracker := orm.WithQueryBudget(t.Context())
	for i := 0; i < 2; i++ {
		if _, err := repo.Query().Limit(5).All(bCtx); err != nil {
			t.Fatalf("query %d should succeed under budget: %v", i+1, err)
		}
	}
	if _, err := repo.Query().Limit(5).All(bCtx); !errors.Is(err, orm.ErrBudgetExceeded) {
		t.Fatalf("expected ErrBudgetExceeded on 3rd query, got %v", err)
	}
	if tracker.Count() != 3 {
		t.Fatalf("expected tracker count 3, got %d", tracker.Count())
	}

	// 5. Slow query budget triggers BUDGET.TIME_EXCEEDED
	mock.queryDelay = 40 * time.Millisecond
	_, err := repo.Query().Limit(1).All(t.Context())
	var gErr *orm.GuardrailError
	if !errors.As(err, &gErr) || gErr.Code != "BUDGET.TIME_EXCEEDED" {
		t.Fatalf("expected BUDGET.TIME_EXCEEDED, got %v", err)
	}
	if len(violations) < 3 {
		t.Fatalf("expected OnViolation callbacks to record lint violations, got %d", len(violations))
	}
}

/* ───────────────────────── 3. Native pgvector Support ───────────────────────── */

func TestORMPgvectorTypeExpressionsAndIndexDDL(t *testing.T) {
	v := orm.Vector{3, 4}
	norm := v.Normalize()
	if math.Abs(float64(norm[0]-0.6)) > 1e-5 || math.Abs(float64(norm[1]-0.8)) > 1e-5 {
		t.Fatalf("unexpected Normalize result: %v", norm)
	}
	if sim := v.CosineSimilarity(orm.Vector{6, 8}); math.Abs(float64(sim-1.0)) > 1e-5 {
		t.Fatalf("expected cosine similarity 1.0, got %v", sim)
	}
	val, err := v.Value()
	if err != nil || val != "[3,4]" {
		t.Fatalf("Vector.Value = %v, %v", val, err)
	}
	var scanned orm.Vector
	if err := scanned.Scan("[0.25, 0.5, 0.75]"); err != nil || len(scanned) != 3 || scanned[1] != 0.5 {
		t.Fatalf("Vector.Scan failed: %v %v", scanned, err)
	}

	mock := &p8MockExec{}
	eng := orm.New(mock, orm.PostgresDialect{})

	// Verify DDL uses vector(3) and emits RLS statements
	ddls, err := eng.GenerateDDL(KnowledgeDoc{})
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	joined := strings.Join(ddls, "\n")
	if !strings.Contains(joined, `"embedding" vector(3)`) {
		t.Fatalf("expected vector(3) in DDL, got:\n%s", joined)
	}

	// Verify typed VectorCol filter + parameterized OrderByCosine
	emb := orm.VectorColumn("embedding")
	target := orm.Vector{0.1, 0.2, 0.3}
	repo := orm.NewRepository[KnowledgeDoc](eng)
	_, err = repo.Query().
		Filter(emb.CosineDistanceLt(target, 0.25)).
		OrderByExpr(emb.OrderByCosine(target)).
		Limit(5).
		All(t.Context())
	if err != nil {
		t.Fatalf("vector query failed: %v", err)
	}
	last := mock.queries[len(mock.queries)-1]
	if !strings.Contains(last.SQL, `("embedding" <=> $1) < $2`) ||
		!strings.Contains(last.SQL, `ORDER BY ("embedding" <=> $3) ASC`) ||
		!strings.Contains(last.SQL, `LIMIT $4`) {
		t.Fatalf("unexpected pgvector SQL: %s (args=%v)", last.SQL, last.Args)
	}

	// Verify HNSW & IVFFlat DDL helpers
	hnsw := orm.VectorIndexDDL(orm.PostgresDialect{}, "knowledge_docs", "embedding", orm.VectorIndexOptions{
		Method:         orm.VectorIndexHNSW,
		OpClass:        orm.VectorOpsCosine,
		M:              16,
		EfConstruction: 64,
	})
	if !strings.Contains(hnsw, `USING hnsw ("embedding" vector_cosine_ops) WITH (m = 16, ef_construction = 64)`) {
		t.Fatalf("unexpected HNSW DDL: %s", hnsw)
	}
	ivf := orm.VectorIndexDDL(orm.PostgresDialect{}, "knowledge_docs", "embedding", orm.VectorIndexOptions{
		Method:  orm.VectorIndexIVFFlat,
		OpClass: orm.VectorOpsL2,
		Lists:   100,
	})
	if !strings.Contains(ivf, `USING ivfflat ("embedding" vector_l2_ops) WITH (lists = 100)`) {
		t.Fatalf("unexpected IVFFlat DDL: %s", ivf)
	}
}

/* ───────────────────────── 4. Data Contracts & Live DB Verification ───────────────────────── */

func TestORMDataContractExportAndLiveDBVerification(t *testing.T) {
	// Live DB mock returning matching columns first, then missing column drift
	liveCols := [][]any{
		{"knowledge_docs", "id"},
		{"knowledge_docs", "tenant_id"},
		{"knowledge_docs", "title"},
		{"knowledge_docs", "active"},
		{"knowledge_docs", "embedding"},
	}
	mock := &p8MockExec{
		queryResult: func(sql string, _ []any) orm.Rows {
			if strings.Contains(sql, "information_schema.columns") {
				return &p8MockRows{cols: []string{"table_name", "column_name"}, data: liveCols}
			}
			return &p8MockRows{}
		},
	}
	eng := orm.New(mock, orm.PostgresDialect{})

	contractPath := filepath.Join(t.TempDir(), "contract.json")
	c, err := eng.ExportContractJSON(contractPath, KnowledgeDoc{})
	if err != nil {
		t.Fatalf("ExportContractJSON: %v", err)
	}
	if c.Hash == "" || !c.Tables["knowledge_docs"].RLSEnabled || c.Tables["knowledge_docs"].Columns["embedding"].VectorDims != 3 {
		t.Fatalf("unexpected contract contents: %+v", c.Tables["knowledge_docs"])
	}

	raw, err := os.ReadFile(contractPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	parsed, err := orm.ParseContractJSON(raw)
	if err != nil || parsed.Hash != c.Hash {
		t.Fatalf("ParseContractJSON failed: err=%v hash=%q", err, parsed.Hash)
	}

	// Tampered contract JSON fails hash check
	tampered := strings.Replace(string(raw), `"vector(3)"`, `"vector(999)"`, 1)
	if _, err := orm.ParseContractJSON([]byte(tampered)); err == nil {
		t.Fatalf("expected tampered contract JSON to fail hash check")
	}

	// Live DB matches contract -> Valid == true
	report, err := eng.VerifyContract(t.Context(), parsed)
	if err != nil || !report.Valid || report.Err() != nil {
		t.Fatalf("expected valid contract verification, got report=%+v err=%v", report, err)
	}

	// Simulate schema drift (drop "embedding" column in live DB) -> Valid == false
	liveCols = liveCols[:4]
	driftReport, err := eng.VerifyModels(t.Context(), KnowledgeDoc{})
	if err != nil {
		t.Fatalf("VerifyModels error: %v", err)
	}
	if driftReport.Valid || driftReport.Err() == nil || !strings.Contains(driftReport.Err().Error(), "embedding") {
		t.Fatalf("expected drift report flagging missing embedding column, got %+v", driftReport)
	}
}

/* ───────────────────────── 5. Declarative RLS Policies & WithRLS ───────────────────────── */

func TestORMDeclarativeRLSDDLAndWithRLS(t *testing.T) {
	mock := &p8MockExec{}
	eng := orm.New(mock, orm.PostgresDialect{})

	ddls, err := eng.GenerateDDL(KnowledgeDoc{})
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	joined := strings.Join(ddls, "\n")
	for _, want := range []string{
		`ALTER TABLE "knowledge_docs" ENABLE ROW LEVEL SECURITY`,
		`DROP POLICY IF EXISTS "tenant_isolation" ON "knowledge_docs"`,
		`CREATE POLICY "tenant_isolation" ON "knowledge_docs" AS PERMISSIVE FOR ALL USING (tenant_id = current_setting('app.tenant_id', true)) WITH CHECK (tenant_id = current_setting('app.tenant_id', true))`,
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected RLS DDL %q in:\n%s", want, joined)
		}
	}

	err = eng.WithRLS(t.Context(), map[string]string{
		"app.tenant_id": "tenant_42",
		"app.role":      "editor",
	}, func(txCtx context.Context) error {
		_, err := orm.NewRepository[KnowledgeDoc](eng).Query().Limit(5).All(txCtx)
		return err
	})
	if err != nil {
		t.Fatalf("WithRLS failed: %v", err)
	}
	if len(mock.queries) < 3 {
		t.Fatalf("expected set_config calls + SELECT, got %+v", mock.queries)
	}
	if !strings.Contains(mock.queries[0].SQL, "SELECT set_config($1, $2, true)") ||
		mock.queries[0].Args[0] != "app.role" || mock.queries[0].Args[1] != "editor" {
		t.Fatalf("unexpected first RLS set_config: %+v", mock.queries[0])
	}
	if mock.queries[1].Args[0] != "app.tenant_id" || mock.queries[1].Args[1] != "tenant_42" {
		t.Fatalf("unexpected second RLS set_config: %+v", mock.queries[1])
	}
}
