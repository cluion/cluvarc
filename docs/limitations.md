# Known limitations

Cluvarc v0.1.0 is a public preview.
These are the limits we know of; most have a workaround, given here.
Report anything else as described in the [README](../README.md#reporting-problems).

## Platforms

- Linux (amd64, arm64) and macOS (arm64) are tested.
- Windows (amd64) builds, but its tests have not been run: signal handling and paths in `cluvarc dev` and `cluvarc build` are unverified there.

## Application and modules

- The framework's own modules have fixed IDs, so an App can register only one `database.DB`, one `web.Server`, one `scheduler.Scheduler` and one `queue.Worker`.
  A second database, such as a read replica, or a second server, such as an admin port, needs a module of your own that wraps it.

## Web

- Query and header parameters bind to single values only, not to slices or pointers.
- Middleware sees the error a handler returns, but not the status code the error becomes.
- Native routes share the router's body limit. For a different limit on one native route, wrap the body with `http.MaxBytesReader` in the handler; typed routes have `RouteBodyLimit`.
- `Static` serves files only. A single-page app that routes on the client needs hash routing, or a route of its own that returns `index.html`.
- An `X-Request-Id` sent by the client or a proxy is not used, and handlers cannot read the request ID except through log records written with the request's context.
- `RateLimit` counts in the process: counts reset on restart and each instance counts on its own.
  With `ClientIP` as the key, guesses spread over many addresses against one account are not stopped; behind a reverse proxy, use a key function that reads the client address the proxy sets.
- No HSTS or Content-Security-Policy header is set by default; add them in a middleware when you serve HTML over HTTPS.

## Database

- `Table` supports one primary key, and has no joins, upserts, `FOR UPDATE` or aggregates other than `Count`.
  Write such queries with the embedded `*sql.DB` and parameters.
- Embedded structs are mapped only when embedded by value; `db` fields of an embedded pointer are ignored.
- Quoted identifiers keep their case, so names must match the schema exactly. Lower case everywhere avoids differences between PostgreSQL and the others.
- Text comparison follows the column collation: MySQL ignores case for `=` and `LIKE` by default, PostgreSQL does not, and SQLite's `LIKE` ignores ASCII case only.
- SQLite transactions are `DEFERRED`: one that reads and then writes while another connection writes fails at once with `SQLITE_BUSY`.
- A unique key violation is returned as the driver's error; there is no common error type for it yet.
- A failed MySQL migration may be partly applied, because MySQL commits schema changes at once; the error says so, and the database needs fixing by hand.
- A migration file may hold several statements; with MySQL that needs `multiStatements=true` in the DSN.

## Queue, scheduler, cache and logging

- The queue runs jobs at least once: if deleting a finished job fails, it runs again after its reservation expires. Make jobs safe to repeat.
- With SQLite, several workers taking jobs at the same time may get `database is locked`; the error is logged and the worker retries on its next poll. Use PostgreSQL or MySQL for more than one worker.
- In a time zone with daylight saving, the scheduler follows the wall clock: a time skipped when clocks spring forward does not run that day, and a time repeated when clocks fall back runs twice.
- `cache.Remember` does not merge concurrent misses, so the load function may run more than once for the same key.
- Fields added with `logging.With` go into the group of a later `WithGroup`.
  Redaction matches field names only; secrets inside struct fields, map values or error text are not redacted.

## Authentication

- There is no account lockout, and no long-lived "remember me" session; sessions do not record the IP address or user agent.
- If a handler returns an error after `Sessions.Login`, the new session cookie is not sent and the previous session has already ended, so the user is signed out.

## Command-line tool

- There is no JSON output.
- `cluvarc dev` polls the project every 500 ms, so very large projects cost more to watch.
  Requests fail for the moment between stopping the old process and starting the new one, and browsers are not reloaded; a frontend dev server such as Vite does that for frontend files.
- `--app` belongs to the tool, so an app cannot receive a flag of that name through `cluvarc` commands.
- `queue` and `schedule` commands exist only when the app adds them; a new project has `serve`, `migrate` and `route list`.
- `make model` names the table by adding "s"; fix irregular plurals by hand.
- `make` does not check that the names it generates are free in the module, such as `make model New` next to `func New`; the compiler reports the clash.
- If writing fails part way, files already written stay. If `go mod tidy` fails after `new`, the project stays; fix the cause and run `go mod tidy` in it.
- `cluvarc test --module` does not check the name, so `--module ../x` tests packages outside `modules/`.
- An app's `help` loads the configuration first, so with PostgreSQL or MySQL `./app help` fails until `DATABASE_URL` is set.
