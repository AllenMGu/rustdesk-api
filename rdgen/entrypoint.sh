#!/bin/sh
# Issue #30 re-review 74288a16: runtime initialization for the STANDALONE
# deployment (rdgen/Dockerfile + docker-compose.yml). Secrets are injected at
# RUNTIME, so the previous build-time `manage.py migrate` both lacked SECRET_KEY
# (settings raises ImproperlyConfigured without it) and targeted the
# image-internal default SQLite path instead of the mounted DATABASE_PATH
# volume — the runtime database was never migrated. Migrate the actual mounted
# database at container start, then launch the GitHub artifact poller (the same
# loop Full-S6 runs as its rdgen-poller service) and the web app.
set -e

echo "[rdgen-entrypoint] migrating database: ${DATABASE_PATH:-<settings default>}"
python manage.py migrate --noinput

echo "[rdgen-entrypoint] starting GitHub artifact poller (interval: ${GITHUB_POLL_INTERVAL:-60}s)"
python manage.py poll_github_artifacts &

echo "[rdgen-entrypoint] starting gunicorn"
exec /home/user/.local/bin/gunicorn -c gunicorn.conf.py rdgen.wsgi:application