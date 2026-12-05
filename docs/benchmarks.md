# Benchmarks

These numbers show what Cluvarc costs per request next to the standard library and three other Go frameworks.
They come from one machine and one small scenario, so read them as an order of magnitude, not a ranking.

## Scenario

Every framework answers the same two requests:

- `GET /api/users/7` parses the id as an `int64`, answers 400 when it is not one, and returns a user as JSON.
- `POST /api/users` decodes a JSON body, requires a name and a valid email address, and returns the user as JSON with 201.

Each app uses the framework's usual way to do this, with its defaults:

| App | Routing and input | What else runs on each request |
| --- | --- | --- |
| `nethttp` | `http.ServeMux`; checks the content type, limits the body, decodes strictly and validates by hand. | Nothing. |
| `cluvarc` | Typed handlers with a `Validate` method. | Recovery, request ID, request logging (discarded), security headers, cross-origin check and body limit. |
| `gin` | `ShouldBindJSON` with binding tags. | Recovery. Gin does not check the content type or reject unknown fields by default. |
| `goravel` | A form request with validation rules, on Goravel's Gin driver, with only the providers the scenario needs. | No middleware added by the app. |
| `laravel` | Laravel Go API routes and validation rules, in production mode. | The default API middleware, with request logs discarded. |

The code is in [`benchmarks/compare`](../benchmarks/compare); Gin, Goravel and Laravel Go are separate modules there, so Cluvarc's own module does not depend on them.

## Environment

| | |
| --- | --- |
| Machine | Apple M4 Pro, 14 cores, 64 GB |
| OS | macOS 27.2.1 |
| Go | 1.27.4 |
| Versions | Cluvarc v0.1.0 (unreleased), Gin v1.12.0, Goravel v1.18.1, Laravel Go v0.2.0 |
| Date | 2026-12-05 |

## In-process

Requests go straight to each app's `http.Handler`, with no network, so this is the framework's own cost.
The median of 6 runs of `go test -run '^$' -bench . -benchmem -count 6` in each app's directory:

| App | Show (ns) | Show (B) | Show (allocs) | Create (ns) | Create (B) | Create (allocs) |
| --- | --: | --: | --: | --: | --: | --: |
| nethttp | 313 | 176 | 5 | 702 | 344 | 11 |
| cluvarc | 561 | 704 | 13 | 1018 | 866 | 18 |
| gin | 308 | 160 | 4 | 1283 | 739 | 14 |
| goravel | 10984 | 5205 | 125 | 26654 | 16929 | 280 |
| laravel | 8106 | 5696 | 82 | 28226 | 23360 | 284 |

Cluvarc does more per request than `nethttp` here, as the scenario table shows: a request ID and a log record, security headers and the cross-origin check.
The in-process numbers include that work; turn on the same features in another framework before comparing.

## Over HTTP

Each app runs as its own process on `127.0.0.1`, and `cmd/load` sends requests to it from the same machine.

| App | Binary (MB) | Cold start (ms) | Idle memory (MB) |
| --- | --: | --: | --: |
| nethttp | 9.3 | 5.8 | 11.1 |
| cluvarc | 10.0 | 5.7 | 11.3 |
| gin | 30.3 | 7.2 | 16.0 |
| goravel | 57.2 | 12.3 | 29.7 |
| laravel | 43.8 | 10.0 | 22.2 |

| App | Request | Clients | Req/s | P50 (ms) | P95 (ms) | P99 (ms) | Max memory (MB) |
| --- | --- | --: | --: | --: | --: | --: | --: |
| nethttp | show | 1 | 21541 | 0.041 | 0.072 | 0.130 | 19.4 |
| nethttp | show | 64 | 89718 | 0.651 | 1.255 | 1.957 | 24.2 |
| nethttp | create | 1 | 21574 | 0.042 | 0.067 | 0.109 | 24.3 |
| nethttp | create | 64 | 89367 | 0.648 | 1.295 | 1.903 | 24.4 |
| cluvarc | show | 1 | 21955 | 0.042 | 0.067 | 0.101 | 19.5 |
| cluvarc | show | 64 | 94028 | 0.644 | 1.146 | 1.535 | 23.5 |
| cluvarc | create | 1 | 21028 | 0.043 | 0.069 | 0.116 | 23.6 |
| cluvarc | create | 64 | 90688 | 0.646 | 1.321 | 1.789 | 23.9 |
| gin | show | 1 | 22658 | 0.040 | 0.065 | 0.106 | 24.5 |
| gin | show | 64 | 92952 | 0.643 | 1.207 | 1.737 | 28.5 |
| gin | create | 1 | 20586 | 0.043 | 0.073 | 0.131 | 29.0 |
| gin | create | 64 | 91005 | 0.651 | 1.247 | 1.805 | 31.5 |
| goravel | show | 1 | 16694 | 0.055 | 0.086 | 0.144 | 38.2 |
| goravel | show | 64 | 83095 | 0.674 | 1.541 | 2.444 | 53.2 |
| goravel | create | 1 | 12224 | 0.074 | 0.119 | 0.233 | 54.0 |
| goravel | create | 64 | 58421 | 0.780 | 2.942 | 4.722 | 59.4 |
| laravel | show | 1 | 14990 | 0.056 | 0.120 | 0.222 | 30.6 |
| laravel | show | 64 | 67147 | 0.712 | 2.251 | 3.721 | 43.0 |
| laravel | create | 1 | 10597 | 0.079 | 0.183 | 0.294 | 43.6 |
| laravel | create | 64 | 45387 | 0.902 | 4.133 | 6.902 | 47.1 |

How to read these:

- The load generator shares the CPU with the server and does more work per request than `nethttp`, Cluvarc or Gin.
  For those three it is the limit, so their differences here are within run-to-run noise; the in-process table separates them better.
- Over the network the gaps shrink: with one client, the slowest app answers a third to a half fewer requests than the fastest, although in process it takes 26 to 40 times as long.
  The gaps grow with 64 clients and in the tail latency.
- Real handlers spend far longer on databases and other services than any framework here spends on routing and binding.

## Reproduce

```sh
cd benchmarks/compare
go test -run '^$' -bench . -benchmem -count 6 ./nethttp ./cluvarc
(cd gin && go test -run '^$' -bench . -benchmem -count 6)
(cd goravel && go test -run '^$' -bench . -benchmem -count 6)
(cd laravel && go test -run '^$' -bench . -benchmem -count 6)
go run ./cmd/load -out results.json
```

`cmd/load` builds each app with `go build -trimpath` and, for each one, reports:

- the binary size;
- the median time from starting the process to its first successful response, over 15 starts;
- the resident memory when idle, and the largest seen under load, as `ps` reports it;
- requests per second and latency percentiles for each request, with 1 and 64 concurrent clients, after a 2-second warm-up, over 10 seconds.

The package [`benchmarks`](../benchmarks) also compares Cluvarc with the same handlers written in `net/http`, inside Cluvarc's own module.
