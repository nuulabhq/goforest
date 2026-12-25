//go:build ignore

// Run with FOREST_TEST_POSTGRES_URL pointing to a disposable PostgreSQL database.
// This prints observations, so a behavior change need not preserve an old bug.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nuulabhq/goforest/orm"
)

type Park struct {
	ID     int64   `orm:"primaryKey"`
	Trails []Trail `orm:"hasMany,foreignKey:park_id"`
}

type Trail struct {
	ID     int64 `orm:"primaryKey"`
	ParkID int64
}

type Group struct {
	ParkID, Samples int64
}

func (Group) TableName() string { return "trails" }

type Ticket struct {
	ID    int64 `orm:"primaryKey,autoIncrement"`
	Label string
}

func main() {
	dsn := os.Getenv("FOREST_TEST_POSTGRES_URL")
	if dsn == "" {
		log.Fatal("Set FOREST_TEST_POSTGRES_URL to a disposable PostgreSQL database")
	}
	if err := observe(dsn); err != nil {
		log.Fatal(err)
	}
}

func observe(dsn string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return err
	}
	// Keep temporary tables on one connection. Never resolve a permanent table.
	cfg.MaxConns, cfg.MinConns = 1, 0
	cfg.ConnConfig.RuntimeParams["search_path"] = "pg_temp"
	p, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return err
	}
	defer p.Close()
	_, err = p.Exec(ctx, `
		CREATE TEMP TABLE parks (id bigint PRIMARY KEY);
		CREATE TEMP TABLE trails (id bigint PRIMARY KEY, park_id bigint NOT NULL);
		CREATE TEMP TABLE tickets (id bigserial PRIMARY KEY, label text UNIQUE);
		INSERT INTO parks VALUES (1), (2);
		INSERT INTO trails SELECT n, CASE WHEN n <= 4 THEN 1 ELSE 2 END FROM generate_series(1,8) n;`)
	if err != nil {
		return err
	}
	db := orm.NewPGXPool(p)

	page := func(cursor any) ([]int64, any, error) {
		rows, err := orm.Query[Trail](db).OrderBy("id", orm.Desc).CursorPaginate(ctx, "id", cursor, 2)
		if err != nil {
			return nil, nil, err
		}
		var ids []int64
		for _, row := range rows.Items {
			ids = append(ids, row.ID)
		}
		return ids, rows.NextCursor, nil
	}
	first, cursor, err := page(nil)
	if err != nil {
		return err
	}
	second, _, err := page(cursor)
	if err != nil {
		return err
	}
	fmt.Printf("Descending pages %v then %v (cursor %v)\n", first, second, cursor)

	report, err := orm.Query[Group](db).Select("park_id", "COUNT(*) AS samples").
		GroupBy("park_id").Having("COUNT(*) >= ?", 3).Paginate(ctx, 1, 12)
	if err != nil {
		return err
	}
	fmt.Printf("Grouped page has %d groups and reports total %d\n", len(report.Items), report.Total)

	parents, err := orm.Query[Park](db).OrderBy("id", orm.Asc).
		PreloadWith("Trails", orm.PreloadOrderBy("id", orm.Asc), orm.PreloadLimit(3)).All(ctx)
	if err != nil {
		return err
	}
	for _, park := range parents {
		fmt.Printf("Park %d received %d trails with limit 3\n", park.ID, len(park.Trails))
	}

	repo := orm.NewRepository[Ticket](db)
	factory := orm.NewFactory(repo, func(int) Ticket { return Ticket{Label: "duplicate"} })
	_, err = factory.CreateMany(ctx, 2)
	var constraint *pgconn.PgError
	if !errors.As(err, &constraint) || constraint.Code != "23505" {
		return fmt.Errorf("expected a duplicate label on the second insert, got %v", err)
	}
	n, err := repo.Query().WhereEq("label", "duplicate").Count(ctx)
	if err != nil {
		return err
	}
	fmt.Printf("Factory left %d rows after the second insert failed\n", n)

	// Interleave a competing write exactly once, after the initial read.
	var competingErr error
	_, created, err := repo.FindOrCreate(ctx, orm.Column[string]("label").Eq("claimed"), func() Ticket {
		_, competingErr = p.Exec(ctx, "INSERT INTO tickets(label) VALUES('claimed')")
		return Ticket{Label: "claimed"}
	})
	if competingErr != nil {
		return competingErr
	}
	if errors.As(err, &constraint) && constraint.Code == "23505" {
		fmt.Printf("FindOrCreate returned SQLSTATE %s after a competing insert\n", constraint.Code)
	} else if err != nil {
		return err
	} else {
		fmt.Printf("FindOrCreate returned a record after a competing insert (created=%v)\n", created)
	}
	return nil
}
