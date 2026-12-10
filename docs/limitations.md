# Known limitations

Cluvarc v0.3.0 is a public preview.
These are the limits we know of; most have a workaround, given here.
Report anything else as described in the [README](../README.md#reporting-problems).

## Platforms

- Linux (amd64, arm64) and macOS (arm64) are tested.
- Windows (amd64) builds, but its tests have not been run: signal handling and paths in `cluvarc dev` and `cluvarc build` are unverified there.

## Application and modules

- The framework's own modules have fixed IDs, so an App can register only one `database.DB`, one `web.Server`, one `scheduler.Scheduler` and one `queue.Worker`.
  A second database, such as a read replica, or a second server, such as an admin port, needs a module of your own that wraps it.

## Web

- Query, header and form parameters bind to single values only, not to slices or pointers. They take strings, bools, numbers, `time.Duration` and types with an `UnmarshalText` method; `time.Time` takes RFC 3339 only.
  A custom type with `UnmarshalText` covers other formats, such as a date without a time, or tells an absent parameter from a zero one.
- A form's files stay in `r.MultipartForm` while the handler runs: up to 1 MiB of them in memory and the rest in temporary files, which the router deletes when the handler returns. To stream an upload instead, such as straight to storage, read `r.MultipartReader()` in a native handler.
- `Bind` and typed handlers replace bytes that are not UTF-8 in the forms' file names with U+FFFD, since JSON and most databases take UTF-8 only. A handler that calls `r.FormFile` without binding a form gets the names as the client sent them.
- JSON member names must match the field's name or `json` tag exactly, as in `encoding/json/v2`: `{"Name":"Ada"}` does not fill a field tagged `json:"name"`.
- Middleware sees the error a handler returns, but not the status code the error becomes.
- To close the connection after an error in a response that has started, the router panics with `http.ErrAbortHandler`, which net/http's server recovers.
  A test that calls the handler with `httptest.NewRecorder` has no server, so the panic reaches the test and the package's later tests do not run; test such handlers through `httptest.NewServer`.
- A body limit is set for a router, a group or a typed route, not for one native route: give a native route a group of its own to raise its limit. `http.MaxBytesReader` in a handler can only lower it.
- `Fallback` goes by the path alone: reloading a client route whose last element has a dot, such as `/app/users/ada.lovelace`, gets 404.
- `Static` sends no `ETag`, and files from an `fs.FS` without modification times, such as `embed.FS`, get no `Last-Modified` either, so browsers download them again whenever `Cache-Control` makes them check.
- The request ID does not follow work the request starts, such as a queued job; put `web.RequestID(ctx)` in the job's payload to log it there.
- `RateLimit` counts in the process: counts reset on restart and each instance counts on its own.
  With `ClientIP` as the key, guesses spread over many addresses against one account are not stopped, so add `auth.Throttle`; behind a reverse proxy, set `TrustedProxies`, or every client shares the proxy's count.
- `TrustedProxies` reads `X-Forwarded-For` only, not the `Forwarded` header of RFC 7239, and keeps no other forwarded details, such as the original scheme.
- `CORS` applies to every route and takes exact origins, with no wildcard. An API that every site may read needs a wrapper of its own around the router's handler, which also sees preflight requests no route matches.
- No HSTS or Content-Security-Policy header is set by default; add them in a middleware when you serve HTML over HTTPS.
  Add that middleware with `Use` on the router itself: a group's middleware does not run for paths no route matches, while the router's also runs for 404, 405 and rejected cross-origin requests.

## Database

- `Table` supports a primary key of one column, and has no joins or aggregates other than `Count`; `Upsert` also takes the columns of another unique key, such as a composite primary key.
  Write other queries with `DB`'s `ExecContext` and `QueryContext` and parameters, which take part in a transaction too.
- A column tagged `default` gets the database default only when its field is zero, so a zero value such as `false` cannot be inserted into it; use a pointer field when the zero value matters.
- On MySQL, `Upsert` updates the row on a duplicate of any unique key, not only of the keys it is given.
- `Update` sets values, or adds to them with `Add`; other expressions, such as `now()`, and expressions in `Where` methods, such as `price * qty > ?`, need SQL.
- `LIKE` and `ILike` patterns are not escaped, so a `%` or `_` in user input matches any text.
- `ForUpdate` does nothing on SQLite, which has no row locks; see `_txlock` below.
- Embedded structs are mapped only when embedded by value; `db` fields of an embedded pointer are ignored.
- Quoted identifiers keep their case, so names must match the schema exactly. Lower case everywhere avoids differences between PostgreSQL and the others.
- Text comparison follows the column collation: MySQL ignores case for `=` and `LIKE` by default, PostgreSQL does not, and SQLite's `LIKE` ignores ASCII case only. `IEq` and `ILike` ignore case on all three, but SQLite folds ASCII letters only.
- SQLite transactions are `DEFERRED` unless the DSN sets `_txlock=immediate`, as the project template does: a deferred one that reads and then writes while another connection writes fails at once with `SQLITE_BUSY`.
- `IsUniqueViolation`, `IsForeignKeyViolation`, `IsRetryable` and `ConstraintName` recognize the errors of pgx, modernc.org/sqlite and go-sql-driver/mysql only.
- `ConstraintName` returns "" on SQLite, whose errors list only the columns; on MySQL the primary key is always `PRIMARY`.
- PostgreSQL returns times in the process's time zone, `time.Local`, while MySQL and SQLite return them in UTC. The instant is the same, but JSON shows the local offset, such as `+08:00`, on one and `Z` on the others; call `.UTC()` on times before writing them, or run the app with `TZ=UTC`.
- SQLite has no time type:
  - Declare time columns `DATETIME`, `TIMESTAMP` or `DATE`. modernc.org/sqlite turns only those back into `time.Time`, and every read of a `TEXT` column fails.
  - It stores a `time.Time` as text, in Go's format unless the DSN sets `_time_format=sqlite`, as the project template does. SQLite's date functions read that format and the one of `DEFAULT CURRENT_TIMESTAMP`, but not Go's.
  - `DB` passes times to SQLite in UTC, so that the text compares in time order. A `DEFAULT CURRENT_TIMESTAMP` value has no offset, though: it sorts before the same time written from Go and never equals it.
- A transaction lives in the ctx that `Transaction` passes to its function: only `DB`'s `ExecContext`, `QueryContext` and `QueryRowContext`, and so tables and queries, take part in it.
  The embedded `*sql.DB` never does, and neither does a goroutine that outlives the function.
  The transaction has one connection: goroutines that share its ctx wait for each other, and their nested transactions would interleave, so use it from one goroutine at a time.
- A failed MySQL migration may be partly applied, because MySQL commits schema changes at once; the error says so, and the database needs fixing by hand.
- A migration file may hold several statements; with MySQL that needs `multiStatements=true` in the DSN.

## Queue, scheduler, cache and logging

- The queue runs jobs at least once: if deleting a finished job fails, it runs again after its reservation expires. Make jobs safe to repeat.
- With SQLite, workers taking jobs at the same time, including the slots of one worker with `Concurrency` above 1, wait for the database lock.
  Keep `_pragma=busy_timeout(5000)` in the DSN, as the project template does: without it they fail at once with `database is locked`, a worker can fail to start, and job outcomes can be lost until their reservation expires.
  Use PostgreSQL or MySQL for more than one worker process.
- Without `scheduler.Shared`, every process that runs the scheduler runs every task. With it, a process that stops mid-run holds the task until its one-minute lease runs out, and a process that cannot reach the database to renew the lease may have another start the task while it still runs.
- In a time zone with daylight saving, the scheduler follows the wall clock: a time skipped when clocks spring forward does not run that day, and a time repeated when clocks fall back runs twice.
- `cache.Remember` merges concurrent misses within one process only; processes sharing a store each load the value.
  A load that started before the data changed can cache the old value after the app deleted the key, and callers that ask after the delete while that load runs get the old value too, so give data that changes a short ttl.
- Fields added with `logging.With` go into the group of a later `WithGroup`.
  Redaction matches field names only; secrets inside struct fields, map values or error text are not redacted.
- The router logs a failed request's path: at ERROR for 5xx and for errors after the response started, unless the client went away, and at DEBUG for 4xx. A secret in the path, such as a share token, ends up in the log; `logging.Redact("path")` hides it, along with every other field whose name contains "path", such as `file_path`, while `pattern` still names the route.

## Authentication

- `auth.Throttle` counts sign-in attempts per account, so anyone who knows an account's email can keep its owner out by guessing wrong until the window ends.
- Sessions record the user agent at sign-in but not the IP address, and a remembered session does not tell how long ago its user entered the password; ask for it again before changes such as a new email address.
- If a handler returns an error after `Sessions.Login`, the new session cookie is not sent and the previous session has already ended, so the user is signed out.
- A flash is one message of at most 1024 bytes; to show a kind, such as an error or a notice, put it in the message.
- `auth.User` carries the ID and roles only; other details, such as a name for the page header, are for the app to load.
- `cluvarc_sessions` and `cluvarc_tokens` keep the user ID as text of up to 255 characters, so any kind of key fits. On PostgreSQL, comparing it with a `uuid` or integer key fails with `operator does not exist`; cast the app's key, such as `user_id = users.id::text`, which keeps the index on `user_id` usable.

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
