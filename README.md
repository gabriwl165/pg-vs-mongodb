# Items API with PostgreSQL and MongoDB

A Go 1.27 HTTP CRUD API for items. Two instances of the same binary run side by side against independent PostgreSQL and MongoDB stores. The API has no authentication or rate limiter. The supplied database and Grafana settings are for local development, with published ports bound to loopback.

## Run locally

The local stack requires Make, Docker Engine with API v1.44 or later, and Docker Compose v2.

```sh
make run
python3 scripts/smoke.py
```

`make run` builds and starts both APIs and the full observability stack in the background. From a stopped stack, `make run pg` starts only the PostgreSQL API on port 8080 and `make run md` starts only the MongoDB API on port 8081. Both database containers run in either mode so Grafana can show their resource usage. Run `docker compose down` before switching if you want only the newly selected API running. The smoke check uses Python 3 and waits for both APIs to become ready.

The OpenTelemetry Collector queries container stats through a local Unix Docker socket. `make run` uses the socket of the active Docker context, including rootless Docker. To override it, set `DOCKER_SOCKET_PATH` to the socket's absolute path. For direct Compose launches, the bind defaults to `/var/run/docker.sock`. Run this stack only where you trust the Collector with Docker daemon access. The read-only bind does not restrict which Docker API requests a process can send.

| Service | Local address |
| --- | --- |
| Items API backed by PostgreSQL | http://127.0.0.1:8080 |
| Items API backed by MongoDB | http://127.0.0.1:8081 |
| Grafana | http://127.0.0.1:3000 |
| Prometheus | http://127.0.0.1:9090 |
| Tempo | http://127.0.0.1:3200 |

Sign in to Grafana with `admin` / `admin` and open [Items API and databases](http://127.0.0.1:3000/d/items-overview/items-api-and-databases). `docker compose down` stops services and retains their named volumes.

The application applies its embedded PostgreSQL schema in a transaction at startup. A database advisory lock serializes schema initialization. For MongoDB, the application creates the `items` collection if needed and uses the collection's default `_id` index. Health probes are available at `/healthz` for liveness and `/readyz` for database connectivity.

## CRUD

An item has a generated lowercase hexadecimal ID, a name, an optional description, and UTC timestamps with millisecond precision. Create and full replacement accept one JSON object up to 32 KiB. Member names must be lowercase `name` and `description`; unknown or duplicate members are rejected. The trimmed name must contain 1–100 characters and the description can contain up to 1,000. Both fields reject NUL. A replacement clears the description when omitted.

```sh
# Use port 8081 to run the same examples against MongoDB.
api=http://127.0.0.1:8080
curl -i "$api/readyz"
curl -i -X POST "$api/items" -H 'Content-Type: application/json' \
  -d '{"name":"Notebook","description":"A5"}'

# Set id to the id field returned by POST.
id=REPLACE_WITH_RETURNED_ID
curl "$api/items?limit=20"
curl "$api/items/$id"
curl -i -X PUT "$api/items/$id" -H 'Content-Type: application/json' \
  -d '{"name":"Notebook","description":"A4"}'
curl -i -X DELETE "$api/items/$id"
```

Create returns `201` with a `Location` header. List, get, and replace return `200`. Delete returns `204`. Get, replace, and delete return `404` for a missing item. Lists are ordered by ID, default to 20 items, and accept limits from 1 to 100. When a response contains `next_cursor`, pass it as `after` on the next request. Omit `after` for the first page; explicitly empty cursors and malformed query parameters return `400`. See [the OpenAPI contract](api/openapi.yaml) for response shapes and errors.

## Run or test with Go

Installing the `items` executable from this checkout requires Make and Go 1.27.5.

```sh
make install
```

Go installs the binary to `GOBIN` if set, otherwise to `GOPATH/bin` (`$HOME/go/bin` by default). Installation does not require a running database or observability stack.

The Go module and sum files pin dependencies, and Compose pins the service images by digest. To run either API outside Compose, start its database and set the corresponding connection variable.

| Variable | Default or meaning |
| --- | --- |
| `HTTP_ADDR` | `:8080` |
| `DB_BACKEND` | Defaults to `postgres`. Also accepts `mongodb`. An explicit `--backend=postgres` or `--backend=mongodb` takes precedence. |
| `POSTGRES_DSN` | Required with `postgres`. |
| `MONGO_URI` | Required with `mongodb`. Use direct `mongodb://` endpoints; `mongodb+srv://` is unsupported. Writes must be acknowledged; `w=0` is rejected. Other acknowledged write settings are preserved. |
| `MONGO_DATABASE` | `items`. |
| `OTEL_SERVICE_NAME` | `items-postgres` or `items-mongodb` according to backend. |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | OTLP gRPC endpoint, set to `http://collector:4317` in Compose. The exporter defaults to localhost with TLS. |
| `OTEL_SDK_DISABLED` | Set to `true` to run without exporters. |

```sh
docker compose up -d --wait postgres mongodb
OTEL_SDK_DISABLED=true \
  POSTGRES_DSN='postgres://items:items@127.0.0.1:5432/items?sslmode=disable' \
  go run ./cmd/items --backend=postgres
```

MongoDB supports direct `mongodb://` URIs, including multiple hosts and replica set options. SRV URIs (`mongodb+srv://`) are rejected before DNS resolution because the driver's synchronous SRV lookup cannot respect the application's startup deadline. Supply the deployment's direct host endpoints instead.

HTTP contract tests run without infrastructure. Run both repository integration tests against real servers with:

```sh
TEST_POSTGRES_DSN='postgres://items:items@127.0.0.1:5432/items?sslmode=disable' \
TEST_MONGO_URI='mongodb://127.0.0.1:27017' \
go test -count=1 -race -v ./...
```

Each repository test skips if its connection variable is absent. The PostgreSQL role needs permission to create schemas, and the MongoDB user needs permission to create and drop test databases. Each test uses a unique namespace and removes it afterward.

## Observability

The Go instances export traces and metrics over OTLP gRPC to the Collector. The Collector forwards traces to Tempo and exposes metrics for Prometheus to scrape every five seconds. Grafana provisions the two datasources and the dashboard from files.

- **HTTP p95 and p99** show response latency by API service across the item routes, using the OpenTelemetry HTTP duration histogram.
- **Database container CPU and RAM** come from Docker Stats and are labeled by Compose service. CPU is shown as a percentage of one core. RAM shows bytes in use excluding cache.
- **Database connection traces** are available through the dashboard link to Tempo Explore. Each API emits a `db.connect` client span for its first database ping, before schema or collection setup. Request traces still include child database spans for repository calls.

The smoke test exercises both APIs, generates traffic across scrapes, and verifies the four dashboard queries through Grafana. It checks a completed database startup connection span for each API and sends a W3C `traceparent` to verify each HTTP span and its child database operation span in Tempo. The script prints the trace IDs, which you can open in Grafana Explore using the Tempo datasource and the Trace ID query type.

The source is organized into `cmd/items` for the executable, `internal` for the API and repositories, `api` for the contract, and `deployments` for telemetry configuration.
