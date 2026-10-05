# ecom

Multi-tenant commerce platform: a modular monolith in Go. Specs live in [ecom-specs/](ecom-specs/);
start with `00_architecture_and_conventions.txt` and `00_build_order.txt`.

## Quick start

Requirements: Go (any recent version; the pinned toolchain downloads automatically), Docker.

```sh
make dev        # start dependencies, run migrations, hot-reload api/storefront/worker
```

`make help` lists all targets.

| Service           | Local address                                            |
|-------------------|----------------------------------------------------------|
| api               | http://localhost:8081 (ops: 127.0.0.1:9081/metrics)      |
| storefront        | http://localhost:8080 (ops: 127.0.0.1:9080/metrics)      |
| worker            | ops only: 127.0.0.1:9082/metrics, /readyz                |
| Postgres 17       | localhost:55432, db `ecom` (`make psql`)                 |
| Valkey 8          | localhost:56379                                          |
| Meilisearch       | http://localhost:57700                                   |
| S3 (R2 stand-in)  | http://localhost:58333, buckets `ecom-assets`, `ecom-private` |
| Mailpit           | http://localhost:58025                                   |
| Gotenberg         | http://localhost:53000                                   |
| Caddy (TLS)       | https://api.ecom.test:8443, https://{handle}.myecom.test:8443 |
| Grafana (opt-in)  | http://localhost:3300 after `make obs-up`               |

Host ports are offset from the defaults so they don't collide with locally installed services.

### `*.test` hostnames

Wildcard hosts need DNS rather than `/etc/hosts`. With dnsmasq:

```sh
echo 'address=/.test/127.0.0.1' | sudo tee /etc/dnsmasq.d/ecom-test.conf
```

Trust Caddy's local CA once:
`docker compose -f deploy/compose/docker-compose.yml exec caddy caddy trust`.

## Database

- Roles (`db/bootstrap/roles.sql`): `ecom_owner` runs migrations, `ecom_app` is used by the apps
  with RLS enforced, `ecom_platform` is for global tables, `ecom_readonly` is for read access.
- New migration: `make migration name=add_things` creates `db/migrations/YYYYMMDDHHMM_add_things.sql`.
- Migrations run through `cmd/migrate` (goose, then River's queue tables) with `lock_timeout=3s`.
  They are forward-only in staging and production.

## Tests

`make test` runs everything with `-race`. Integration tests start Postgres through testcontainers:
the schema is migrated once into a template database, and each test gets its own clone
(`internal/testutil/pgtest`). `make test-unit` skips them.

## Layout

```
cmd/{api,storefront,worker,migrate}   binaries
internal/platform/                    config, otel (logs/traces/PII scrubbing), httpx, db, cache,
                                      jobs (River), money, errs, ids, clock, boot
internal/testutil/pgtest              real-Postgres test databases
db/migrations, db/bootstrap           SQL
deploy/                               compose, Caddyfile, Dockerfile
```
