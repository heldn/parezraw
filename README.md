# Parezraw · پارێزراو

**Know what is inside before you watch or read.** Parezraw ("preserved/protected") is a
community-maintained Kurdish media database that classifies anime, manga, movies, series,
games, and books by creedal and moral content indicators — so families and individuals can
make informed choices in line with their values.

![Parezraw home](docs/screenshots/home.png)

**Live instance:** [kurdolphin.com/parezraw](https://kurdolphin.com/parezraw)

## What it does

Every work is rated on a **0–3 level scale** across three flag categories:

| Category | Example flags |
| --- | --- |
| **Creedal** | blasphemy & creedal issues, magic & occult |
| **Moral** | sexual content, nudity, LGBT themes, shocking content, alcohol/drugs/gambling, temptation |
| **Games** | addiction & FOMO mechanics, pay-to-win, loot boxes & gacha |

Plus **positive exceptions** — *No Music*, *No Profanity*, *No Non-Marital Romance* — for
works that are clean in a specific dimension. A strict "Level 0 only" filter shows only
fully clean works.

## Features

- 🔍 **Instant live search** across titles in Kurdish, Arabic, English, and Japanese
- 🏷️ **Per-flag levels with notes** — not just one blunt age rating
- 🛡️ **Community moderation flow** — public submissions queue, admin review with editable
  overrides, wrong-rating reports, approve/reject with audit trail
- 🏆 **Helper leaderboard & profiles** crediting contributors per work
- 🖼️ **Shareable JPG rating cards** generated client-side (landscape/portrait)
- 🌐 **6 languages**: کوردی سۆرانی (RTL, primary), کوردی کورمانجی, العربية, فارسی, English, Türkçe
- 🔗 **Kurdolphin integration** — featured works cross-link to full reviews
- ⚙️ **Admin dashboard** — submissions, reports, featured shelf, guide-flag editor,
  encrypted API-key settings

## Tech stack

- **Go** (chi router, pgx v5) — server-rendered HTML, zero JS framework
- **PostgreSQL 16** with trigram search (`pg_trgm`)
- Vanilla CSS (design-token based) + small vanilla JS modules
- Docker Compose (app + database; TLS termination by host reverse proxy)

## Security posture

- Argon2id password hashing (64 MB, t=2, p=2) with constant-time verification and
  login timing equalization
- Per-IP **and** per-account login rate limiting; concurrency-capped password hashing
- HMAC-signed double-submit CSRF tokens; hashed session tokens (SHA-256, never stored raw)
- SSRF-hardened poster fetching: HTTPS-only host allowlist, dial-time private-IP
  rejection, redirect revalidation, image re-encode (strips metadata/payloads)
- AES-256-GCM encrypted provider API keys; client IPs stored only as HMAC hashes
- Body-size limits on all state-changing routes; security headers; cookies scoped to the
  mount path with `HttpOnly`/`SameSite=Lax`/`Secure`

## Quick start (Docker Compose)

```sh
git clone https://github.com/heldn/parezraw.git && cd parezraw
cp .env.example .env
# edit .env: POSTGRES_PASSWORD, APP_SECRET (openssl rand -hex 32), optional ADMIN_EMAIL/ADMIN_PASSWORD
docker compose up -d --build
```

The app listens on `127.0.0.1:18080` (loopback only — put your TLS proxy in front).
Set `BASE_PATH=/parezraw` in `.env` to serve under a subdirectory, or leave empty for
a root/subdomain install. Migrations and the multilingual guide-flag seed run
automatically on first boot.

Health check: `curl -fsS http://127.0.0.1:18080/healthz`

Sign in at `/admin` with the bootstrap `ADMIN_EMAIL`/`ADMIN_PASSWORD` and enter your
TMDB / RAWG / translation API keys under **Settings** (stored encrypted in Postgres).

### Local development (without Docker)

```sh
export DATABASE_URL=postgres://parezraw:...@localhost:5432/parezraw
export APP_SECRET=$(openssl rand -hex 32)
go run ./cmd/server            # serves on PORT (default 8080)
go test ./...                  # full test suite
```

## Configuration

| Variable | Purpose |
| --- | --- |
| `DATABASE_URL` | PostgreSQL DSN (used for local runs; Compose builds it from `POSTGRES_*`) |
| `APP_SECRET` | 32-byte key for CSRF signing, IP hashing, and settings encryption |
| `BASE_PATH` | URL subpath when mounted under a reverse-proxy subdirectory |
| `ADMIN_EMAIL` / `ADMIN_PASSWORD` | Initial admin bootstrap (only if no admin exists yet) |
| `TMDB_API_KEY` / `RAWG_API_KEY` / `TRANSLATE_API_KEY` | Optional; also configurable in Admin → Settings |
| `ENV` | `production` enables `Secure` cookies |
| `DATA_DIR` | Poster storage directory (default `./data`) |

Full deployment runbook (Caddy integration, updates, backups): see [DEPLOY.md](DEPLOY.md).

## Contributing

Contributions welcome — bug reports and pull requests. Content contributions
(new works, corrections, ratings) happen through the submission flow on the live site,
where every approved submission credits the helper on the work page and leaderboard.

## License

[MIT](LICENSE)
