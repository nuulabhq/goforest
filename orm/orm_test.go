package orm_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/orm"
	foresttest "github.com/nuulabhq/goforest/testing"
	"github.com/nuulabhq/goforest/trace"
)

/* ───────────────────────── Test Entities ───────────────────────── */

type Profile struct {
	ID     int64  `orm:"primaryKey,autoIncrement" json:"id"`
	UserID int64  `orm:"notNull,unique" json:"user_id"`
	Bio    string `orm:"type:varchar(200)" json:"bio"`
}

type Comment struct {
	ID     int64  `orm:"primaryKey,autoIncrement" json:"id"`
	PostID int64  `orm:"notNull,index" json:"post_id"`
	Body   string `orm:"notNull" json:"body"`
}

type Post struct {
	orm.Model
	UserID   int64     `orm:"notNull,index" json:"user_id"`
	Title    string    `orm:"notNull" validate:"required,min=3" json:"title"`
	Views    int64     `orm:"default:0" json:"views"`
	Tags     []string  `orm:"json" json:"tags"`
	Comments []Comment `orm:"hasMany:Comment,foreignKey:post_id" json:"comments,omitempty"`
}

type User struct {
	orm.SoftDeleteModel
	Email        string   `orm:"notNull,unique,index" validate:"required,email" json:"email"`
	Name         string   `orm:"notNull" validate:"required,min=2" json:"name"`
	Role         string   `orm:"default:'member'" json:"role"`
	PasswordHash string   `orm:"column:password_hash" json:"-"`
	Posts        []Post   `orm:"hasMany:Post,foreignKey:user_id" json:"posts,omitempty"`
	Profile      *Profile `orm:"hasOne:Profile,foreignKey:user_id" json:"profile,omitempty"`

	hookLog []string
}

func (u *User) BeforeCreate(_ context.Context) error {
	u.hookLog = append(u.hookLog, "before_create")
	if u.Role == "" {
		u.Role = "member"
	}
	return nil
}

func (u *User) AfterCreate(_ context.Context) error {
	u.hookLog = append(u.hookLog, "after_create")
	return nil
}

func (u *User) AfterFind(_ context.Context) error {
	u.hookLog = append(u.hookLog, "after_find")
	return nil
}

var UserCols = struct {
	ID        orm.Col[int64]
	Email     orm.Col[string]
	Name      orm.Col[string]
	Role      orm.Col[string]
	CreatedAt orm.Col[time.Time]
}{
	ID:        orm.Column[int64]("id"),
	Email:     orm.Column[string]("email"),
	Name:      orm.Column[string]("name"),
	Role:      orm.Column[string]("role"),
	CreatedAt: orm.Column[time.Time]("created_at"),
}

/* ───────────────────────── Scriptable Mock Executor ───────────────────────── */

type recordedCall struct {
	Op   string
	SQL  string
	Args []any
}

type memRow struct {
	vals []any
	err  error
}

func (r *memRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	for i := range dest {
		if i < len(r.vals) {
			assignScan(dest[i], r.vals[i])
		}
	}
	return nil
}

type memRows struct {
	cols []string
	data [][]any
	idx  int
}

func (r *memRows) Next() bool {
	if r.idx >= len(r.data) {
		return false
	}
	r.idx++
	return true
}

func (r *memRows) Columns() ([]string, error) { return r.cols, nil }
func (r *memRows) Scan(dest ...any) error {
	row := r.data[r.idx-1]
	for i := range dest {
		if i < len(row) {
			assignScan(dest[i], row[i])
		}
	}
	return nil
}
func (r *memRows) Err() error   { return nil }
func (r *memRows) Close() error { return nil }

func assignScan(dst any, src any) {
	if src == nil {
		return
	}
	dv := reflect.ValueOf(dst)
	if dv.Kind() != reflect.Pointer || dv.IsNil() {
		return
	}
	sv := reflect.ValueOf(src)
	target := dv.Elem()
	if target.Kind() == reflect.Pointer {
		if sv.Kind() == reflect.Pointer {
			target.Set(sv)
		} else {
			p := reflect.New(target.Type().Elem())
			p.Elem().Set(sv.Convert(target.Type().Elem()))
			target.Set(p)
		}
		return
	}
	if sv.Type().AssignableTo(target.Type()) {
		target.Set(sv)
	} else if sv.Type().ConvertibleTo(target.Type()) {
		target.Set(sv.Convert(target.Type()))
	}
}

type mockExecutor struct {
	mu          sync.Mutex
	calls       []recordedCall
	onQuery     func(sql string, args []any) (orm.Rows, error)
	onQueryRow  func(sql string, args []any) orm.Row
	onExec      func(sql string, args []any) (orm.ExecResult, error)
	txCommitted int
	txRolled    int
}

func (m *mockExecutor) record(op, sql string, args []any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, recordedCall{Op: op, SQL: sql, Args: args})
}

func (m *mockExecutor) Exec(_ context.Context, sql string, args ...any) (orm.ExecResult, error) {
	m.record("exec", sql, args)
	if m.onExec != nil {
		return m.onExec(sql, args)
	}
	return orm.ExecResult{RowsAffected: 1, LastInsertID: 1}, nil
}

func (m *mockExecutor) Query(_ context.Context, sql string, args ...any) (orm.Rows, error) {
	m.record("query", sql, args)
	if m.onQuery != nil {
		return m.onQuery(sql, args)
	}
	return &memRows{}, nil
}

func (m *mockExecutor) QueryRow(_ context.Context, sql string, args ...any) orm.Row {
	m.record("query_row", sql, args)
	if m.onQueryRow != nil {
		return m.onQueryRow(sql, args)
	}
	return &memRow{vals: []any{int64(1)}}
}

func (m *mockExecutor) Begin(_ context.Context) (orm.TxExecutor, error) {
	m.record("begin", "BEGIN", nil)
	return &mockTx{parent: m}, nil
}

func (m *mockExecutor) Close() error { return nil }

type mockTx struct{ parent *mockExecutor }

func (t *mockTx) Exec(ctx context.Context, sql string, args ...any) (orm.ExecResult, error) {
	return t.parent.Exec(ctx, sql, args...)
}
func (t *mockTx) Query(ctx context.Context, sql string, args ...any) (orm.Rows, error) {
	return t.parent.Query(ctx, sql, args...)
}
func (t *mockTx) QueryRow(ctx context.Context, sql string, args ...any) orm.Row {
	return t.parent.QueryRow(ctx, sql, args...)
}
func (t *mockTx) Begin(ctx context.Context) (orm.TxExecutor, error) { return t, nil }
func (t *mockTx) Commit(_ context.Context) error {
	t.parent.mu.Lock()
	t.parent.txCommitted++
	t.parent.mu.Unlock()
	t.parent.record("commit", "COMMIT", nil)
	return nil
}
func (t *mockTx) Rollback(_ context.Context) error {
	t.parent.mu.Lock()
	t.parent.txRolled++
	t.parent.mu.Unlock()
	t.parent.record("rollback", "ROLLBACK", nil)
	return nil
}
func (t *mockTx) Close() error { return nil }

/* ───────────────────────── Tests ───────────────────────── */

func TestDrizzleTypeSafeExpressionsAndDialects(t *testing.T) {
	pgEng := orm.New(&mockExecutor{}, orm.PostgresDialect{})
	sqlStr, args := orm.Query[User](pgEng).
		Omit("password_hash").
		Filter(orm.And(
			UserCols.Role.In("admin", "editor"),
			orm.Or(
				UserCols.Email.ILike("%@forest.dev"),
				orm.Not(UserCols.ID.Between(10, 20)),
			),
		)).
		OrderByExpr(UserCols.CreatedAt.Desc()).
		Limit(25).
		Offset(50).
		ToSQL()

	if strings.Contains(sqlStr, "password_hash") {
		t.Fatalf("Omit failed: password_hash still present in %s", sqlStr)
	}
	if !strings.Contains(sqlStr, `"users"."deleted_at" IS NULL`) {
		t.Fatalf("expected automatic soft-delete filter in %s", sqlStr)
	}
	if !strings.Contains(sqlStr, `"role" IN ($1, $2)`) {
		t.Fatalf("expected Postgres numbered placeholders in %s", sqlStr)
	}
	if !strings.Contains(sqlStr, `"email" ILIKE $3`) {
		t.Fatalf("expected native Postgres ILIKE in %s", sqlStr)
	}
	if !strings.Contains(sqlStr, `NOT ("id" BETWEEN $4 AND $5)`) {
		t.Fatalf("expected NOT BETWEEN in %s", sqlStr)
	}
	if !strings.Contains(sqlStr, `ORDER BY "created_at" DESC LIMIT $6 OFFSET $7`) {
		t.Fatalf("expected ORDER/LIMIT/OFFSET in %s", sqlStr)
	}
	if len(args) != 7 {
		t.Fatalf("expected 7 bound args, got %d: %v", len(args), args)
	}

	// Verify SQLite dialect uses ? placeholders and LOWER() LIKE LOWER()
	sqEng := orm.New(&mockExecutor{}, orm.SQLiteDialect{})
	sqSQL, _ := orm.Query[User](sqEng).Filter(UserCols.Email.ILike("%@forest.dev")).ToSQL()
	if !strings.Contains(sqSQL, `LOWER("email") LIKE LOWER(?)`) {
		t.Fatalf("expected SQLite case-insensitive LIKE, got %s", sqSQL)
	}

	// Verify MySQL dialect uses backticks
	myEng := orm.New(&mockExecutor{}, orm.MySQLDialect{})
	mySQL, _ := orm.Query[User](myEng).Filter(UserCols.Name.Eq("Paul")).ToSQL()
	if !strings.Contains(mySQL, "FROM `users`") || !strings.Contains(mySQL, "`name` = ?") {
		t.Fatalf("expected MySQL backticks, got %s", mySQL)
	}
}

func TestRepositoryCRUDHooksBatchUpsertAndAtomicIncrement(t *testing.T) {
	mock := &mockExecutor{
		onQueryRow: func(sql string, _ []any) orm.Row {
			return &memRow{vals: []any{int64(42)}}
		},
	}
	eng := orm.New(mock, orm.PostgresDialect{})
	repo := orm.NewRepository[User](eng)
	ctx := context.Background()

	// Validation failure before hitting DB
	bad := &User{Email: "not-an-email", Name: "A"}
	if err := repo.Create(ctx, bad); err == nil {
		t.Fatalf("expected validation error on invalid User")
	}

	// Valid Create runs BeforeCreate, populates RETURNING ID=42, stamps timestamps, runs AfterCreate
	u := &User{Email: "paul@forest.dev", Name: "Paul Bunyan"}
	if err := repo.Create(ctx, u); err != nil {
		t.Fatalf("Create: %v", err)
	}
	if u.ID != 42 || u.Role != "member" || u.CreatedAt.IsZero() {
		t.Fatalf("unexpected created user: %+v", u)
	}
	if strings.Join(u.hookLog, ",") != "before_create,after_create" {
		t.Fatalf("unexpected hook sequence: %v", u.hookLog)
	}

	// CreateBatch emits single multi-row INSERT VALUES (...), (...)
	batch := []User{
		{Email: "a@forest.dev", Name: "Alice"},
		{Email: "b@forest.dev", Name: "Bob"},
	}
	if _, err := repo.CreateBatch(ctx, batch); err != nil {
		t.Fatalf("CreateBatch: %v", err)
	}
	lastSQL := mock.calls[len(mock.calls)-1].SQL
	if !strings.Contains(lastSQL, "VALUES ($1,") || strings.Count(lastSQL, "), (") != 1 {
		t.Fatalf("expected single multi-row INSERT batch, got %s", lastSQL)
	}

	// Upsert emits ON CONFLICT ("email") DO UPDATE SET ... RETURNING "id"
	if err := repo.Upsert(ctx, u, "email"); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	upsertSQL := mock.calls[len(mock.calls)-1].SQL
	if !strings.Contains(upsertSQL, `ON CONFLICT ("email") DO UPDATE SET`) || !strings.Contains(upsertSQL, `RETURNING "id"`) {
		t.Fatalf("unexpected Upsert SQL: %s", upsertSQL)
	}

	// Atomic Increment / Decrement
	postRepo := orm.NewRepository[Post](eng)
	if err := postRepo.Increment(ctx, int64(7), "views", 5); err != nil {
		t.Fatalf("Increment: %v", err)
	}
	incSQL := mock.calls[len(mock.calls)-1].SQL
	if !strings.Contains(incSQL, `SET "views" = "views" + $1 WHERE "id" = $2`) {
		t.Fatalf("unexpected Increment SQL: %s", incSQL)
	}
}

func TestNestedPreloadRelationsAndJSONColumns(t *testing.T) {
	now := time.Now().UTC()
	mock := &mockExecutor{
		onQuery: func(sql string, _ []any) (orm.Rows, error) {
			switch {
			case strings.Contains(sql, `FROM "users"`):
				return &memRows{
					cols: []string{"id", "created_at", "updated_at", "email", "name", "role"},
					data: [][]any{
						{int64(1), now, now, "paul@forest.dev", "Paul", "admin"},
					},
				}, nil
			case strings.Contains(sql, `FROM "posts"`):
				return &memRows{
					cols: []string{"id", "created_at", "updated_at", "user_id", "title", "views", "tags"},
					data: [][]any{
						{int64(10), now, now, int64(1), "Hello Forest", int64(99), []byte(`["go","orm"]`)},
					},
				}, nil
			case strings.Contains(sql, `FROM "comments"`):
				return &memRows{
					cols: []string{"id", "post_id", "body"},
					data: [][]any{
						{int64(100), int64(10), "Love this ORM!"},
						{int64(101), int64(10), "Zero N+1 queries!"},
					},
				}, nil
			case strings.Contains(sql, `FROM "profiles"`):
				return &memRows{
					cols: []string{"id", "user_id", "bio"},
					data: [][]any{
						{int64(5), int64(1), "Lumberjack gopher"},
					},
				}, nil
			}
			return &memRows{}, nil
		},
	}

	eng := orm.New(mock, orm.PostgresDialect{})
	users, err := orm.Query[User](eng).
		Preload("Posts.Comments", "Profile").
		All(context.Background())
	if err != nil {
		t.Fatalf("Preload query failed: %v", err)
	}
	if len(users) != 1 {
		t.Fatalf("expected 1 user, got %d", len(users))
	}
	u := users[0]
	if u.Profile == nil || u.Profile.Bio != "Lumberjack gopher" {
		t.Fatalf("expected HasOne Profile preloaded, got %+v", u.Profile)
	}
	if len(u.Posts) != 1 || len(u.Posts[0].Tags) != 2 || u.Posts[0].Tags[0] != "go" {
		t.Fatalf("expected HasMany Posts + JSON Tags decoded, got %+v", u.Posts)
	}
	if len(u.Posts[0].Comments) != 2 || u.Posts[0].Comments[1].Body != "Zero N+1 queries!" {
		t.Fatalf("expected nested 2-level Posts.Comments preloaded, got %+v", u.Posts[0].Comments)
	}
	if len(u.hookLog) == 0 || u.hookLog[0] != "after_find" {
		t.Fatalf("expected AfterFind hook called, got %v", u.hookLog)
	}
}

func TestCursorPaginationOffsetPaginationAndSavepointTransactions(t *testing.T) {
	now := time.Now().UTC()
	mock := &mockExecutor{
		onQueryRow: func(sql string, _ []any) orm.Row {
			return &memRow{vals: []any{int64(5)}}
		},
		onQuery: func(sql string, _ []any) (orm.Rows, error) {
			return &memRows{
				cols: []string{"id", "created_at", "updated_at", "email", "name", "role"},
				data: [][]any{
					{int64(1), now, now, "a@forest.dev", "A", "member"},
					{int64(2), now, now, "b@forest.dev", "B", "member"},
					{int64(3), now, now, "c@forest.dev", "C", "member"},
				},
			}, nil
		},
	}

	var mwHits int
	eng := orm.New(mock, orm.PostgresDialect{}).Use(func(ctx context.Context, evt orm.QueryEvent, next func(context.Context) error) error {
		mwHits++
		return next(ctx)
	})

	// CursorPaginate fetches limit+1 (3 rows for limit=2) -> returns 2 items, HasMore=true, NextCursor=2
	cp, err := orm.Query[User](eng).CursorPaginate(context.Background(), "id", nil, 2)
	if err != nil {
		t.Fatalf("CursorPaginate: %v", err)
	}
	if len(cp.Items) != 2 || !cp.HasMore || cp.NextCursor != int64(2) {
		t.Fatalf("unexpected CursorPage: %+v", cp)
	}

	// Offset Paginate
	page, err := orm.Query[User](eng).Paginate(context.Background(), 1, 2)
	if err != nil {
		t.Fatalf("Paginate: %v", err)
	}
	if page.Total != 5 || page.TotalPages != 3 || !page.HasNext || page.HasPrev {
		t.Fatalf("unexpected Page: %+v", page)
	}

	// Nested Savepoint Transaction: inner error rolls back only savepoint, outer commits!
	err = eng.Transaction(context.Background(), func(ctx context.Context) error {
		_ = eng.Transaction(ctx, func(inner context.Context) error {
			return errors.New("inner failure")
		})
		return nil
	})
	if err != nil {
		t.Fatalf("outer Transaction should commit cleanly: %v", err)
	}
	if mock.txCommitted != 1 || mock.txRolled != 0 {
		t.Fatalf("expected 1 commit, 0 full rollbacks; got commit=%d rollback=%d", mock.txCommitted, mock.txRolled)
	}
	var sawSavepoint, sawRollbackSP bool
	for _, c := range mock.calls {
		if strings.HasPrefix(c.SQL, "SAVEPOINT forest_sp_1") {
			sawSavepoint = true
		}
		if strings.HasPrefix(c.SQL, "ROLLBACK TO SAVEPOINT forest_sp_1") {
			sawRollbackSP = true
		}
	}
	if !sawSavepoint || !sawRollbackSP {
		t.Fatalf("expected SAVEPOINT and ROLLBACK TO SAVEPOINT calls, got %+v", mock.calls)
	}
	if mwHits == 0 {
		t.Fatalf("expected QueryMiddleware to fire")
	}
}

func TestSchemaDiffAndMigrationExport(t *testing.T) {
	type UserV1 struct {
		ID    int64  `orm:"primaryKey,autoIncrement"`
		Email string `orm:"notNull,unique"`
	}
	type UserV2 struct {
		ID       int64  `orm:"primaryKey,autoIncrement"`
		Email    string `orm:"notNull,unique"`
		FullName string `orm:"column:full_name,notNull,index"`
	}

	eng := orm.New(&mockExecutor{}, orm.PostgresDialect{})
	snap1, err := eng.Snapshot(&UserV1{})
	if err != nil {
		t.Fatalf("Snapshot v1: %v", err)
	}
	// Normalize table names to simulate same table evolving across versions
	snap2, err := eng.Snapshot(&UserV2{})
	if err != nil {
		t.Fatalf("Snapshot v2: %v", err)
	}
	snap1.Tables["users"] = snap1.Tables["user_v1s"]
	delete(snap1.Tables, "user_v1s")
	snap2.Tables["users"] = snap2.Tables["user_v2s"]
	delete(snap2.Tables, "user_v2s")

	plan := eng.DiffSchemas(snap1, snap2)
	joinedUp := strings.Join(plan.UpStatements, "\n")
	if !strings.Contains(joinedUp, `ALTER TABLE "users" ADD COLUMN "full_name" TEXT NOT NULL`) {
		t.Fatalf("expected ALTER TABLE ADD COLUMN in diff:\n%s", joinedUp)
	}
	if !strings.Contains(joinedUp, `CREATE INDEX IF NOT EXISTS`) {
		t.Fatalf("expected CREATE INDEX in diff:\n%s", joinedUp)
	}

	dir := t.TempDir()
	path, err := eng.ExportMigrationSQL(dir, "add full name", plan)
	if err != nil {
		t.Fatalf("ExportMigrationSQL: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(raw), "-- +migrate Up") || !strings.Contains(string(raw), "-- +migrate Down") {
		t.Fatalf("unexpected exported migration %s: %v", filepath.Base(path), err)
	}
}

type diUsersController struct {
	repo *orm.Repository[User]
}

func newDIUsersController(repo *orm.Repository[User]) *diUsersController {
	return &diUsersController{repo: repo}
}

func (c *diUsersController) Routes(r *forest.Router) {
	r.GET("/users", forest.HandleNoBody(func(ctx *forest.Ctx) ([]User, error) {
		return c.repo.FindAll(ctx.Context())
	}))
}

func TestForestDIForFeatureAndTracingIntegration(t *testing.T) {
	now := time.Now().UTC()
	mock := &mockExecutor{
		onQuery: func(_ string, _ []any) (orm.Rows, error) {
			return &memRows{
				cols: []string{"id", "created_at", "updated_at", "email", "name", "role"},
				data: [][]any{{int64(1), now, now, "timber@forest.dev", "Timber", "admin"}},
			}, nil
		},
	}

	traceStore := trace.NewMemoryStore(100)
	eng := orm.New(mock, orm.PostgresDialect{})

	usersMod := forest.NewModule("users").
		Providers(orm.ForFeature[User]()).
		Controllers(newDIUsersController)

	ta := foresttest.New(t, []*forest.Module{
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: true}),
		orm.Module(orm.ModuleOptions{Engine: eng, Models: []any{&User{}}, AutoMigrate: true}),
		usersMod,
	})
	ta.App().UseInterceptors(trace.Interceptor())

	var out []User
	res := ta.Get("/users").Do().ExpectStatus(http.StatusOK).DecodeJSON(&out)
	if len(out) != 1 || out[0].Email != "timber@forest.dev" {
		t.Fatalf("unexpected DI ORM response: %+v", out)
	}

	// Verify ORM emitted a child trace span under the HTTP request's trace ID
	traceID := res.Rec.Header().Get("X-Trace-ID")
	spans, ok := traceStore.Trace(traceID)
	if !ok {
		t.Fatalf("expected trace %q in traceStore", traceID)
	}
	var sawORMSpan bool
	for _, s := range spans {
		if strings.HasPrefix(s.Name, "orm.select") && fmt.Sprint(s.Attrs["db.table"]) == "users" {
			sawORMSpan = true
		}
	}
	if !sawORMSpan {
		t.Fatalf("expected orm.select span recorded in trace %s, got %d spans", traceID, len(spans))
	}
}

func TestForeignKeysFromTagsAndBelongsTo(t *testing.T) {
	type Author struct {
		ID   int64  `orm:"primaryKey,autoIncrement"`
		Name string `orm:"notNull"`
	}
	type Book struct {
		ID       int64   `orm:"primaryKey,autoIncrement"`
		AuthorID int64   `orm:"notNull,onDelete:cascade"`
		Author   *Author `orm:"belongsTo:Author,foreignKey:author_id"`
		OrgID    int64   `orm:"fk:orgs(id),onDelete:set_null,onUpdate:cascade"`
	}

	eng := orm.New(&mockExecutor{}, orm.PostgresDialect{})
	ddl, err := eng.GenerateDDL(&Book{})
	if err != nil {
		t.Fatalf("GenerateDDL: %v", err)
	}
	sqlStr := strings.Join(ddl, "\n")
	if !strings.Contains(sqlStr, `"author_id" BIGINT NOT NULL REFERENCES "authors"("id") ON DELETE CASCADE`) {
		t.Fatalf("expected auto-wired BelongsTo FK with ON DELETE CASCADE, got:\n%s", sqlStr)
	}
	if !strings.Contains(sqlStr, `"org_id" BIGINT REFERENCES "orgs"("id") ON DELETE SET NULL ON UPDATE CASCADE`) {
		t.Fatalf("expected explicit fk: tag constraint, got:\n%s", sqlStr)
	}
}

func TestPreloadWithScopedColumnsFilterAndExplain(t *testing.T) {
	now := time.Now().UTC()
	var preloadSQL string
	var explainSQL string
	mock := &mockExecutor{
		onQuery: func(sql string, _ []any) (orm.Rows, error) {
			switch {
			case strings.HasPrefix(sql, "EXPLAIN ANALYZE"):
				explainSQL = sql
				return &memRows{cols: []string{"QUERY PLAN"}, data: [][]any{{"Seq Scan on users"}}}, nil
			case strings.Contains(sql, `FROM "users"`):
				return &memRows{
					cols: []string{"id", "created_at", "updated_at", "email", "name", "role"},
					data: [][]any{{int64(1), now, now, "paul@forest.dev", "Paul", "admin"}},
				}, nil
			case strings.Contains(sql, `FROM "posts"`):
				preloadSQL = sql
				return &memRows{
					cols: []string{"id", "title", "user_id"},
					data: [][]any{{int64(10), "Scoped Post", int64(1)}},
				}, nil
			}
			return &memRows{}, nil
		},
	}

	eng := orm.New(mock, orm.PostgresDialect{})
	viewsCol := orm.Column[int64]("views")
	users, err := orm.Query[User](eng).
		Debug().
		PreloadWith("Posts",
			orm.PreloadSelect("id", "title"),
			orm.PreloadFilter(viewsCol.Gte(10)),
			orm.PreloadOrderBy("views", orm.Desc),
			orm.PreloadLimit(5),
		).
		All(context.Background())
	if err != nil {
		t.Fatalf("PreloadWith failed: %v", err)
	}
	if len(users) != 1 || len(users[0].Posts) != 1 || users[0].Posts[0].Title != "Scoped Post" {
		t.Fatalf("unexpected PreloadWith result: %+v", users)
	}
	if strings.Contains(preloadSQL, `"tags"`) {
		t.Fatalf("expected PreloadSelect to omit unselected 'tags' column, got: %s", preloadSQL)
	}
	if !strings.Contains(preloadSQL, `"user_id"`) || !strings.Contains(preloadSQL, `"views" >= $2`) || !strings.Contains(preloadSQL, `ORDER BY "views" DESC LIMIT $3`) {
		t.Fatalf("unexpected scoped preload SQL: %s", preloadSQL)
	}

	plan, err := orm.Query[User](eng).Filter(UserCols.Role.Eq("admin")).Explain(context.Background(), true)
	if err != nil || len(plan) != 1 || plan[0] != "Seq Scan on users" || !strings.HasPrefix(explainSQL, "EXPLAIN ANALYZE SELECT") {
		t.Fatalf("unexpected Explain result: plan=%v sql=%q err=%v", plan, explainSQL, err)
	}
}

func TestMigratorUpRollbackDriftAndDryRun(t *testing.T) {
	applied := make(map[string]orm.AppliedMigration)
	mock := &mockExecutor{
		onQuery: func(sql string, _ []any) (orm.Rows, error) {
			var data [][]any
			for _, a := range applied {
				data = append(data, []any{a.Version, a.Name, a.Checksum, a.AppliedAt})
			}
			return &memRows{cols: []string{"version", "name", "checksum", "applied_at"}, data: data}, nil
		},
		onExec: func(sql string, args []any) (orm.ExecResult, error) {
			if strings.HasPrefix(sql, `INSERT INTO "forest_orm_migrations"`) && len(args) == 4 {
				v := args[0].(string)
				applied[v] = orm.AppliedMigration{
					Version:   v,
					Name:      args[1].(string),
					Checksum:  args[2].(string),
					AppliedAt: args[3].(time.Time),
				}
			}
			if strings.HasPrefix(sql, `DELETE FROM "forest_orm_migrations"`) && len(args) == 1 {
				delete(applied, args[0].(string))
			}
			return orm.ExecResult{RowsAffected: 1}, nil
		},
	}

	eng := orm.New(mock, orm.PostgresDialect{})
	m1 := orm.Migration{Version: "001", Name: "create_users", Up: []string{"CREATE TABLE users (id BIGSERIAL PRIMARY KEY)"}, Down: []string{"DROP TABLE users"}}
	m2 := orm.Migration{Version: "002", Name: "add_bio", Up: []string{"ALTER TABLE users ADD COLUMN bio TEXT"}, Down: []string{"ALTER TABLE users DROP COLUMN bio"}}

	migrator := orm.NewMigrator(eng, m1, m2)
	ctx := context.Background()

	// DryRun lists pending SQL without applying
	pending, err := migrator.DryRun(ctx)
	if err != nil || len(pending) != 2 {
		t.Fatalf("DryRun: expected 2 pending statements, got %d err=%v", len(pending), err)
	}

	// Up applies both migrations
	ran, err := migrator.Up(ctx)
	if err != nil || len(ran) != 2 {
		t.Fatalf("Up: expected 2 ran, got %v err=%v", ran, err)
	}

	// Drift detection catches modified historical migration without wiping DB
	tampered := orm.Migration{Version: "001", Name: "create_users", Up: []string{"CREATE TABLE users (id INT PRIMARY KEY)"}, Down: m1.Down}
	driftedMigrator := orm.NewMigrator(eng, tampered, m2)
	if _, err := driftedMigrator.Up(ctx); !errors.Is(err, orm.ErrMigrationDrift) {
		t.Fatalf("expected ErrMigrationDrift on altered migration, got %v", err)
	}
	statuses, err := driftedMigrator.Status(ctx)
	if err != nil || statuses[0].State != "drifted" || statuses[1].State != "applied" {
		t.Fatalf("unexpected drift status: %+v err=%v", statuses, err)
	}

	// Rollback cleanly reverts the latest migration (002)
	rolled, err := migrator.Rollback(ctx, 1)
	if err != nil || len(rolled) != 1 || rolled[0] != "002" {
		t.Fatalf("Rollback: expected [002], got %v err=%v", rolled, err)
	}
	if _, stillApplied := applied["002"]; stillApplied {
		t.Fatalf("expected 002 to be removed from history table")
	}
}
