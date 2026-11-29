#!/usr/bin/env bash
# One-time fix: dedupe the Parezraw nav links in kurdolphin.com layout.
# Restores the pristine backup, inserts the links exactly once, restarts,
# verifies, and rolls back on any failure. Also repairs the idempotency
# check in deploy-remote.sh. Run as: sudo bash ~/parezraw/deploy/fix-nav.sh
set -euo pipefail

KD_LAYOUT="/srv/apps/kurdolphin-production/current/templates/layout.html"
PRISTINE="/srv/apps/kurdolphin-production/current/templates/layout.html.bak-20261128100113"
STAMP="$(date +%Y%m%d%H%M%S)"

echo "==> [1/5] Checking current state..."
count_before="$(grep -cF 'href="/parezraw"' "$KD_LAYOUT" || true)"
echo "    current /parezraw links in layout: $count_before"
if [ "$count_before" = "2" ]; then
  echo "    exactly 2 links — already correct, nothing to fix."
  exit 0
fi

if [ ! -f "$PRISTINE" ]; then
  echo "!! pristine backup missing: $PRISTINE"
  exit 1
fi
pristine_count="$(grep -cF 'href="/parezraw"' "$PRISTINE" || true)"
if [ "$pristine_count" != "0" ]; then
  echo "!! pristine backup is not pristine (contains $pristine_count links) — aborting"
  exit 1
fi

echo "==> [2/5] Restoring pristine layout from $PRISTINE ..."
cp -a "$KD_LAYOUT" "${KD_LAYOUT}.bak-dup-${STAMP}"
cp -a "$PRISTINE" "$KD_LAYOUT"

echo "==> [3/5] Inserting nav links exactly once..."
python3 - "$KD_LAYOUT" <<'PY'
import sys
path = sys.argv[1]
text = open(path, encoding="utf-8").read()
if 'href="/parezraw"' in text:
    print("!! unexpected existing link"); sys.exit(1)

svg = '<svg class="kd-nav-icon" width="22" height="22" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M12 3l8 4v5c0 5-3.5 8-8 9-4.5-1-8-4-8-9V7Z"/><path d="m9 12 2 2 4-4"/></svg>'
nav_link = '<a href="/parezraw">' + svg + '<span>پارێزراو</span></a>'
footer_link = '<li><a href="/parezraw" class="kd-footer-link">پارێزراو</a></li>'

start = text.find('<nav class="kd-main-nav"')
if start == -1:
    print("!! kd-main-nav not found"); sys.exit(1)
end = text.find('</nav>', start)
if end == -1:
    print("!! kd-main-nav close not found"); sys.exit(1)
text = text[:end] + "        " + nav_link + "\n    " + text[end:]

for anchor in ('<li><a href="/stats" class="kd-footer-link">ئامارەکان</a></li>',
               '<li><a href="/catalog" class="kd-footer-link">کاتالۆگ</a></li>'):
    idx = text.find(anchor)
    if idx != -1:
        text = text[:idx + len(anchor)] + "\n        " + footer_link + text[idx + len(anchor):]
        break

open(path, "w", encoding="utf-8").write(text)
print("    inserted once")
PY

count_now="$(grep -cF 'href="/parezraw"' "$KD_LAYOUT" || true)"
if [ "$count_now" != "2" ]; then
  echo "!! expected 2 links after insert, found $count_now — restoring duplicate-state backup"
  cp -a "${KD_LAYOUT}.bak-dup-${STAMP}" "$KD_LAYOUT"
  exit 1
fi

echo "==> [4/5] Restarting kurdolphin-production..."
systemctl restart kurdolphin-production.service
sleep 3
kd_code="$(curl -s -o /dev/null -w "%{http_code}" http://127.0.0.1:18087/ || true)"
if [ "$kd_code" != "200" ]; then
  echo "!! kurdolphin unhealthy after restart (HTTP $kd_code) — restoring"
  cp -a "${KD_LAYOUT}.bak-dup-${STAMP}" "$KD_LAYOUT"
  systemctl restart kurdolphin-production.service
  exit 1
fi

echo "==> [5/5] Fixing deploy-remote.sh idempotency check..."
sed -i 's|elif grep -q href=/parezraw "\$KD_LAYOUT"; then|elif grep -qF "href=\\"/parezraw\\"" "$KD_LAYOUT"; then|' /home/deploy/parezraw/deploy/deploy-remote.sh
if grep -q 'grep -qF' /home/deploy/parezraw/deploy/deploy-remote.sh; then
  echo "    deploy script check repaired ✔"
else
  echo "    !! could not patch deploy script — fix manually later"
fi

echo ""
echo "============================================"
echo " NAV FIX COMPLETE"
echo "   Links now: exactly 2 (header + footer)"
echo "   Pre-fix backup: ${KD_LAYOUT}.bak-dup-${STAMP}"
echo "============================================"
