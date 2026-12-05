# Getting started

This guide takes a new project from `cluvarc new` to a release running on a server.
Every command is described in [cli.md](cli.md).

## Install the tool

```sh
go install go.cluion.com/cluvarc/cmd/cluvarc@latest
```

Cluvarc needs Go 1.27 or later.
A `cluvarc` built from a source checkout has no version to put in a new project's `go.mod`;
pass `--framework <checkout>` to `cluvarc new` so the project uses that checkout through a `replace` directive.

## Create a project

```sh
cluvarc new shop --module example.com/shop
cd shop
cluvarc migrate up
cluvarc dev
```

`new` writes the project and runs `go mod tidy`.
The project uses SQLite in `storage/app.db`; pass `--db postgres` or `--db mysql` to start with another database and set `DATABASE_URL`.

`cluvarc dev` serves on `:8080`. Try it:

```sh
curl http://127.0.0.1:8080/health
curl -X POST http://127.0.0.1:8080/notes -H 'Content-Type: application/json' -d '{"text":"hello"}'
curl http://127.0.0.1:8080/notes
```

The project looks like this:

```text
shop/
├── cmd/app/main.go          the binary: loads config, opens the database, runs a command
├── bootstrap/app.go         configuration and wiring: modules, routes, commands
├── bootstrap/app_test.go    tests the whole app through HTTP
├── modules/app/             the first module: routes and migrations
│   ├── module.go
│   └── migrations/
├── storage/                 runtime data; kept in Git, its contents are not
└── .env.example             settings; copy to .env for local values
```

Settings come from environment variables.
A `.env` file in the working directory is read too; real environment variables take precedence over it.

## While you work

`cluvarc dev` checks the project's files every half second.
When something changes it runs `go build`; if the binary is different, it stops the app with an interrupt and starts the new one.

- Only changed packages and the ones that import them are compiled again, so a rebuild usually takes under a second.
- The running app keeps serving during the build. Requests fail for the moment between stopping the old process and starting the new one.
- A build that fails is printed and the running app is left alone.
- A change to the project's `.env` restarts the app, because configuration is read at startup.
- Changes that do not alter the binary, such as frontend files or tests, do not restart it.
- Hidden directories, `node_modules`, `vendor` and `testdata` at any depth, `storage` and `release` in the project root, and `_test.go` files are not watched.

Pass the app's own arguments after `--`, for example `cluvarc dev -- serve`.

## Add a module

A module is a directory under `modules/`. `make` creates files and never changes existing ones, so it prints what to add by hand.

```sh
cluvarc make module Billing
cluvarc make migration create_invoices --module=billing
cluvarc make controller Invoice --module=billing
cluvarc make service Invoice --module=billing
cluvarc make model Invoice --module=billing
```

1. Register the module in `bootstrap/app.go` as the first `make` printed:

   ```go
   billingModule := billing.New()
   // ...
   migrator, err := migration.New(db, home.Migrations(), billingModule.Migrations())
   // ...
   router.Group("/billing", billingModule.Routes)
   // ...
   if err := a.Register(db, home, billingModule, server); err != nil {
   ```

2. Write the SQL in `modules/billing/migrations/<version>_create_invoices.up.sql` and `.down.sql`.
   The version is the UTC time the file was made; keep it.
3. Call the controller's routes from the module: `func (m *Module) Routes(r *web.Router) { m.invoiceRoutes(r) }`.
4. Check it:

   ```sh
   cluvarc migrate up
   cluvarc route list
   cluvarc module check
   cluvarc test --module billing
   ```

Modules may import each other only through a contract package, `modules/<name>/<name>contract`.
Only `bootstrap` and `cmd` import module implementations. `cluvarc module check` reports anything else.

## Frontend

Cluvarc does not need Node.js. If you use a frontend that is built, such as Vue with Vite, run its dev server next to `cluvarc dev` and let it pass API requests to Go.
Mount the API under one prefix in `bootstrap/app.go`, for example `router.Group("/api", home.Routes)`, then proxy that prefix:

```js
// web/vite.config.js
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  plugins: [vue()],
  server: {
    proxy: { '/api': 'http://127.0.0.1:8080' },
  },
  build: { outDir: '../public', emptyOutDir: true },
})
```

Open the Vite address in the browser. Vite reloads the page for frontend changes; Go changes restart the app behind the proxy.
Because the page and the API share the Vite origin, the router's cross-origin protection accepts the requests without extra settings.

For production, `npm run build` writes the files to `public/`. Serve them from the app with `router.Static("", os.DirFS("public"))`; more specific routes such as `/api/...` still take precedence.
`Static` serves files only; a single-page app that routes on the client needs hash routing, or a route of its own that returns `index.html`.

## Test

```sh
cluvarc test                    # go test ./...
cluvarc test --module billing   # go test ./modules/billing/...
cluvarc test -race -run Notes   # other arguments go to go test
```

The generated `bootstrap/app_test.go` runs the whole app on a temporary SQLite database.
With PostgreSQL or MySQL it uses `TEST_DATABASE_URL` and is skipped when that is not set.

## Build and deploy

```sh
cluvarc build --os linux --arch amd64
```

This writes `release/app` for the target platform and copies `public/`, if there is one, to `release/public`.
The database drivers the project starts with are pure Go, so the binary needs no C libraries; a driver you add that uses cgo needs a C cross-compiler for other platforms.

On the server:

1. Copy `release/` to the server.
2. Set the environment variables from `.env.example`, such as `HTTP_ADDR` and `DATABASE_URL`. Keep secrets in the server's environment or secret store, not in the release.
3. With SQLite, the database is `storage/app.db` under the working directory: create `storage/` and keep it across deploys.
4. Run the migrations, then the server:

   ```sh
   ./app migrate up
   ./app serve
   ```

The app never migrates on startup, so deploy migrations that the old version can run with.
`serve` stops on SIGINT or SIGTERM: it stops taking requests and waits up to `SHUTDOWN_TIMEOUT` for the ones in progress.
Run it under a service manager such as systemd, which restarts it and sends SIGTERM on stop.

`./app help` lists the commands the binary offers.
They are the same ones `cluvarc migrate` and `cluvarc route list` run during development.
