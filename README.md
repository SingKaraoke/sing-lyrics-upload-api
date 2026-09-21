# sing-lyrics-upload-api

The only write path into the [Sing!](https://github.com/SingKaraoke) lyrics
database: signed lyrics ingestion with per-device request signing, replay
protection, dedup, and TTML validation.

Depends on [sing-lyrics-pkg](https://github.com/SingKaraoke/sing-lyrics-pkg).
Devices are registered/revoked with
[sing-lyrics-tools](https://github.com/SingKaraoke/sing-lyrics-tools)' `devicectl`;
[sing-lyrics-tools](https://github.com/SingKaraoke/sing-lyrics-tools)'
`example-upload-client` is a reference implementation of the request-signing
protocol clients must follow.

## Endpoints

```
GET  /healthz
POST /v1/lyrics/{isrc}   (requires signed request headers - see example-upload-client)
```

## Environment variables

| Variable | Notes |
| --- | --- |
| `HTTP_ADDR` | Listen address, e.g. `:8081` |
| `DATABASE_URL` | Postgres connection string |
| `R2_ACCOUNT_ID`, `R2_ACCESS_KEY_ID`, `R2_SECRET_ACCESS_KEY`, `R2_BUCKET_NAME` | Default R2 account credentials |
| `R2_JURISDICTION` | Only if the R2 bucket was created under a data-residency jurisdiction (e.g. `eu`) |
| `R2_WRITE_ACCOUNT` | Which configured R2 account newly-ingested lyrics are written to. Defaults to `default` |
| `MEILI_URL`, `MEILI_MASTER_KEY` | Meilisearch connection (newly-ingested tracks get indexed) |

## Run locally

```bash
export DATABASE_URL=postgresql://lyrics:lyrics@localhost:55432/lyrics
export R2_ACCOUNT_ID=... R2_ACCESS_KEY_ID=... R2_SECRET_ACCESS_KEY=... R2_BUCKET_NAME=...
export MEILI_URL=http://localhost:7700 MEILI_MASTER_KEY=...
export HTTP_ADDR=:8081

go run ./cmd/server
```

## Deploy

### Docker

```bash
docker build -t sing-lyrics-upload-api .
docker run --rm -p 8081:8081 --env-file .env sing-lyrics-upload-api
```

A `docker.yml` GitHub Actions workflow builds and pushes
`ghcr.io/singkaraoke/sing-lyrics-upload-api` on every push to `main` (tag `latest`)
and on version tags (`v*`, tag matches the version).

### Railway

This repo includes a `railway.json` (Dockerfile builder, healthcheck at `/healthz`).
Create a new Railway service pointing at this repo and set the environment
variables above.

### Docker Compose (full stack)

See [sing-lyrics-infra](https://github.com/SingKaraoke/sing-lyrics-infra) to run
this alongside `sing-lyrics-api`, `sing-lyrics-web`, and Meilisearch together.

## Development

Before `sing-lyrics-pkg` has a real published version, `go.mod` has a temporary
`replace github.com/SingKaraoke/sing-lyrics-pkg => ../sing-lyrics-pkg` line for
local development (expects `sing-lyrics-pkg` checked out as a sibling directory).
Remove it once you're pinning a real tag.
