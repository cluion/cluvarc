# Getting started

This guide takes a new project from `cluvarc new` to a release running on a server.
Every command is described in [cli.md](cli.md).

## Install the tool

```sh
go install github.com/cluion/cluvarc/cmd/cluvarc@latest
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

`new` writes the project and runs `go mod tidy`. Run `go mod tidy` again after you first import a framework package that needs another module, such as `password`.
The project uses SQLite in `storage/app.db`; pass `--db postgres` or `--db mysql` to start with another database and set `DATABASE_URL`.

`cluvarc dev` serves on `127.0.0.1:8080`, so only this machine can connect. Try it:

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
- A build that fails is printed once, until its output changes, and the running app is left alone.
- A change to the project's `.env` restarts the app, because configuration is read at startup.
- Changes that do not alter the binary, such as frontend files or tests, do not restart it.
- Hidden directories, `node_modules`, `vendor` and `testdata` at any depth, `storage` and `release` in the project root, `_test.go` files and `*.log` files are not watched.
  Every other change runs `go build`, so keep what the app writes, such as uploads and SQLite files, in `storage/`.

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
   billingModule := billing.New(db)
   // ...
   migrator, err := migration.New(db, home.Migrations(), billingModule.Migrations())
   // ...
   router.Group("/billing", billingModule.Routes)
   // ...
   if err := a.Register(db, home, billingModule, server); err != nil {
   ```

2. Write the SQL in `modules/billing/migrations/<version>_create_invoices.up.sql` and `.down.sql`.
   The version is the UTC time the file was made; keep it. `migrate up` refuses an up file that still holds only the comment `make` wrote.
3. Call the controller's routes from the module: `func (m *Module) Routes(r *web.Router) { m.invoiceRoutes(r) }`.
   `make middleware` writes a method of the module, so it can use what the module holds, such as its database; add it in the same place with `r.Use(m.AuditMiddleware)`.
   A service from `make service` is built from the database too: keep it in a field of `Module`, such as `invoices *InvoiceService`, set in `New` with `NewInvoiceService(db)`.
4. Check it:

   ```sh
   cluvarc migrate up
   cluvarc route list
   cluvarc module check
   cluvarc test --module billing
   ```

A module whose routes belong under more than one prefix, such as a JSON API under `/api` and admin pages under `/admin`, gives each part a routes method of its own.
Bootstrap mounts each in its group, so the group's middleware applies to it:

```go
// modules/billing/module.go
func (m *Module) Routes(r *web.Router) { m.invoiceRoutes(r) }

func (m *Module) AdminRoutes(r *web.Router) { m.adminInvoiceRoutes(r) }

// bootstrap/app.go
router.Group("/api", func(r *web.Router) {
	r.Group("/billing", billingModule.Routes)
})
router.Group("/admin", func(r *web.Router) {
	r.Use(auth.LoginRedirect("/login"), auth.RequireRole("admin"))
	r.Group("/billing", billingModule.AdminRoutes)
})
```

A module that builds URLs of its own, such as the `Location` of a created invoice, reads where it is mounted with `r.Prefix()` in its routes method: `/api/billing` in `Routes` above.

Modules may import each other only through a contract package, `modules/<name>/<name>contract`.
Outside `modules/`, only `bootstrap` and `cmd` import module packages, contracts included. `cluvarc module check` reports anything else.

## Errors and transactions

A handler returns an error, and the router writes the response:

| Error | Response |
| --- | --- |
| `validation.Errors`, such as from an input's `Validate` method | 422 with the field errors |
| `web.NewError(404, "invoice not found")`, or a `*web.Error` with an internal `Err` or a `Header`, such as `Retry-After` | Its status, detail and headers; `Err` is logged, never sent |
| A request body over the limit | 413 |
| A request body that stops short, such as when the client sends less than it announced | 400, or 408 when the server's read deadline passed |
| Anything else | 500 with no detail; the error is logged |

Responses are RFC 9457 `application/problem+json`.
An error returned after the handler has written to the response, such as during a download, cannot change the status any more: the router logs it and closes the connection, so the client sees an incomplete response instead of one that looks complete.
For HTML pages, `web.RenderErrors` renders every error response, 404 and 405 included, and `web.Bind` gives a native handler the typed handlers' form and JSON binding.

Writes that must succeed or fail together run in a transaction:

```go
err := db.Transaction(ctx, func(ctx context.Context) error {
	if err := invoices.Insert(ctx, db, &inv); err != nil {
		if database.IsUniqueViolation(err) {
			return web.NewError(http.StatusConflict, "this invoice number is taken")
		}
		return err
	}
	return lines.Insert(ctx, db, &first)
})
```

When a table has more than one unique constraint, `database.ConstraintName(err)` says which one failed on PostgreSQL and MySQL; name the constraints in the migrations, such as `CONSTRAINT orders_key_uq UNIQUE (user_id, idempotency_key)`, so the names match on both.

Everything that uses `db` with the `ctx` that `Transaction` passes takes part, including other modules' services and `queue` dispatches.
A `Transaction` inside another runs as a savepoint, so its error, or a panic that the caller recovers, undoes only its own work.
On PostgreSQL a failed statement makes the rest of the transaction fail until it is undone. To carry on after an error you expect, such as a unique violation, run that statement in a `Transaction` of its own inside the outer one.

Under load, transactions that lock the same rows in a different order can deadlock, and the database ends one of them.
MySQL then rolls back the whole transaction, even from inside a nested `Transaction`; the outer `Transaction` returns an error too, whatever its function decides.
`MaxAttempts` runs the whole transaction again when it fails this way, as `database.IsRetryable` reports:

```go
err := db.Transaction(ctx, func(ctx context.Context) error {
	return reserve(ctx, req) // may run more than once
}, database.MaxAttempts(5))
```

Only the outermost `Transaction` retries, so its function may run more than once: send mail and call other services after it returns, or in `db.AfterCommit`, which runs only for the attempt that commits.
Locking rows in the same order everywhere, such as by ID, makes deadlocks rarer.

A transaction runs at the database's default isolation level, READ COMMITTED on PostgreSQL and REPEATABLE READ on MySQL, unless `database.Isolation` sets another.
Neither stops two transactions from reading the same row and then writing a value worked out from what they read, such as `seats_sold + qty` computed in Go: both commit, and one change is lost.
Let the database decide instead, in one of these ways:

- Make the check and the change one statement, and count the rows it changed:

  ```go
  res, err := db.ExecContext(ctx, "UPDATE events SET seats_sold = seats_sold + ? WHERE id = ? AND seats_sold + ? <= capacity", qty, id, qty)
  if err != nil {
  	return err
  }
  n, err := res.RowsAffected()
  if err != nil {
  	return err
  }
  if n == 0 {
  	return web.NewError(http.StatusConflict, "not enough seats left")
  }
  ```

  PostgreSQL writes the parameters as `$1`, `$2` and `$3`; `db.Dialect().Placeholder(n)` gives the one the database uses.
  For a change with no check, `eventRows.Query(db).Where("id", id).Update(ctx, map[string]any{"seats_sold": database.Add(qty)})` does the same without SQL.
- On PostgreSQL and MySQL, read the row with `ForUpdate`, such as `eventRows.Query(db).Where("id", id).ForUpdate().First(ctx)`. Other transactions that read it the same way wait until yours ends.
  Outside a transaction, the query returns an error, as the lock would end at once.
- Pass `database.Isolation(sql.LevelSerializable)` and `MaxAttempts` to the outermost `Transaction`.
  Of the transactions that conflict, one commits and the others fail and run again: PostgreSQL fails them with a serialization error, and MySQL, whose serializable reads lock the rows they read, with a deadlock.
  A nested `Transaction` cannot change the level.

On SQLite, the template's `_txlock=immediate` makes each transaction take the write lock when it begins, so transactions run one at a time and nothing is lost; the same code loses changes on PostgreSQL or MySQL.

## HTML pages and forms

A page that posts a form uses a native handler with `web.Bind` and `form` tags:

```go
type noteForm struct {
	Title  string `form:"title"`
	Pinned bool   `form:"pinned"`
}

func (in noteForm) Validate() error {
	return validation.Check(validation.Field("title", in.Title, validation.Required))
}

router.Post("/notes", func(w http.ResponseWriter, r *http.Request) error {
	in, err := web.Bind[noteForm](r)
	if verrs, ok := errors.AsType[validation.Errors](err); ok {
		w.WriteHeader(http.StatusUnprocessableEntity)
		return pages.ExecuteTemplate(w, "new.html", map[string]any{"Form": in, "Errors": verrs.Map()})
	}
	if err != nil {
		return err
	}
	// Save the note, then send the browser to a page it can reload.
	http.Redirect(w, r, "/notes", http.StatusSeeOther)
	return nil
})
```

- Form fields are read for POST, PUT and PATCH, from urlencoded and multipart bodies. A checked box sends `on`, which a bool takes as true, and an empty input leaves a number at zero.
- An input with `form` tags takes forms only: a JSON request gets 415, even if the fields also have `json` tags. Give a JSON API a route of its own.
- A value the field's type cannot take, such as `ten` for an `int`, fails the whole request with 400 before `Validate` runs, and the parse error is only logged, at debug level. To show it next to the field with the other errors, bind a `string` and check it in `Validate`.
- `r.FormFile` reads the uploaded files; return its error as it is, and a request that is not a multipart form gets 415, one without the file 400. Up to 1 MiB of them stays in memory and the rest in temporary files, which the router deletes when the handler returns. The body limit is 1 MiB; raise it for the upload routes only, in a group of their own, so every other route keeps the default:

  ```go
  router.Group("/uploads", func(r *web.Router) {
  	r.BodyLimit(32 << 20) // 32 MiB
  	r.Post("", upload)
  })
  ```

  Reading the whole request may also take longer than the server's `ReadTimeout` of 30 seconds; the handler extends it with `http.NewResponseController(w).SetReadDeadline` before reading the body, or the request gets 408.
- A template that fails halfway has already sent what it wrote. Render into a buffer first when that matters.

`web.RenderErrors` renders every error response, so pages get an HTML error page while an API keeps problem+json.
The router's own middleware, such as `sessions.Middleware` below, also runs for 404, 405 and rejected cross-origin requests, so every error page can show the signed-in user:

```go
router := web.NewRouter(log, web.RenderErrors(func(w http.ResponseWriter, r *http.Request, p web.Problem) error {
	// Browsers ask for HTML; API clients, a page's fetch calls and the project's tests do not, so they keep problem+json.
	if !strings.Contains(r.Header.Get("Accept"), "text/html") {
		return web.WriteProblem(w, r, p)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(p.Status)
	return pages.ExecuteTemplate(w, "error.html", p)
}))
```

Pages that need a signed-in user use `auth.LoginRedirect` instead of `auth.Required`, so a signed-out browser goes to the sign-in page instead of getting 401:

```go
sessions := auth.NewSessions(db)
router.Use(sessions.Middleware)
router.Group("/notes", func(r *web.Router) {
	r.Use(auth.LoginRedirect("/login"))
	r.Get("", listNotes)
	r.Post("", createNote)
})
router.Post("/login", func(w http.ResponseWriter, r *http.Request) error {
	// Check the credentials, then:
	if err := sessions.Login(r.Context(), userID); err != nil {
		return err
	}
	if in.Remember { // a "remember me" checkbox
		if err := sessions.Remember(r.Context()); err != nil {
			return err
		}
	}
	http.Redirect(w, r, auth.ReturnTo(r, "/notes"), http.StatusSeeOther)
	return nil
})
```

- Sessions are stored in the tables of `auth.Migrations(db.Dialect())`. Add it to `migration.New` with the other migrations, as `examples/api` does, or the first sign-in fails with 500.
- When no user has the email, check the password against a fixed hash anyway, as `Authenticate` in `examples/api` does. Otherwise an unknown email answers faster than a wrong password, and the time tells which accounts exist.
- `GET /notes?page=2` without a session redirects to `/login?next=%2Fnotes%3Fpage%3D2`. Leave out the sign-in form's `action`, so it posts to that same URL and `ReturnTo` finds the page to go back to.
- `ReturnTo` takes only paths on this site, so a crafted sign-in link cannot send the user to another site afterwards.
- Keep API routes behind `auth.Required`: a script's `fetch` follows a redirect and gets the sign-in page instead of a 401.
- A session ends after 2 hours without requests or 24 hours after sign-in, and its cookie when the browser closes. `Remember` keeps it for 30 days instead, set with `auth.RememberFor`, however long the user is away and across browser restarts.
- `auth.IdleTimeout` and `auth.Lifetime` change the first two. To change all three while the app runs, such as from an admin page, call `sessions.SetDurations`: sessions without `Remember` follow the new values from their next request, so a shorter one signs out the users already past it.

A message for the page after a redirect, such as "Note saved.", is a flash message:

```go
if err := sessions.SetFlash(r.Context(), "Note saved."); err != nil {
	return err
}
http.Redirect(w, r, "/notes", http.StatusSeeOther)
```

The next page reads it with `sessions.TakeFlash(r.Context())`, which removes it, and shows it in its template.
It travels in a cookie for up to a minute, so both routes need `sessions.Middleware`; signed-out users get messages too.

Roles, such as "admin", go to `Login`, and to `Tokens.Issue` for API tokens. The session or token keeps them, so `auth.RequireRole` checks them without loading the user:

```go
if err := sessions.Login(r.Context(), userID, user.Role); err != nil {
	return err
}

router.Group("/admin", func(r *web.Router) {
	r.Use(auth.LoginRedirect("/login"), auth.RequireRole("admin"))
	r.Get("", dashboard)
})
```

- `RequireRole` answers 403 to a signed-in user with none of the roles; handlers and policies read them with `auth.UserFrom(ctx)` and `User.HasRole`.
- When a user's roles change, call `auth.SetRoles(ctx, db, userID, roles...)` in the same transaction. Otherwise their sessions and tokens keep the old roles until they end, and a token without an expiry never does.

A page of the user's signed-in devices lists their sessions, as `/sessions` in `examples/api` does:

```go
u, _ := auth.UserFrom(r.Context())
devices, err := sessions.List(r.Context(), u.ID) // most recently active first
current, _ := auth.SessionID(r.Context())        // the device making this request
```

- `sessions.Revoke(ctx, u.ID, id)` signs one device out, and `sessions.RevokeOthers(ctx)` every device but this one, such as after a password change. `auth.RevokeUser` ends every session and API token, such as when the account is deleted.
- Keep these routes behind `auth.SessionRequired`, so a leaked API token cannot sign the user out.
- `Session.ID` is a digest of the cookie value: the page may show it and send it back to `Revoke`, but it cannot be used to sign in.
- `UserAgent` is the header the browser sent at sign-in, cut to 255 characters; show it as text.

Forms need no CSRF token. The router uses Go's `http.CrossOriginProtection`:

- A request other than GET, HEAD and OPTIONS gets 403 when the browser's `Sec-Fetch-Site` header says it comes from another site or origin, including a sibling subdomain or another port on the same host.
- A browser that sends no `Sec-Fetch-Site` is checked by its `Origin` header against the request's `Host`, so a reverse proxy must pass the original `Host` on.
- A request with neither header, such as from curl or another server, passes. The check protects the cookies of browser users, not an API that needs a token.
- `web.TrustedOrigins("https://partner.example.com")` lets pages on those origins post, such as a partner's sign-up form:
  - It applies to every route. A trusted page on the same site, such as a sibling subdomain, also gets the user's session cookie sent along, so it can post every form the user can.
  - An origin is a lower-case scheme and host, with the port when it is not the default, and must match the browser's `Origin` header exactly.
  - It adds no CORS headers: a script on those pages cannot read the responses, and the browser does not send requests that need a preflight, such as a `fetch` with a JSON body. `web.CORS`, below, allows both.

## Frontend

Cluvarc does not need Node.js. If you use a frontend that is built, such as Vue with Vite, run its dev server next to `cluvarc dev` and let it pass API requests to Go.
Mount the API under one prefix in `bootstrap/app.go`, for example `router.Group("/api", home.Routes)`, then proxy that prefix.
This config builds the app for `/app/`, so the app's pages and the API never claim the same paths:

```js
// web/vite.config.js
import { defineConfig } from 'vite'
import vue from '@vitejs/plugin-vue'

export default defineConfig({
  base: '/app/',
  plugins: [vue()],
  server: {
    // changeOrigin: false keeps the browser's Host header, which the router compares with Origin.
    proxy: { '/api': { target: 'http://127.0.0.1:8080', changeOrigin: false } },
  },
  build: { outDir: '../public/app', emptyOutDir: true },
})
```

Open the Vite address at `/app/`, such as `http://localhost:5173/app/`. Vite reloads the page for frontend changes; Go changes restart the app behind the proxy.
Because the page and the API share the Vite origin, the router's cross-origin protection accepts the requests without extra settings.

A frontend served from another origin, such as `https://app.example.com` calling `https://api.example.com`, needs CORS:

```go
router := web.NewRouter(log, web.CORS(web.CORSPolicy{
	Origins:     []string{"https://app.example.com"},
	Credentials: true, // lets fetch send the session cookie with credentials: "include"
	MaxAge:      10 * time.Minute,
}))
```

Scripts on those origins may then send any request to every route and read the response, and the router answers their preflight requests itself.
The session cookie is `SameSite=Lax`, so browsers send it only when the page and the API are on the same site, such as two subdomains of `example.com`.

For production, `npm run build` writes the files to `public/app/`.
`emptyOutDir` deletes what that directory held before, so give each built app a directory of its own and keep other files out of it.
Serve the app from Go:

```go
router.Static("/app/assets", os.DirFS("public/app/assets"), web.CacheControl("public, max-age=31536000, immutable"))
router.Static("/app", os.DirFS("public/app"), web.Fallback("index.html"), web.CacheControl("no-cache"))
```

`Static` answers `/app/` with `index.html`, and `Fallback` answers the other paths that have no file with it too, so reloading `/app/events/5` works in an app that routes on the client, such as with Vue Router's history mode.
A missing path whose last element has a dot, such as `/app/logo.png`, still gets 404.
Vite puts a hash of the content in the names of the files it builds into `assets/`, so browsers may keep them for a year.
`no-cache` makes browsers check `index.html` and the files next to it, such as those from Vite's `web/public/` folder, so they load a new release at once.

## Test

```sh
cluvarc test                    # go test ./...
cluvarc test --module billing   # go test ./modules/billing/...
cluvarc test -race -run Notes   # other arguments go to go test
```

The generated `bootstrap/app_test.go` runs the whole app on an empty database of its own, which `databasetest.URL` makes:

```go
url := os.Getenv("TEST_DATABASE_URL")
if url == "" {
	t.Skip("set TEST_DATABASE_URL to a test database to run this test")
}
cfg.DatabaseURL = config.Secret(databasetest.URL(t, database.Postgres, url))
```

- With SQLite it is a file in the test's temporary directory.
- With PostgreSQL it is a new schema in the database that `TEST_DATABASE_URL` names. With MySQL it is a new database on that server, named after the one the URL names with a random suffix, such as `app_test_k3x6q2m7a4bz` for `app_test`, so a user granted only ``app\_test\_%`` can run the tests. The user needs the right to create and drop those schemas or databases.
- It is dropped when the test ends, so tests, and the packages that `go test` runs at the same time, never see each other's data. Call it in each test that needs a database, then run the migrations.
  A test binary that is killed, such as by `go test -timeout`, leaves it behind; `go doc databasetest.URL` shows how to find and drop those.
- With PostgreSQL or MySQL, set `TEST_DATABASE_URL` in the environment, CI included: `go test` does not read `.env`. Without it the test is skipped and `go test` still prints `ok`; `-v` lists skipped tests.

## Build and deploy

```sh
cluvarc build --os linux --arch amd64
```

This writes `release/app` for the target platform and copies `public/`, if there is one, to `release/public`.
The database drivers the project starts with are pure Go, so the binary needs no C libraries; a driver you add that uses cgo needs a C cross-compiler for other platforms.
An app that loads time zones, such as for `scheduler.In`, needs the time zone database on the server. A minimal image such as `scratch`, or Alpine without its `tzdata` package, has none: add `import _ "time/tzdata"` to `cmd/app/main.go`, which builds it into the binary.

On the server:

1. Copy `release/` to the server.
2. Set the environment variables from `.env.example`, such as `HTTP_ADDR` and `DATABASE_URL`. Keep secrets in the server's environment or secret store, not in the release.
   The default `HTTP_ADDR` accepts local connections only, which suits a reverse proxy on the same host; in a container, or behind a proxy elsewhere, set `HTTP_ADDR=:8080`.
   Behind a proxy, every request comes from the proxy's address, so `RateLimit` with `ClientIP` counts all clients together. Name the proxy in `bootstrap/app.go`, such as `web.NewRouter(log, web.TrustedProxies("127.0.0.1", "::1"))` for one on the same host, and have it add the client to `X-Forwarded-For`; with nginx, `proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;`.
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
