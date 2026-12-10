# Command reference

`cluvarc` is the development tool. The app's own binary offers the commands that also run in production, such as `migrate`.
`cluvarc help` and `./app help` list them.

## Exit codes

| Code | Meaning |
| --- | --- |
| 0 | Success. |
| 1 | The command failed; the reason is on stderr. |
| 2 | The command line is wrong: an unknown command, a missing argument or a bad flag. The usage of the command follows the message. |

Commands that run another program, such as `cluvarc test` or `cluvarc migrate`, exit with that program's code.
When the App that an app's `serve`, `queue work` or `schedule run` runs fails, the error is logged next to the App's other records. Other errors, such as from `migrate`, a command of your own or loading the configuration, are printed as `app: <error>`.

Flags may come before or after the other arguments, as `--flag value`, `--flag=value` or with a single dash.
`--help` or `-h` after `new`, `make`, `dev` or `build` prints the command's usage and exits with 0.

## Project commands

### `cluvarc new <dir> [--module path] [--db sqlite|postgres|mysql] [--framework dir]`

Creates a project in `dir`, which must not exist or must be empty, then runs `go mod tidy` there.

- `--module` is the Go module path; the directory name by default.
- `--db` picks the database; SQLite by default.
- `--framework` uses a local Cluvarc checkout through a `replace` directive instead of the published module.

### `cluvarc make <kind> <name> [--module name]`

Creates files in the project in the current directory, which must hold `go.mod`. It never overwrites a file: if any file it would write exists, it writes none.

| Kind | Creates | Notes |
| --- | --- | --- |
| `module` | `modules/<name>/module.go` | Takes no `--module`. |
| `migration` | `modules/<module>/migrations/<UTC time>_<name>.up.sql` and `.down.sql` | Also `migrations.go` when it is the module's first migration. A module with SQL for each database, in `migrations/postgres` and `migrations/mysql` with `Dir: "migrations/" + d.Name()` as `auth.Migrations` does, moves the files there: the Source reads its directory only, and `migrate status` does not list files elsewhere. |
| `controller` | `modules/<module>/<name>_controller.go` | A routes function and one handler. |
| `service` | `modules/<module>/<name>_service.go` | A struct holding the database. |
| `model` | `modules/<module>/<name>.go` | A row struct and its table, named the model plus "s". |
| `middleware` | `modules/<module>/<name>_middleware.go` | A middleware method of the module, which can use the module's dependencies. |

Names may use letters, digits, underscores and hyphens, starting with a letter: `Invoice`, `invoice_item` and `InvoiceItem` all work.
A module may not be named after a Go keyword or `main`, `init`, `internal`, `vendor` or `testdata`.
A model's name may not make a file that `go build` skips, such as `user_test.go` or `user_linux.go`.
A trailing `Controller`, `Service` or `Middleware` is dropped, so `make controller InvoiceController` writes `invoice_controller.go`.
Every file is in the module's package, next to `module.go`.

`make` does not edit existing code. After `make module` and a module's first `make migration`, it prints the lines to add to `bootstrap/app.go`.

## Run commands

### `cluvarc dev [--app ./cmd/app] [-- app arguments]`

Builds and runs the app, then rebuilds and restarts it when files change. Ctrl-C stops both.
The app runs `serve` unless other arguments follow `--`. See [Getting started](getting-started.md#while-you-work) for what is watched.

### `cluvarc test [--module name] [go test flags] [packages]`

Runs `go test ./...`, or `go test ./modules/<name>/...` with `--module`. Other arguments are passed to `go test`; a package path that starts with `./` or `../` replaces `./...`.

### `cluvarc build [--app ./cmd/app] [--os os] [--arch arch] [--out release]`

Builds the app with `-trimpath` into `<out>/<name of the app directory>`, with `.exe` for Windows, and copies `public/` to `<out>/public` if it exists.
The copy replaces the previous one, so files deleted from `public/` do not stay in the release.
When there is a `public/`, `--out` may not be the project root or a directory inside `public/`.

## Module commands

### `cluvarc module list [packages]`

Lists the modules under `modules/`, with their import paths.

### `cluvarc module check [packages]`

Checks the import rules and prints each violation as `<package> imports <package>: <rule>`.

- A module may import another module only through its contract package, `modules/<name>/<name>contract`.
- A contract package may not import module implementations.
- Outside `modules/`, only `bootstrap` and `cmd` may import modules.

Test files are checked too. Run it in CI next to `go vet`.

### `cluvarc module graph [packages]`

Prints one `<module> -> <module>` line for each module that imports another.

## App commands

`migrate`, `route list` and the `queue` and `schedule` commands belong to the app, as do the commands you add to it.
`cluvarc` builds the app's main package, `./cmd/app` or the one `--app` names, and runs it with the same arguments.
Any command that `cluvarc` does not know goes to the app when that package's directory exists, so `cluvarc user add` runs the app's `user add`; `go run ./cmd/app help` lists the app's commands.
The binary offers the same commands on a server: `./app migrate up` there is `cluvarc migrate up` during development.

| Command | What it does |
| --- | --- |
| `serve` | Runs the app until SIGINT or SIGTERM; the default when no command is given. |
| `migrate up [module]` | Applies pending migrations, of every module or one. |
| `migrate status` | Lists every migration and its state: `applied`, `pending`, `modified` (the up file changed after it was applied), `missing` (applied, but its file is gone) or `out-of-order` (pending, but older than an applied migration of its module). It exits with 0 whatever the states; `up` and `rollback` refuse to run, and exit with 1, while any is `modified`, `missing` or `out-of-order`. |
| `migrate rollback <module> [n]` | Rolls back the module's last `n` migrations, 1 by default. Modules roll back in the reverse of the order given to `migration.New`, so every module after this one must have no applied migrations left, whether or not it depends on this one. |
| `route list` | Lists the routes, sorted by path, or fails with the route errors. A path that ends in `{$}` matches only itself, not the paths below it: `/{$}` is the home page alone. |
| `queue work` | Runs only the queue worker. |
| `queue list [n]` | Lists the next `n` pending and running jobs, 20 by default. |
| `queue stats` | Counts the jobs of each name by status, with how long the oldest ready job has waited. A long wait means the workers fall behind, or none handles the name, such as after a job was renamed. |
| `queue failed [n]` | Lists the last `n` failed jobs, 20 by default, with the first line of each error and without their payloads. |
| `queue show <id>` | Shows one job with its payload and full error. |
| `queue retry <id>` | Runs a failed job again with a fresh set of attempts. |
| `queue forget <id>` | Deletes a failed or pending job. |
| `queue flush` | Deletes every failed job. |
| `schedule run` | Runs only the scheduler. |
| `schedule list` | Lists the tasks with their schedules and next run, in the scheduler's time zone. |
| `schedule now <task>` | Runs one task once, now, in the command's own process, and fails if the task fails or is already running. The App is not started, so the task can use only what works without `Start`, such as the database. |

A new project offers `serve`, `migrate` and `route list`. The queue and schedule commands exist when the app adds them, as `examples/api` does; [Background work](background.md) shows how.
A route error, such as a conflict between two modules, fails `serve` and `route list` only: `bootstrap.New` returns it with the App, so `migrate` and the other commands still run.

The commands are values of the `cli` package, listed in `bootstrap/app.go`:

```go
opts := []cluvarc.Option{cluvarc.ShutdownTimeout(cfg.ShutdownTimeout)}
// a registers every module, workerApp only db and worker, scheduleApp only db and tasks.
a, workerApp, scheduleApp := cluvarc.New(opts...), cluvarc.New(opts...), cluvarc.New(opts...)
// ...
commands := []cli.Command{
	cli.Serve(a),
	cli.Migrate(migrator),
	cli.Routes(router),
	cli.App("queue work", "run queued jobs only until interrupted", workerApp),
	cli.Queue(db),
	cli.App("schedule run", "run scheduled tasks only until interrupted", scheduleApp),
	cli.Schedule(tasks),
}
```

`cli.App` runs an App that registers only some modules, so one binary can serve HTTP, run the worker or run the scheduler on different machines.
Its text is the command's line in help as written, so say how the process ends, such as "until interrupted".
Build those Apps with the same options as the main one, so settings such as the shutdown timeout apply to every process.
A command of your own is a `cli.Command` with a name, its usage and a `Run` function; returning an error that wraps `cli.ErrUsage` exits with 2, and one with an `ExitCode() int` method exits with that code, from 1 to 255.
A binary without `serve`, such as a command line tool, lists its commands when run without arguments.
`cluvarc` forwards it like the commands above.

## Common errors

| Message | What to do |
| --- | --- |
| `invalid module path "..."` | The directory name is not a valid Go module path; pass one with `--module`, such as `--module example.com/shop`. |
| `this cluvarc was built from source and has no version to require` | Pass `--framework` with the path of the Cluvarc checkout, or install a released `cluvarc`. |
| `<dir> is not empty` | `new` only writes into a new or empty directory. |
| `go mod tidy in <dir>: ...` | The project was written but its dependencies could not be fetched. Fix the network or proxy settings and run `go mod tidy` in the project. |
| `no go.mod here` | Run `make` in the project's root directory. |
| `module <name> not found` | Create the module first with `cluvarc make module <name>`. |
| `<file> already exists` | `make` never overwrites files; pick another name or remove the file. |
| `invalid module name ...` | Module names become package names, and Go keywords and names the go command treats specially are refused; choose another. |
| `make model ... would write ..., which go build ignores` | The file name would end in `_test` or a platform such as `_linux`; choose another name. |
| `--out ... would put the copy of public/ ...` | Pick an output directory other than the project root and outside its `public/`, such as the default `release`. |
| `cluvarc dev: build failed; the running app was not changed` | Fix the compile error that follows; the app restarts after the next successful build. |
| `cluvarc dev: app exited (...); waiting for changes` | The app stopped by itself, often on a configuration error in its log. The next change starts it again. |
| `DATABASE_URL is required; see .env.example` | Set `DATABASE_URL` in the environment or in `.env`. |
| `unknown command "..."` | Run `help` for the list. App commands such as `queue work` exist only if the app adds them. From `cluvarc`, the message comes from the app when the command went to it: `go run ./cmd/app help` lists the app's commands. |

## Requests and logs

Every HTTP response has an `X-Request-Id` header.
Log records written with the request's context, such as `log.ErrorContext(ctx, ...)` in a handler and the router's own error logs, include it as `request_id` when the logger comes from `logging.New`.
Handlers read it with `web.RequestID(ctx)`, such as to show it on an error page.
An `X-Request-Id` sent by a client is not used.
Behind a proxy that sets one, such as nginx with `proxy_set_header X-Request-Id $request_id;`, add `web.ProxyRequestID()` next to `web.TrustedProxies`, and the app keeps the proxy's ID, so both logs share it.
