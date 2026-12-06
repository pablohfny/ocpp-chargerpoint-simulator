#!/bin/sh
# Paradev workspace setup: copy gitignored local files from the main checkout.
# Dev/test files only; never prod env files or signing keys. Safe to re-run.
set -e
[ "$SUPERSET_ENV" = "cloud" ] && exit 0
[ -n "$SUPERSET_ROOT_PATH" ] || { echo "SUPERSET_ROOT_PATH not set"; exit 1; }
for f in \
  .env \
; do
  src="$SUPERSET_ROOT_PATH/$f"
  if [ -f "$src" ] && [ ! -e "$f" ]; then
    mkdir -p "$(dirname "$f")" && cp "$src" "$f" && echo "copied $f"
  fi
done
