#!/usr/bin/env bash
# Parezraw redeploy: rebuilds the app, adds the Parezraw link to the kurdolphin.com
# nav (header + footer) with backup + verify + rollback. Safe to re-run.
# Run as: sudo bash ~/parezraw/deploy/deploy-remote.sh
set -euo pipefail

APP_DIR="/home/deploy/parezraw"
KD_LAYOUT="/srv/apps/kurdolphin-production/current/templates/layout.html"
STAMP="$(date +%Y%m%d%H%M%S)"

cd "$APP_DIR"
[ -f .env ] || { echo "!! .env missing"; exit 1; }

echo "==> [1/5] Rebuilding app image..."
docker compose build

echo "==> [2/5] Restarting app containers..."
docker compose up -d

echo "==> [2b/5] Ensuring /data ownership for the non-root app user..."
# The image runs as user "parezraw" (non-root) now; the existing posters_data
# volume may still hold root-owned files from earlier deploys. Fix ownership
# idempotently via a root exec. Safe on every run; no-op when already owned.
if docker compose exec -T --user root app chown -R parezraw:parezraw /data 2>/dev/null; then
  echo "    /data ownership ok ✔"
else
  echo "    !! could not chown /data — poster writes may fail (check volume perms)"
fi

echo "==> [3/5] Waiting for app health..."
healthy=""
for i in $(seq 1 60); do
  if curl -fsS -o /dev/null http://127.0.0.1:18080/healthz 2>/dev/null \
     && curl -fsS -o /dev/null http://127.0.0.1:18080/parezraw/healthz 2>/dev/null; then
    healthy=1; break
  fi
  sleep 2
done
[ -n "$healthy" ] || { echo "!! app unhealthy; logs:"; docker compose logs --tail=60 app; exit 1; }
echo "    app healthy ✔"

echo "==> [4/5] Adding Parezraw link to kurdolphin.com nav (backup + verify + rollback)..."
KD_BACKUP="${KD_LAYOUT}.bak-${STAMP}"
if [ ! -f "$KD_LAYOUT" ]; then
  echo "    !! layout.html not found at $KD_LAYOUT — skipping nav edit"
elif grep -qF "href=\"/parezraw\"" "$KD_LAYOUT"; then
  echo "    already linked — skipping"
else
  cp -a "$KD_LAYOUT" "$KD_BACKUP"
  python3 - "$KD_LAYOUT" <<'PY'
import sys
path = sys.argv[1]
text = open(path, encoding="utf-8").read()

svg = "<svg class=\"kd-nav-icon\" width=\"22\" height=\"22\" viewBox=\"0 0 24 24\" fill=\"none\" stroke=\"currentColor\" stroke-width=\"1.7\" stroke-linecap=\"round\" stroke-linejoin=\"round\" aria-hidden=\"true\"><path d=\"M12 3l8 4v5c0 5-3.5 8-8 9-4.5-1-8-4-8-9V7Z\"/><path d=\"m9 12 2 2 4-4\"/></svg>"
nav_link = "<a href=\"/parezraw\">" + svg + "<span>پارێزراو</span></a>"
footer_link = "<li><a href=\"/parezraw\" class=\"kd-footer-link\">پارێزراو</a></li>"

# Header: insert before the </nav> that closes kd-main-nav.
start = text.find("<nav class=\"kd-main-nav\"")
if start == -1:
    print("!! kd-main-nav not found"); sys.exit(1)
end = text.find("</nav>", start)
if end == -1:
    print("!! kd-main-nav close not found"); sys.exit(1)
text = text[:end] + "        " + nav_link + "\n    " + text[end:]

# Footer: insert after the stats footer entry, falling back to the catalog entry.
for anchor in ("<li><a href=\"/stats\" class=\"kd-footer-link\">ئامارەکان</a></li>",
               "<li><a href=\"/catalog\" class=\"kd-footer-link\">کاتالۆگ</a></li>"):
    idx = text.find(anchor)
    if idx != -1:
        text = text[:idx + len(anchor)] + "\n        " + footer_link + text[idx + len(anchor):]
        break
else:
    print("!! footer anchor not found (header link still added)")

open(path, "w", encoding="utf-8").write(text)
print("    nav links inserted")
PY
  echo "    restarting kurdolphin-production (brief blip)..."
  systemctl restart kurdolphin-production.service
  sleep 3
  kd_code="$(curl -s -o /dev/null -w "%{http_code}" http://127.0.0.1:18087/ || true)"
  if [ "$kd_code" != "200" ]; then
    echo "    !! kurdolphin app not healthy after restart (HTTP $kd_code) — rolling back nav edit"
    cp -a "$KD_BACKUP" "$KD_LAYOUT"
    systemctl restart kurdolphin-production.service
    exit 1
  fi
  echo "    kurdolphin restarted ✔"
fi

echo "==> [5/5] Final verification..."
pr_code="$(curl -s -o /dev/null -w "%{http_code}" http://127.0.0.1:18080/parezraw/healthz || true)"
main_code="$(curl -s -o /dev/null -w "%{http_code}" https://kurdolphin.com/ || true)"
nav_ok="$(curl -s https://kurdolphin.com/ | grep -c "href=\"/parezraw\"" || true)"
echo "    parezraw healthz: $pr_code | main site: $main_code | nav links live: $nav_ok"
if [ "$pr_code" != "200" ] || [ "$main_code" != "200" ]; then
  echo "!! final verification failed — investigate"; exit 1
fi

echo ""
echo "============================================"
echo " REDEPLOY SUCCESSFUL"
echo "   App:        https://kurdolphin.com/parezraw"
echo "   Account:    https://kurdolphin.com/parezraw/account  (change password here)"
echo "   Nav links:  header + footer of kurdolphin.com  ($nav_ok found)"
echo "   KD backup:  $KD_BACKUP"
echo "============================================"
