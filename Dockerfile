# Pinned by multi-arch manifest digest of alpine:latest as of 2026-12-21
# (Issue #30 finding 33). See docs/supply-chain.md for the update mechanism.
FROM alpine@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e

ARG BUILDARCH
WORKDIR /app
RUN apk add --no-cache tzdata
COPY ./${BUILDARCH}/release /app/
VOLUME /app/data

EXPOSE 21114
CMD ["./apimain"]
