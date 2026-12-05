# Changelog

All notable changes are listed here.
The format follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow [Semantic Versioning](https://semver.org/); before v1.0.0, a minor version may break the API.

## [0.1.0] - Unreleased

The first public preview.

### Added

- Application lifecycle: modules start in registration order and stop in reverse, with a shutdown timeout and signal handling.
- Typed configuration from environment variables and `.env`, with secret values that never print.
- Web: a router with groups and middleware, native and typed handlers, RFC 9457 problem responses, static files and an HTTP server with timeouts.
- Typed handlers bind the path, query, headers and JSON body, validate the input and answer 400, 413, 415 or 422 before the handler runs.
- Security defaults: security headers, cross-origin request rejection for state-changing methods, body limits and an in-process rate limiter.
- Validation rules that compose and return field errors.
- Database: connections and transactions for PostgreSQL, MySQL and SQLite, typed tables and a parameterized query builder.
- Per-module SQL migrations with checksums, status and rollback.
- Typed events, a database-backed queue with retries, backoff and failed job retry, and a scheduler with cron, daily and fixed-interval schedules.
- An in-memory cache with `Remember`, and a local file store confined to one directory.
- Authentication: database sessions, API tokens, typed authorization policies and Argon2id password hashing.
- `log/slog` loggers with request IDs and redaction of sensitive fields.
- App commands: `serve`, `migrate`, `route list`, and `queue` and `schedule` commands an app can add.
- The `cluvarc` tool: `new`, `make`, `dev`, `test`, `build`, and `module list`, `check` and `graph` to enforce module boundaries.
- Examples: an API with accounts, sessions, tokens, policies, events, a queue and a scheduler, and a modular app with module contracts.
- Documentation: getting started, the command reference, known limitations and benchmarks.

[0.1.0]: https://github.com/cluion/cluvarc/releases/tag/v0.1.0
