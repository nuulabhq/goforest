package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"github.com/nuulabhq/goforest"
	"github.com/nuulabhq/goforest/metrics"
	"github.com/nuulabhq/goforest/observe"
	"github.com/nuulabhq/goforest/orm"
	"github.com/nuulabhq/goforest/queue"
	"github.com/nuulabhq/goforest/schedule"
	"github.com/nuulabhq/goforest/trace"
	"github.com/nuulabhq/goforest/workflow"
)

/* ───────────────────────── Domain Entities ───────────────────────── */

type RawEvent struct {
	orm.Model
	Source      string `orm:"notNull,index" json:"source"`
	PayloadJSON string `orm:"notNull" json:"payload_json"`
	Processed   bool   `orm:"notNull,default:false" json:"processed"`
}

func (RawEvent) TableName() string { return "raw_events" }

type DailyMetric struct {
	orm.Model
	Source     string `orm:"unique,notNull,index" json:"source"`
	TotalCount int64  `orm:"notNull,default:0" json:"total_count"`
}

func (DailyMetric) TableName() string { return "daily_metrics" }

var (
	ColRawProcessed = orm.Column[bool]("processed")
	ColMetricSource = orm.Column[string]("source")
)

/* ───────────────────────── DTOs ───────────────────────── */

type RawEventInput struct {
	Source      string `json:"source" validate:"required"`
	PayloadJSON string `json:"payload_json" validate:"required"`
}

type BatchIngestReq struct {
	Events []RawEventInput `json:"events" validate:"required,min=1"`
}

type workerJobPayload struct {
	EventIDs []int64 `json:"event_ids"`
}

/* ───────────────────────── TimberETL Application ───────────────────────── */

type TimberETLApp struct {
	App            *forest.App
	Engine         *orm.Engine
	SQLDB          *sql.DB
	RawEvents      *orm.Repository[RawEvent]
	DailyMetrics   *orm.Repository[DailyMetric]
	WFEngine       *workflow.Engine
	Queue          queue.Queue
	Scheduler      *schedule.Scheduler
	ProcessedCount *atomic.Int64
	CompactionRuns *atomic.Int64
	workerCancel   context.CancelFunc
	workerWG       sync.WaitGroup
}

func NewTimberETLApp(ctx context.Context, sqliteDSN string) (*TimberETLApp, error) {
	if sqliteDSN == "" {
		sqliteDSN = fmt.Sprintf("file:timberetl_%d?mode=memory&cache=shared", time.Now().UnixNano())
	}

	sqlDB, err := sql.Open("sqlite", sqliteDSN)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	sqlDB.SetMaxOpenConns(1)
	if _, err := sqlDB.ExecContext(ctx, "PRAGMA foreign_keys = ON;"); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("enable foreign_keys: %w", err)
	}

	engine := orm.NewSQL(sqlDB, orm.SQLiteDialect{})
	if err := engine.AutoMigrate(ctx, RawEvent{}, DailyMetric{}); err != nil {
		_ = sqlDB.Close()
		return nil, fmt.Errorf("auto-migrate: %w", err)
	}
	if rep, err := engine.VerifyModels(ctx, RawEvent{}, DailyMetric{}); err != nil || rep.Err() != nil {
		_ = sqlDB.Close()
		if err != nil {
			return nil, err
		}
		return nil, rep.Err()
	}

	rawRepo := orm.NewRepository[RawEvent](engine)
	metricRepo := orm.NewRepository[DailyMetric](engine)
	memQueue := queue.NewMemoryQueue(queue.DefaultConfig())
	wfPersist := workflow.NewMemoryPersistence()
	wfEngine := workflow.NewEngine(wfPersist)

	var processedCount atomic.Int64
	var compactionRuns atomic.Int64

	// Durable ETL Workflow with Parallel steps + Checkpoint + Queue dispatch
	etlWF := workflow.New("etl_pipeline").
		Step("fetch_unprocessed", func(sCtx context.Context, st *workflow.State) (any, error) {
			events, err := rawRepo.Query().Filter(ColRawProcessed.Eq(false)).OrderBy("id", orm.Asc).All(sCtx)
			if err != nil {
				return nil, err
			}
			ids := make([]int64, 0, len(events))
			sources := make(map[string]int)
			for _, ev := range events {
				ids = append(ids, ev.ID)
				sources[ev.Source]++
			}
			st.Set("event_ids", ids)
			st.Set("source_counts", sources)
			st.Set("raw_events", events)
			return len(events), nil
		}).Then().
		Parallel("parallel_validate_and_profile",
			workflow.Action("validate_json_payloads", func(_ context.Context, st *workflow.State) (any, error) {
				rawVal, _ := st.Get("raw_events")
				events, _ := rawVal.([]RawEvent)
				valid := 0
				for _, ev := range events {
					if json.Valid([]byte(ev.PayloadJSON)) {
						valid++
					}
				}
				st.Set("valid_json_count", valid)
				return valid, nil
			}),
			workflow.Action("profile_event_sources", func(_ context.Context, st *workflow.State) (any, error) {
				rawCounts, _ := st.Get("source_counts")
				counts, _ := rawCounts.(map[string]int)
				st.Set("distinct_sources", len(counts))
				return len(counts), nil
			}),
		).Then().
		Checkpoint("post_parallel_validation").
		Step("dispatch_queue_batches", func(sCtx context.Context, st *workflow.State) (any, error) {
			rawIDs, _ := st.Get("event_ids")
			ids, _ := rawIDs.([]int64)
			const chunkSize = 5
			jobsEnqueued := 0
			for i := 0; i < len(ids); i += chunkSize {
				end := i + chunkSize
				if end > len(ids) {
					end = len(ids)
				}
				payload, err := json.Marshal(workerJobPayload{EventIDs: ids[i:end]})
				if err != nil {
					return nil, err
				}
				if err := memQueue.Enqueue(sCtx, &queue.Job{
					Type:    "etl.process_batch",
					Payload: payload,
				}); err != nil {
					return nil, err
				}
				jobsEnqueued++
			}
			st.Set("jobs_enqueued", jobsEnqueued)
			return jobsEnqueued, nil
		}).Then().
		Build()

	wfEngine.Register(etlWF)

	// Background worker pool (3 workers) marking raw events processed in SQLite
	workerCtx, workerCancel := context.WithCancel(context.Background())
	etlApp := &TimberETLApp{
		Engine:         engine,
		SQLDB:          sqlDB,
		RawEvents:      rawRepo,
		DailyMetrics:   metricRepo,
		WFEngine:       wfEngine,
		Queue:          memQueue,
		ProcessedCount: &processedCount,
		CompactionRuns: &compactionRuns,
		workerCancel:   workerCancel,
	}

	for i := 0; i < 3; i++ {
		etlApp.workerWG.Add(1)
		go func() {
			defer etlApp.workerWG.Done()
			for {
				job, err := memQueue.Dequeue(workerCtx, 30*time.Millisecond)
				if err != nil {
					if workerCtx.Err() != nil {
						return
					}
					continue
				}
				if job == nil {
					continue
				}
				var p workerJobPayload
				if err := json.Unmarshal(job.Payload, &p); err != nil {
					continue
				}
				for _, id := range p.EventIDs {
					ev, err := rawRepo.FindByID(workerCtx, id)
					if err != nil || ev == nil || ev.Processed {
						continue
					}
					ev.Processed = true
					if err := rawRepo.Update(workerCtx, ev); err == nil {
						processedCount.Add(1)
					}
				}
			}
		}()
	}

	// Scheduled compaction function aggregating processed RawEvents into DailyMetric
	compactDailyMetrics := func(cCtx context.Context) error {
		totals := make(map[string]int64)
		for batch, err := range rawRepo.Query().Filter(ColRawProcessed.Eq(true)).OrderBy("id", orm.Asc).StreamBatches(cCtx, 10) {
			if err != nil {
				return err
			}
			for _, ev := range batch {
				totals[ev.Source]++
			}
		}
		for source, cnt := range totals {
			existing, err := metricRepo.Query().Filter(ColMetricSource.Eq(source)).First(cCtx)
			if err == nil && existing != nil {
				existing.TotalCount = cnt
				if uErr := metricRepo.Update(cCtx, existing); uErr != nil {
					return uErr
				}
			} else {
				dm := DailyMetric{Source: source, TotalCount: cnt}
				if cErr := metricRepo.Create(cCtx, &dm); cErr != nil {
					return cErr
				}
			}
		}
		compactionRuns.Add(1)
		return nil
	}

	apiCtrl := forest.ControllerFunc(func(r *forest.Router) {
		r.POST("/events/batch", forest.Handle(func(c *forest.Ctx, req BatchIngestReq) (map[string]any, error) {
			entities := make([]RawEvent, 0, len(req.Events))
			for _, e := range req.Events {
				entities = append(entities, RawEvent{
					Source:      e.Source,
					PayloadJSON: e.PayloadJSON,
					Processed:   false,
				})
			}
			inserted, err := rawRepo.CreateBatch(c.Context(), entities)
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"inserted": inserted,
			}, nil
		})).Summary("Bulk ingest raw events via ORM CreateBatch").Tags("Ingestion")

		r.POST("/etl/run", func(c *forest.Ctx) error {
			st, err := wfEngine.Execute(c.Context(), etlWF, map[string]any{
				"triggered_at": time.Now().UTC().Format(time.RFC3339),
			})
			if err != nil {
				return err
			}
			snap := st.Snapshot()
			return c.Created(map[string]any{
				"run_id":           snap.ID,
				"status":           snap.Status,
				"valid_json_count": snap.Data["valid_json_count"],
				"distinct_sources": snap.Data["distinct_sources"],
				"jobs_enqueued":    snap.Data["jobs_enqueued"],
				"checkpoints":      snap.Checkpoints,
			})
		}).Summary("Execute parallel ETL workflow with checkpoint & queue fan-out").Tags("ETL")

		r.GET("/metrics/daily", func(c *forest.Ctx) error {
			rows, err := metricRepo.Query().OrderBy("source", orm.Asc).All(c.Context())
			if err != nil {
				return err
			}
			var grandTotal int64
			for _, row := range rows {
				grandTotal += row.TotalCount
			}
			return c.OK(map[string]any{
				"compaction_runs": compactionRuns.Load(),
				"processed_total": processedCount.Load(),
				"grand_total":     grandTotal,
				"metrics":         rows,
			})
		}).Summary("Inspect compacted daily metrics from SQLite").Tags("Metrics")

		r.GET("/events/export", func(c *forest.Ctx) error {
			return c.StreamNDJSON(func(emit func(v any) error) error {
				for batch, err := range rawRepo.Query().OrderBy("id", orm.Asc).StreamBatches(c.Context(), 5) {
					if err != nil {
						return err
					}
					for _, ev := range batch {
						if err := emit(ev); err != nil {
							return err
						}
					}
				}
				return nil
			})
		}).Summary("Zero-buffer NDJSON export using orm.StreamBatches").Tags("Export")
	})

	reg := metrics.NewMetrics()
	traceStore := trace.NewMemoryStore(500)
	obs := observe.NewCollector(traceStore)
	trace.SetRecorder(obs)
	setGlobalFalse := false

	app := forest.New([]*forest.Module{
		orm.Module(orm.ModuleOptions{Engine: engine}),
		queue.Module(memQueue),
		workflow.Module(wfEngine),
		schedule.Module(func(s *schedule.Scheduler) error {
			return s.Every("compact_daily_metrics", time.Hour, compactDailyMetrics, schedule.WithoutOverlapping())
		}),
		metrics.Module(reg),
		trace.Module(trace.ModuleOptions{Store: traceStore, MountAPI: true, SetGlobal: false}),
		observe.Module(observe.ModuleOptions{Collector: obs, SetGlobal: &setGlobalFalse}),
		forest.NewModule("timberetl").
			OnDestroy(func(_ context.Context, _ *forest.Container) error {
				workerCancel()
				etlApp.workerWG.Wait()
				return nil
			}).
			Controllers(apiCtrl),
	},
		forest.WithName("TimberETL"),
		forest.WithVersion("1.0.0"),
		forest.WithGlobalPrefix("/api/v1"),
		forest.WithOpenAPI(forest.OpenAPIConfig{Title: "TimberETL Streaming Data Pipeline API"}),
		forest.WithHealthChecks(observe.ORMHealthCheck("sqlite", engine)),
	)

	app.Use(forest.Recover(app.Logger()), forest.RequestID(), forest.Helmet())
	app.UseInterceptors(trace.Interceptor(), metrics.Interceptor(reg))

	if err := app.Init(ctx); err != nil {
		workerCancel()
		etlApp.workerWG.Wait()
		_ = sqlDB.Close()
		return nil, err
	}

	etlApp.App = app
	etlApp.Scheduler = forest.MustResolve[*schedule.Scheduler](app.Container())
	return etlApp, nil
}

func (te *TimberETLApp) Close(ctx context.Context) error {
	te.workerCancel()
	te.workerWG.Wait()
	_ = te.App.Close(ctx)
	return te.SQLDB.Close()
}
