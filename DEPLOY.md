# Parezraw Deployment (Contabo VPS)

This project deploys as two containers: `app` (Go server) and `postgres`, driven by
`.env` and `docker compose`. TLS termination is handled by the **host-level Caddy**
that already serves the other sites on the VPS — the app is published on
`127.0.0.1:18080` only, never exposed directly.

**Chosen layout:** Parezraw is mounted **inside kurdolphin.com** at
`https://kurdolphin.com/parezraw` (see section 3). A subdomain variant is documented
in `deploy/parezraw.caddy`.

## 1. Prerequisites

- Ubuntu VPS (e.g. Contabo) with ports 80/443 open.
- Docker Engine + Compose plugin:

```sh
curl -fsSL https://get.docker.com | sh
docker compose version
```

- A DNS A record pointing your domain (e.g. `parezraw.krd`) to the VPS IP.

## 2. Configure the server

```sh
git clone <your-repo-url> parezraw && cd parezraw
cp .env.example .env
```

Edit `.env`:

| Variable | What to set |
| --- | --- |
| `POSTGRES_PASSWORD` | A long random password using **URL-safe characters only** (`A-Za-z0-9_-`; avoid `@`, `/`, `#`, `%`, `:`, `?`) because Compose interpolates it directly into `DATABASE_URL` |
| `APP_SECRET` | 32-byte encryption key used for encrypted settings; generate with `openssl rand -hex 32` |
| `ADMIN_EMAIL` / `ADMIN_PASSWORD` | Initial admin bootstrap (created on first startup) |
| `TMDB_API_KEY` / `RAWG_API_KEY` / `TRANSLATE_API_KEY` | Optional; can also be entered in the Admin Dashboard |
| `GEMINI_API_KEY` / `GEMINI_MODEL` | Optional Google Gemini key (free at aistudio.google.com). Enables the AI pre-check on each submission's review page and Gemini synopsis translation (falls back to `TRANSLATE_API_KEY`). Model defaults to `gemini-flash-lite-latest`. Can also be set in Admin → Settings. Results are suggestions only; nothing is auto-approved |
| `DTDD_API_KEY` | Optional DoesTheDogDie key (free tier: non-commercial, 5,000 req/month, attribution required). Adds community content warnings to the admin review page. AniList tags, Kitsu age ratings, TMDB certifications/keywords (uses `TMDB_API_KEY`) and Wikidata Kurdish titles need no extra key |
| `BASE_PATH` | `/parezraw` when mounted at `kurdolphin.com/parezraw` (the chosen layout); empty for a root/subdomain install |

## 3. Route kurdolphin.com/parezraw to the app

The prefix must reach the app **unstripped** — the app knows `BASE_PATH` and handles it.

1. Edit `/etc/caddy/sites/kurdolphin.com.caddy` and add the `handle /parezraw/*` block
   from `deploy/parezraw.caddy` **above** the catch-all handle that serves the Kurdish app.
2. Set `BASE_PATH=/parezraw` in `.env`.
3. Validate + reload:

```sh
sudo caddy validate --config /etc/caddy/Caddyfile && sudo systemctl reload caddy
```

Caddy obtains certificates from the existing kurdolphin.com config. Do **not** add a
Caddy container to this compose file: ports 80/443 are already owned by the host Caddy.

## 4. Start

```sh
docker compose up -d --build
```

Verify:

```sh
docker compose ps
curl -fsS http://127.0.0.1:18080/healthz              # -> ok (app, direct)
curl -fsS http://127.0.0.1:18080/parezraw/healthz     # -> ok (with BASE_PATH prefix)
curl -fsS https://kurdolphin.com/parezraw/healthz     # -> ok (via host Caddy)
docker compose logs --tail=50 app
```

The Go container runs migrations automatically on startup (`internal/db` `ConnectAndMigrate`).

## 5. Log into the Admin Dashboard

Open `https://kurdolphin.com/parezraw/admin` and sign in with the `ADMIN_EMAIL` / `ADMIN_PASSWORD`
bootstrap account (or a registered admin). In the **Settings** tab enter/replace:

- TMDB API Key, RAWG API Key, Translate API key (stored encrypted in Postgres),
- Kurdolphin banner text + URL (shown site-wide when set).

## 6. Maintenance

- Logs: `docker compose logs -f app`
- Restart: `docker compose restart app`
- Update: `git pull && docker compose up -d --build`
- Postgres + posters live in named volumes (`pgdata`, `posters_data`); back them up with
  `docker compose exec postgres pg_dump -U parezraw parezraw > backup.sql`.

## 7. Local (non-Docker) run

```sh
export DATABASE_URL=postgres://... APP_SECRET=$(openssl rand -hex 32)
go run ./cmd/server   # serves on PORT (default 8080)
```
