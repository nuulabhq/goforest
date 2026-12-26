# Migrate, seed and page through trails

Create a trail directory with three records. Inspect the SQL, fetch the second page over HTTP and rehearse a rollback in a disposable database.

## Start with SQLite

Use the [v0.7.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli). Run the generator in a directory where `camp` is available. The v0.5.0 CLI predates these starter options.

```bash
forest new camp --database sqlite --orm forest
cd camp
go mod tidy
export DATABASE_URL="$PWD/forest.db"
forest migrate status
forest migrate dry-run
```

Expect version `0001` to be pending. The preview prints the `CREATE TABLE trails` statement. Check the framework version used by the generated application. With v0.6.0, both previews read history without creating `forest_orm_migrations`. A v0.5.0 application can initialize that table during preview. Neither applies the pending change. Opening a SQLite connection can still create the database file.

```bash
forest migrate
forest migrate status
forest seed
forest seed
go test ./...
go run .
```

The status should now read `applied`. Repeating `forest migrate` applies zero versions. The sample seeder uses an upsert for IDs 1, 2 and 3. Running it twice keeps three rows and restores their sample names if you edited them. The generated SQLite test uses a temporary file.

## Check the second page

In another terminal, request two trails per page. Keep the URL quoted so your shell passes both parameters.

```bash
curl -fsS 'http://localhost:8080/api/trails?page=2&per_page=2'
```

```json
{
  "items": [{"id": 3, "name": "Pine Ridge"}],
  "page": 2,
  "per_page": 2,
  "total": 3,
  "total_pages": 2,
  "has_next": false,
  "has_prev": true
}
```

The generated `TrailQuery` in `database.go` defaults to page 1 and 20 rows. Try `?page=abc` for a 400 binding error and `?per_page=101` for a 422 validation error. The query orders by ID before selecting the slice. See [pagination](/docs/orm-data/pagination) for feeds and large result sets.

## Choose a driver and a query layer

Choose one starter per project. Set `DATABASE_URL` in the environment of both the commands and the server. For PostgreSQL and MySQL, create an empty database first and substitute your own connection settings.

| Project command | Example `DATABASE_URL` |
| --- | --- |
| `forest new camp-local --database sqlite --orm sql` | `file:forest.db` or leave it unset to use `forest.db` in the working directory |
| `forest new camp-pg --database postgres --orm forest` | `postgres://ranger@localhost:5432/camp` |
| `forest new camp-mysql --database mysql --orm sql` | `ranger@tcp(localhost:3306)/camp` |

Use `--orm forest` for a registered `*orm.Engine` and a typed `Paginate` query. Use `--orm sql` for a registered `*sql.DB` and explicit count and select statements. Both modes use Forest's migration history and transactional seeder. Both serve the same JSON. The MySQL starter enables timestamp parsing for migration history.

The CLI builds and runs the generated application in its project directory. You can also pass commands directly to the application, for example `go run . migrate status` or `./camp seed` after building the binary. Starting the server leaves migrations to a separate command. A successful database ping at `/ready` confirms connectivity, so also check the trails endpoint to verify that the schema exists.

## Rehearse a rollback

Stop the server and confirm that `DATABASE_URL` still points to the disposable database. **Rolling back version 0001 drops the trails table and all of its rows.** Review the `Down` statements in `migrations.go` before proceeding.

```bash
forest rollback 1
forest migrate status
forest migrate
forest seed
```

The status after rollback should return to `pending`. The last two commands recreate the schema and sample records. They cannot recover other data you added.

Append new versions to the migration list in `migrations.go`. Editing an applied `Up` statement changes its checksum and can cause drift. Use a designated migration job. The current PostgreSQL, SQLite and MySQL adapters lock concurrent apply and rollback operations on the database. MySQL can commit schema changes implicitly, so inspect both the schema and history if a migration fails. See [migration planning and drift](/docs/orm-data/migrations) for a worked upgrade.
