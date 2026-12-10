# Background work

Cluvarc runs work outside requests in three ways:

- the queue, for jobs stored in the database and retried when they fail;
- the scheduler, for tasks that run at set times;
- events, for listeners that react in the same goroutine to something another module did.

[`examples/api`](../examples/api) uses all three; this page shows how they fit together.

## Jobs

Declare a job once, at package level, with the type of its payload:

```go
// SendWelcome mails a new user; its payload is stored as JSON.
var SendWelcome = queue.MustJob[Welcome]("user.send_welcome", queue.MaxAttempts(5), queue.Timeout(30*time.Second))

type Welcome struct {
	UserID int64 `json:"user_id"`
}
```

The name is stored with every job, so keep it stable.
By default, a job runs at most 3 times. The first retry waits 10 seconds, and each later retry waits twice as long, up to an hour. One attempt may run for 1 minute.

Dispatch a job with the database it is stored in:

```go
err := db.Transaction(ctx, func(ctx context.Context) error {
	if err := users.Insert(ctx, db, &u); err != nil {
		return err
	}
	return SendWelcome.Dispatch(ctx, db, Welcome{UserID: u.ID})
})
```

Inside a transaction, the job is stored only if the transaction commits.
`queue.Delay(d)` makes the job wait before it runs.

Delivery is at least once.
A job can run again after a crash, or when its outcome cannot be recorded.
Make handlers safe to repeat.

## Running jobs

A worker runs the jobs it has handlers for.
Its table comes from `queue.Migrations`, which goes first in the migrator:

```go
worker := queue.NewWorker(db, log, queue.Concurrency(4))
queue.Handle(worker, user.SendWelcome, users.SendWelcome)

migrator, err := migration.New(db, queue.Migrations(db.Dialect()), users.Migrations())
```

Register the worker in the App after the database, so it stops before the database does.
To run the worker in a process of its own, give it an App and a command:

```go
workerApp := cluvarc.New(opts...)
if err := workerApp.Register(db, worker); err != nil {
	return nil, err
}
commands = append(commands, cli.App("queue work", "run queued jobs only until interrupted", workerApp), cli.Queue(db))
```

When no job is ready, the worker looks again after its poll interval, 1 second by default; `queue.PollInterval` changes it.

### Inside a handler

A handler gets the payload and a context:

```go
func (m *Module) SendWelcome(ctx context.Context, w Welcome) error {
	job, _ := queue.JobFrom(ctx) // ID, name, attempt and maximum attempts
	m.log.InfoContext(ctx, "sending welcome mail", "user_id", w.UserID)
	...
}
```

Records logged with `ctx` carry `job`, `job_id` and `attempt`.
When the timeout passes, `ctx` is canceled, and the error the handler returns is recorded as `job timed out after ...`.
The handler must then return: 1 minute later its reservation ends, and another worker may run the job again while it still runs. Its own worker does not, and logs a warning when the handler returns.

A test can call a handler without a worker, with a `ctx` from `queue.WithJob`:

```go
ctx := queue.WithJob(t.Context(), queue.RunningJob{ID: 1, Name: "users.welcome", Attempt: 3, MaxAttempts: 3})
err := m.SendWelcome(ctx, Welcome{UserID: 1})
```

A handler's result decides what happens next:

| Result | What happens |
| --- | --- |
| `nil` | The job is deleted. |
| An error | The job is retried after the backoff, or marked failed after its last attempt. |
| An error wrapped with `queue.Permanent` | The job is marked failed now. |
| A panic | Like an error; the stack trace is kept with the job. |

A payload that no longer decodes, such as after a field changed type, fails at once.
A renamed or removed field decodes as its zero value without an error, so change payloads by adding fields.

### Shutdown

On SIGINT or SIGTERM, the worker takes no new jobs and cancels the context of those running.

- A job that stops with an error before `SHUTDOWN_TIMEOUT` goes back to pending without using an attempt; one that finishes is deleted as usual.
- A job still running after `SHUTDOWN_TIMEOUT` keeps its reservation until its timeout plus 1 minute has passed. Then another worker takes it over, which uses an attempt.
- If that takeover would exceed the job's attempts, the job fails with "worker stopped before the job finished". A `MaxAttempts(1)` job therefore fails on any crash.

### Looking at the queue

| Command | What it does |
| --- | --- |
| `queue list [n]` | The next pending and running jobs. |
| `queue stats` | How many jobs of each name are pending, running and failed, and how long the oldest ready one has waited. |
| `queue failed [n]` | The last failed jobs, with the first line of each error. |
| `queue show <id>` | One job with its payload and full error. |
| `queue retry <id>` | Runs a failed job again with fresh attempts. |
| `queue forget <id>` | Deletes a failed or pending job. |
| `queue flush` | Deletes every failed job. |

A job that stays pending long after it became available may have a name no worker handles, such as after a job was renamed; `queue stats` shows it as a long wait, and `queue forget <id>` deletes it.
The same functions exist in Go: `queue.Queued`, `queue.Stats`, `queue.Failed`, `queue.Get`, `queue.Retry`, `queue.Forget` and `queue.Flush`.

## Scheduled tasks

```go
tasks := scheduler.New(log, scheduler.In(taipei))
tasks.Cron("report.hourly", "0 * * * *", reports.Hourly)
tasks.Daily("auth.prune_sessions", "03:00", sessions.Prune)
tasks.Every("cache.refresh", 5*time.Minute, cache.Refresh)
```

Register the scheduler in the App as you register the worker; `cli.App("schedule run", ...)` runs it alone, and `cli.Schedule(tasks)` adds `schedule list`, which shows each task's next run in the scheduler's time zone, and `schedule now <task>`, which runs a task once, now, such as to catch up on a run that failed.
`schedule now` runs the task in the command's own process without starting the App, so the task can use only what works without `Start`, such as the database; `tasks.RunNow(ctx, name)` does the same in Go.

Every process that runs the scheduler runs every task. When several replicas run it, `scheduler.Shared` lets them share the tasks through the database, so each time runs in one of them:

```go
tasks := scheduler.New(log, scheduler.In(taipei), scheduler.Shared(db))
migrator, err := migration.New(db, scheduler.Migrations(db.Dialect()), queue.Migrations(db.Dialect()), users.Migrations())
```

- The replicas need the same tasks, schedules and time zone, and clocks kept in sync, such as by NTP.
- While a run is going in one replica, the others skip the task's times, as one process does.
- A run holds a one-minute lease, renewed while the task runs. If its process stops mid-run, another replica takes the task at its first time after the lease runs out; the times in between are skipped.
- `schedule now` takes the lease too: it fails while another process runs the task, and the replicas skip the task's times while it runs. Without `Shared`, the replicas do not know about it and may start the task meanwhile.

The scheduler works as follows:

- Cron and daily times use UTC unless `scheduler.In` sets a time zone.
- Cron expressions have five fields: minute, hour, day of month, month and day of week.
  - A field holds numbers, `*`, ranges such as `1-5`, lists such as `1,15` and steps such as `*/10`. Names such as `MON` and shorthands such as `@daily` are not supported.
  - In the day of week, both 0 and 7 mean Sunday.
  - When both day fields are restricted, a day that matches either one runs, as in Vixie cron.
- `Every` runs at the multiples of its interval, so `time.Hour` runs on the hour, UTC; restarts do not move the times.
- A run that would start while the task's previous run is still going is skipped with a warning.
- Records logged with the task's `ctx` carry `task`.
- On shutdown, running tasks see their context canceled; that is logged at info level, not as a failure.

## Events

Events tell other modules that something happened, without a dependency on them:

```go
bus := events.NewBus()
events.Listen(bus, home.UserCreated) // func(ctx context.Context, e usercontract.Created) error
...
err := events.Publish(ctx, bus, usercontract.Created{UserID: u.ID})
```

`Publish` runs the listeners one after another, in the caller's goroutine and with the caller's `ctx`, and returns their errors joined.
A listener that fails or panics does not stop the others; a panic's error carries its stack trace.

Where to publish:

- Inside a transaction, listeners that write through the same `database.DB` take part in it and are undone with it.
- Listeners that act outside the database, such as by sending mail, are not undone. When listeners do that, publish in `db.AfterCommit`, which waits until the outermost transaction commits and drops the call if it rolls back, or have the listener dispatch a job, which commits with the transaction.
- On PostgreSQL, a statement that fails ends the whole transaction. After one listener's write fails, such as on a unique key, the other listeners' writes fail and so does the commit, even if the publisher only logs the error. A listener whose write may fail runs it in `db.Transaction`, which inside a transaction is a savepoint, so a failure undoes only its own work.
- Once the data is committed, log the error from `Publish` instead of returning it. Returned from a job handler, it would run the job, and repeat its work, again.

```go
err := db.Transaction(ctx, func(ctx context.Context) error {
	if err := users.Insert(ctx, db, &u); err != nil {
		return err
	}
	db.AfterCommit(ctx, func(ctx context.Context) {
		if err := events.Publish(ctx, bus, usercontract.Created{UserID: u.ID}); err != nil {
			log.ErrorContext(ctx, "listeners of Created failed", "user_id", u.ID, "error", err)
		}
	})
	return nil
})
```

## Testing

A worker's `Drain` runs its jobs in the test's goroutine until none is due, and returns the errors of the attempts that failed:

```go
if err := worker.Drain(ctx, 0); err != nil {
	t.Fatal(err)
}
got, err := user.SendWelcome.Pending(ctx, db) // the []Welcome payloads still waiting
```

- `Drain(ctx, 0)` runs the jobs that are ready, and those their handlers dispatch. A job dispatched with `queue.Delay`, or one waiting for a retry, waits.
- `Drain(ctx, d)` also runs the jobs that become ready within `d`, so `Drain(ctx, time.Hour)` runs an hour of delays and retries at once.
- Drain a worker whose App is not running, or the running worker may take the jobs instead.
- `Pending` returns the payloads of a job that have not run yet or wait for a retry, oldest first, to check what a request dispatched.

A scheduler's `Next` tells when a task runs next, so a test checks a schedule without waiting for it:

```go
next, ok := tasks.Next("auth.prune_sessions", time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)) // 2026-12-07 03:00 UTC
```

## SQLite

Keep `_pragma=busy_timeout(5000)` in the DSN, as the project template does, so workers wait for the database lock instead of failing.
With SQLite, run one worker process; PostgreSQL and MySQL take several.
