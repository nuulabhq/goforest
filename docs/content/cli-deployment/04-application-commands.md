# Application commands, queue workers and schedules

Build a command that counts module directories, run it on a schedule and check how a worker handles jobs from a separate process.

## Run a command without starting HTTP

Use the [v0.6.0 CLI](/docs/cli-deployment#1-installing-the-forest-cli) and a fresh HTTP application. The console lives in the generated project. Installing the CLI alone leaves an older project's source unchanged. The standalone MCP starter has its own entry point.

```bash
forest new ranger-api --module example.org/ranger-api
cd ranger-api
go mod tidy
forest commands
forest commands greet --name Cedar --times 2
```

The list should include `greet`. The second command prints `Hello, Cedar!` twice and exits. Try `--times 0` and check the exit status. The command accepts integers from 1 to 100.

The generated `main.go` dispatches console arguments before it opens the HTTP listener. You can use the same commands with Go or with the [compiled service](/docs/cli-deployment/deploy-a-service). Run each command from the application's module root.

| Task | Forest CLI | Go |
| --- | --- | --- |
| List application commands | `forest commands` | `go run . commands` |
| Inspect a command's flags | `forest commands greet --help` | `go run . commands greet --help` |
| Process one job | `forest queue work --once` | `go run . queue work --once` |
| Run a task immediately | `forest schedule run --once` | `go run . schedule run --once` |

## Generate and customize a command

```bash
forest g command report
forest commands list
forest commands report --name Cedar
```

Look for `report` in the list and `report: Cedar` in the output. In `command_report_cmd.go`, the `init` function calls `registerCommand` from `console.go`. A handler receives a context, the arguments after the command name and an output writer. Each command name must be unique. The starter already uses `greet` and reserves `list` and `help`.

To turn the stub into a project inventory, keep the `package main` line and replace everything below it with this code.

```go
import (
    "context"
    "flag"
    "fmt"
    "io"
    "os"
)

func init() {
    registerCommand("report", "Count module directories", report)
}

func report(ctx context.Context, args []string, out io.Writer) error {
    flags := flag.NewFlagSet("report", flag.ContinueOnError)
    flags.SetOutput(out)
    dir := flags.String("dir", "modules", "directory to inspect")
    if err := flags.Parse(args); err != nil {
        return err
    }
    if flags.NArg() != 0 {
        return fmt.Errorf("usage: report [--dir modules]")
    }
    entries, err := os.ReadDir(*dir)
    if err != nil {
        return err
    }
    count := 0
    for _, entry := range entries {
        if err := ctx.Err(); err != nil {
            return err
        }
        if entry.IsDir() {
            count++
        }
    }
    _, err = fmt.Fprintf(out, "Directories under %s = %d\n", *dir, count)
    return err
}
```

Run `go run . commands report --dir modules`. A fresh API has one module directory, `greeting`. After you [generate a feature](/docs/cli-deployment/generate-a-feature), run the command again. It counts direct child directories, including any that have no registered controller. Pass a missing directory to see the file error propagate to the shell.

## Schedule the same handler

First prove the command works with its real arguments. Use `--` to separate the scheduler's flags from the command's flags.

```bash
forest schedule run --once --command report -- --dir modules
forest schedule run --every 10s --command report -- --dir modules
```

The first invocation calls `RunNow` once and returns the handler's error. The second waits ten seconds for its first run and repeats until you stop it with **Ctrl+C**. Recurring failures are logged and the next tick can run. The default command is `greet` and the default interval is one minute.

The generated `scheduler.go` uses `schedule.WithoutOverlapping()`. If a report takes longer than its interval, that scheduler skips overlapping ticks. Running the same scheduler on two replicas still produces two reports. Use one scheduler replica or [coordinate the task with a lock](/docs/reliability-standalone/locks). During shutdown the command receives a canceled context and the scheduler waits up to five seconds for it to finish.

## Check a worker locally

With `FOREST_REDIS_ADDR` unset, run `forest queue work --once`. The command creates an in-memory greeting job and processes it through a Forest worker. Expect the sample notice and `Hello, Timber!`.

An in-memory queue belongs to one process. In this mode, `queue push` and continuous `queue work` stop with a configuration message. A separate worker cannot read the HTTP server's in-memory jobs.

## Send jobs between processes

For this exercise, use a running local Redis or Dragonfly server and a queue name dedicated to this project. Export the same settings in each terminal. If the server needs a password, set `FOREST_REDIS_PASSWORD` through your environment.

```bash
export FOREST_REDIS_ADDR=127.0.0.1:6379
export FOREST_QUEUE_NAME=ranger-api:jobs
forest queue push --name Aspen
forest queue push --name Pine
forest queue work --once
go run . queue work --once
forest queue work --once
```

On an initially empty queue with one consumer, expect `Hello, Aspen!`, then `Hello, Pine!`, then `No jobs ready`. Each `--once` invocation handles at most one attempt. The shared backend never adds the in-memory demo job.

For a continuous worker, run `forest queue work` in one terminal and `go run . queue push --name Cedar` in the other. The producer confirms enqueueing. The worker prints the greeting. Stop the worker with **Ctrl+C**.

## Extend and verify the worker

The starter's `jobs.go` registers the `greet` job type. Add a matching `worker.Handle` for each new payload type before `worker.Start`. Registering an application command alone does not register a queue handler. Use a separate queue name per application and environment so a worker cannot consume an unrelated service's jobs.

A failed handler can be retried. The starter's Redis queue removes a job when a worker claims it, so a process crash before completion can lose that job. Make side effects safe to repeat and review [PostgreSQL queues](/docs/ai-workflows-mcp/postgres-queues) when you need lease-based recovery.

```bash
go test -count=1 -v -run 'TestConsole|TestWorkerOnce' .
```

The generated tests check flag validation, scheduled execution, the in-memory worker and the number of jobs left after one attempt. They run without a Redis server.
