# Changelog

All notable changes are listed here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/); before v1.0.0, a minor version may break the API.

## [0.3.0] - 2026-12-10

### Added

- `Scheduler.RunNow` runs a task once, now, and `cli.Schedule`, now named `schedule`, adds `schedule now <task>`, which does it from the command line; `schedule list` works as before. With `Shared`, it fails while another process runs the task, and the other processes skip the task's times while it runs.
- `Sessions.SetDurations` changes the idle timeout, lifetime and remember duration while the app runs. Sessions without `Remember` follow the new values from their next request, so a shorter one signs out the users already past it; remembered sessions keep their end.

### Changed

- The module path is now `github.com/cluion/cluvarc`, where the code is published, since `go.cluion.com/cluvarc` could not be downloaded. Replace the old path in imports, `go.mod` and `go install` commands.

## [0.2.0] - 2026-12-10

Run the migrations after upgrading: sessions now read and write `cluvarc_sessions.user_agent`, so until it exists, signing in and every request with a session cookie fail with 500.

### Added

- Session management: `Sessions.List` gives each session's user agent and end, `Sessions.Revoke` signs one device out, `Sessions.RevokeOthers` keeps only the request's session, and `auth.SessionID` names the request's own. Sessions record the User-Agent header at sign-in; run the migrations, which add `cluvarc_sessions.user_agent`.
- `cli.Exit` returns the code of an error with an `ExitCode() int` method, from 1 to 255, instead of 1.
- Typed handlers and `web.Bind` read JSON body fields from an embedded struct next to path, query or header fields, so `POST /notes` and `PUT /notes/{id}` can share one struct; mistakes in those fields' JSON, such as an embedded type with its own `UnmarshalJSON`, fail at registration.
- `examples/api` lists the user's signed-in devices and signs them out, one or all but the current one.

### Changed

- `validation.Required` also rejects a string that is only spaces, such as `"   "`.
- `cli.App` no longer adds "until interrupted" to its help text; write how the process ends in the text.
- `cli.Run` without arguments lists the commands when there is no `serve` command, instead of failing with `unknown command "serve"`.

## [0.1.0] - 2026-12-07

The first public preview.

### Added

- Application lifecycle: modules start in registration order and stop in reverse, with a shutdown timeout and signal handling.
- Typed configuration from environment variables and `.env`, with secret values that never print.
- Web: a router with groups, whose prefix a module can read to build its own URLs, and middleware, native and typed handlers, RFC 9457 problem responses with headers an error sets, such as `Retry-After`, static files with a fallback page for apps that route on the client and a choice of `Cache-Control`, and an HTTP server with timeouts.
- Typed handlers bind the path, query, headers, form fields and JSON body, validate the input and answer 400, 413, 415 or 422 before the handler runs; `web.Bind` gives native handlers the same binding, and an output can set response headers.
- `web.RenderErrors` renders every error response, such as HTML error pages, including 404, 405 and rejected cross-origin requests, which pass the router's middleware first.
- Security defaults: security headers, cross-origin request rejection for state-changing methods, CORS for listed origins, body limits for the router, a group or a typed route, and an in-process rate limiter; `TrustedProxies` gives handlers and the rate limiter the client's address behind a reverse proxy.
- Validation rules that compose and return field errors.
- Database: connections for PostgreSQL, MySQL and SQLite, transactions carried in the context with savepoints for nesting, a choice of isolation level and `AfterCommit` for work that waits for the commit, typed tables with database defaults and upserts, a parameterized query builder with row locks, increments and case-insensitive matching, checks for unique and foreign key violations that can name the constraint, transactions that retry after a deadlock, and `databasetest`, which gives each test an empty database of its own.
- Per-module SQL migrations with checksums, status and rollback.
- Typed events; a database-backed queue with retries, backoff, job details in the handler's context (`WithJob` sets them in tests), `Drain` and `Pending` for tests, and commands to inspect, count, retry and delete jobs; and a scheduler with cron, daily and fixed-interval schedules, whose replicas can share the tasks through the database so each time runs once, and `Next` to check a schedule in tests.
- An in-memory cache with `Remember`, which merges concurrent misses of a key, and a local file store confined to one directory, whose files `http.ServeContent` can send with range and conditional requests.
- Authentication: database sessions with flash messages and "remember me", API tokens, roles kept with each session and token, typed authorization policies, a redirect to the sign-in page that returns to the page afterwards, Argon2id password hashing and a per-account limit on sign-in attempts shared through the database.
- `log/slog` loggers with request IDs, which handlers can read and a trusted proxy can supply, and redaction of sensitive fields.
- App commands: `serve`, `migrate`, `route list`, and `queue` and `schedule` commands an app can add, such as `schedule list` with each task's next run.
- The `cluvarc` tool: `new`, `make`, whose controllers and middleware are methods of the module, `dev`, `test`, `build`, `module list`, `check` and `graph` to enforce module boundaries, and the app's commands, its own included, forwarded to the app.
- Examples: an API with accounts, sessions, tokens, policies, events, a queue and a scheduler, and a modular app with module contracts.
- Documentation: getting started, background work, the command reference, known limitations and benchmarks.

[0.3.0]: https://github.com/cluion/cluvarc/releases/tag/v0.3.0
[0.2.0]: https://github.com/cluion/cluvarc/releases/tag/v0.2.0
[0.1.0]: https://github.com/cluion/cluvarc/releases/tag/v0.1.0
