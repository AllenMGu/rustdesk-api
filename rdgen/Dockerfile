# Pinned by multi-arch manifest digest (Issue #30 finding 33).
FROM python:3.13-alpine@sha256:2dafa4c95926379dcc636436837cce19e084c7c42cf65f141e011529febca06e

RUN adduser -D user

WORKDIR /opt/rdgen

COPY --chown=user:user . .
USER user

# Issue #30 re-review 74288a16: NO build-time `manage.py migrate`. Secrets are
# injected at runtime and the real database is a mounted volume (DATABASE_PATH)
# that the build cannot see; entrypoint.sh migrates it at container start.
RUN pip install --no-cache-dir -r requirements.txt

ENV PYTHONUNBUFFERED=1

EXPOSE 8000

HEALTHCHECK --interval=30s --timeout=5s --retries=3 CMD wget --spider 0.0.0.0:8000

# Via /bin/sh so it works regardless of the file mode in the build context.
CMD ["/bin/sh", "/opt/rdgen/entrypoint.sh"]
