#!/bin/sh
# Issue #30 re-review 74288a16: runtime initialization for the STANDALONE
# deployment (rdgen/Dockerfile + docker-compose.yml). Secrets are injected at
# RUNTIME, so the build-time `manage.py migrate` (which lacked SECRET_KEY and
# targeted the image-internal default SQLite path) was removed; the actual
# mounted database (DATABASE_PATH) is migrated here at container start.
#
# Issue #30 re-review 04dcf086 P2-4: the artifact poller and the web app run as
# SUPERVISED children. If EITHER exits, this script exits non-zero so the
# container restart policy (compose: restart: unless-stopped) brings the whole
# service back — a silently-dead poller would otherwise leave tasks stuck in
# "processing" while the web keeps answering. Liveness is read from /proc
# directly: BusyBox `ps` lacks `-p`, and `kill -0` cannot tell a zombie from a
# live process, so /proc/<pid> existence + the State line (Z = zombie) are used.
set -e

echo "[rdgen-entrypoint] migrating database: ${DATABASE_PATH:-<settings default>}"
python manage.py migrate --noinput

alive() {
  # Return 0 while the pid is running (present in /proc and not a zombie).
  [ -d "/proc/$1" ] || return 1
  ! grep -q "^State:[[:space:]]*Z" "/proc/$1/status" 2>/dev/null
}

echo "[rdgen-entrypoint] starting GitHub artifact poller (interval: ${GITHUB_POLL_INTERVAL:-60}s)"
python manage.py poll_github_artifacts &
POLLER_PID=$!

echo "[rdgen-entrypoint] starting gunicorn"
/home/user/.local/bin/gunicorn -c gunicorn.conf.py rdgen.wsgi:application &
GUNICORN_PID=$!

# Forward termination to both children so `docker stop` / `compose down` shuts
# them down cleanly instead of waiting for the kill timeout.
trap 'kill -TERM "$POLLER_PID" "$GUNICORN_PID" 2>/dev/null; exit 0' TERM INT

while true; do
  if ! alive "$POLLER_PID"; then
    echo "[rdgen-entrypoint] poller exited unexpectedly; stopping container for restart" >&2
    kill -TERM "$GUNICORN_PID" 2>/dev/null
    exit 1
  fi
  if ! alive "$GUNICORN_PID"; then
    echo "[rdgen-entrypoint] gunicorn exited unexpectedly; stopping container for restart" >&2
    kill -TERM "$POLLER_PID" 2>/dev/null
    exit 1
  fi
  sleep 5
done