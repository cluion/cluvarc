# Cluvarc

Cluvarc is a modular application framework for Go.
An application is a set of modules with explicit wiring: you can read in one file what runs, in what order, and what each module depends on.
It builds on the standard library (`net/http`, `database/sql`, `log/slog`) and stays out of the way of plain Go code.

**Status: v0.2.0 public preview.** The API may still change before v1.0.0; changes are listed in the [changelog](CHANGELOG.md).

## Requirements

- Go 1.27 or later.
- Linux (amd64, arm64) or macOS (arm64). Windows (amd64) builds but is not yet tested; see [known limitations](docs/limitations.md).
- PostgreSQL, MySQL or SQLite. The drivers the project template uses are pure Go, so binaries need no C libraries.

## Start a project

```sh
go install github.com/cluion/cluvarc/cmd/cluvarc@latest
cluvarc new shop --module example.com/shop
cd shop
cluvarc migrate up
cluvarc dev
```

`cluvarc dev` serves on `127.0.0.1:8080`, and rebuilds and restarts the app when files change.
[Getting started](docs/getting-started.md) goes from here to a release running on a server.

## What it looks like

A module is a Go package with an ID, its routes and its migrations:

```go
var notes = database.MustTable[Note]("notes")

type newNote struct {
	Text string `json:"text"`
}

func (in newNote) Validate() error {
	return validation.Check(validation.Field("text", in.Text, validation.Required, validation.MaxLen(1000)))
}

func (m *Module) Routes(r *web.Router) {
	web.Get(r, "/notes", m.listNotes)
	web.Post(r, "/notes", m.createNote, web.Status(http.StatusCreated))
}

func (m *Module) createNote(ctx context.Context, in newNote) (Note, error) {
	n := Note{Text: in.Text}
	err := notes.Insert(ctx, m.db, &n)
	return n, err
}
```

A typed handler gets its input bound from the path, query, headers and JSON body, and validated, before it runs; invalid input gets a 400, 415 or 422 problem response without reaching it.
The bootstrap creates every module with its dependencies and registers them in start order:

```go
a := cluvarc.New(cluvarc.ShutdownTimeout(cfg.ShutdownTimeout))
if err := a.Register(db, home, billing, server); err != nil {
	return nil, err
}
```

## What is included

| Package | What it does |
| --- | --- |
| `cluvarc` | Application lifecycle: modules start in registration order and stop in reverse, with a shutdown timeout. |
| `config` | Typed configuration from environment variables and `.env`, with secrets that never print. |
| `web` | Router with groups and middleware, native and typed handlers, RFC 9457 error responses, static files, the HTTP server, security headers, CSRF protection, body limits and rate limiting. |
| `validation` | Composable rules that return field errors. |
| `database` | Connections and transactions for PostgreSQL, MySQL and SQLite, typed tables and a parameterized query builder. |
| `database/migration` | Per-module SQL migrations with checksums, status and rollback. |
| `events` | Typed events with listeners registered in the bootstrap. |
| `queue` | Jobs stored in the database, a worker with retries and backoff, failed job listing and retry. |
| `scheduler` | Cron, daily and fixed-interval schedules. |
| `cache`, `storage` | An in-memory cache and a local file store confined to one directory. |
| `auth`, `password` | Database sessions, API tokens, typed authorization policies, and Argon2id password hashing. |
| `logging` | `log/slog` loggers with request IDs and redaction of sensitive fields. |
| `cli` | The app's own commands, such as `serve`, `migrate` and `route list`, for development and production alike. |

The `cluvarc` tool creates projects and module files, checks module boundaries, rebuilds the app while you work, and builds releases.
See the [command reference](docs/cli.md).

## Rules the framework keeps

- No global service locator, no registration in `init`, no dependency injection by reflection: dependencies are passed to constructors.
- Every failure is an `error`; nothing is ignored silently, and responses never show internal causes.
- Modules use each other only through contract packages, and `cluvarc module check` enforces it.
- Speed claims are measured: see the [benchmarks](docs/benchmarks.md).

## Documentation

- [Getting started](docs/getting-started.md)
- [Background work](docs/background.md): the queue, the scheduler and events
- [Command reference](docs/cli.md)
- [Known limitations](docs/limitations.md)
- [Benchmarks](docs/benchmarks.md)
- API reference: `go doc` or [pkg.go.dev](https://pkg.go.dev/github.com/cluion/cluvarc)
- Examples: [`examples/api`](examples/api) is an API with accounts, sessions and signed-in devices, tokens, policies, events, a queue and a scheduler; [`examples/modular`](examples/modular) shows module contracts.

## Reporting problems

- Bugs and questions: open an [issue on GitHub](https://github.com/cluion/cluvarc/issues) with the Cluvarc and Go versions, the platform, and the smallest code that shows the problem.
- Security vulnerabilities: do not open an issue; follow [SECURITY.md](SECURITY.md).

## License

Apache License 2.0; see [LICENSE](LICENSE).
