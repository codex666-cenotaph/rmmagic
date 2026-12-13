FROM golang:1.27-alpine AS builder

WORKDIR /build

# Copy workspace and modules first for layer caching. Every module listed
# in go.work must be present for the build, even ones this binary does not
# import (the mcp module ships the standalone MCP server).
COPY go.work go.work.sum* ./
COPY shared/ ./shared/
COPY server/ ./server/
COPY agent/ ./agent/
COPY mcp/ ./mcp/
COPY collector/ ./collector/

# The build's version (docs/RELEASING.md), stamped into the server — shown
# in the portal, GET /api/v1/version — and into the bundled agents below.
ARG AGENT_VERSION=0.0.0-dev
ARG AGENT_COMMIT=unknown
RUN CGO_ENABLED=0 go build \
      -ldflags "-X github.com/codex666-cenotaph/rmmagic/shared/version.Version=$AGENT_VERSION -X github.com/codex666-cenotaph/rmmagic/shared/version.Commit=$AGENT_COMMIT" \
      -o /app/rmmserver ./server/cmd/rmmserver

# Bundle the agent built from this same source. On startup the server signs
# these with RMM_UPDATE_SIGNING_KEY and registers them as releases, so every
# deploy makes its matching agent downloadable and ready to roll out.
# TRUSTED_UPDATE_KEYS is the *public* key agents accept updates from (not a
# secret); deploy.sh derives it from the signing key. Without it the agents
# refuse all updates and the server will not register them.
ARG TRUSTED_UPDATE_KEYS=
ARG AGENT_TARGETS="linux/amd64 linux/arm64 windows/amd64"
RUN set -eu; mkdir -p /app/agents; \
    VPKG=github.com/codex666-cenotaph/rmmagic/shared/version; \
    UPKG=github.com/codex666-cenotaph/rmmagic/agent/internal/update; \
    LDFLAGS="-s -w -X $VPKG.Version=$AGENT_VERSION -X $VPKG.Commit=$AGENT_COMMIT"; \
    if [ -n "$TRUSTED_UPDATE_KEYS" ]; then LDFLAGS="$LDFLAGS -X $UPKG.TrustedKeysB64=$TRUSTED_UPDATE_KEYS"; fi; \
    files=""; \
    for t in $AGENT_TARGETS; do \
      os="${t%/*}"; arch="${t#*/}"; ext=""; \
      if [ "$os" = windows ]; then ext=".exe"; fi; \
      f="rmmagent-$os-$arch$ext"; \
      echo "building $f ($AGENT_VERSION)"; \
      (cd agent && CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
        go build -trimpath -ldflags "$LDFLAGS" -o "/app/agents/$f" ./cmd/rmmagent); \
      files="$files${files:+,}{\"file\":\"$f\",\"os\":\"$os\",\"arch\":\"$arch\"}"; \
    done; \
    printf '{"version":"%s","commit":"%s","trusted_keys":"%s","files":[%s]}\n' \
      "$AGENT_VERSION" "$AGENT_COMMIT" "$TRUSTED_UPDATE_KEYS" "$files" > /app/agents/manifest.json; \
    cat /app/agents/manifest.json

# Optional Authenticode signing of the Windows agent with a code-signing
# certificate in Azure Key Vault (agent/packaging/sign-windows.sh). Must run
# before the server computes the update hash/signature at startup, since it
# changes the .exe bytes. Identifiers are build args (they also key the layer
# cache, so turning signing on rebuilds this step); the client secret is a
# BuildKit secret and never lands in an image layer. Java/jsign are only
# installed when signing is configured.
ARG CODESIGN_AZURE_VAULT=
ARG CODESIGN_AZURE_CERT=
ARG CODESIGN_AZURE_TENANT_ID=
ARG CODESIGN_AZURE_CLIENT_ID=
ARG CODESIGN_TSA_URL=
ARG CODESIGN_URL=
ARG JSIGN_VERSION=7.6
ARG JSIGN_SHA256=6cf58aa080e7ff82656f320cff8d4a3bff30408df8766806dcba3740dd839fa5
RUN --mount=type=secret,id=codesign_client_secret,required=false \
    set -eu; \
    if [ -n "$CODESIGN_AZURE_VAULT" ]; then \
      apk add --no-cache curl >/dev/null; \
      apk add --no-cache openjdk21-jre-headless >/dev/null 2>&1 \
        || apk add --no-cache openjdk17-jre-headless >/dev/null; \
      curl -fsSL -o /tmp/jsign.jar "https://repo1.maven.org/maven2/net/jsign/jsign/${JSIGN_VERSION}/jsign-${JSIGN_VERSION}.jar"; \
      echo "${JSIGN_SHA256}  /tmp/jsign.jar" | sha256sum -c -; \
      JSIGN_JAR=/tmp/jsign.jar \
      CODESIGN_AZURE_CLIENT_SECRET_FILE=/run/secrets/codesign_client_secret \
        sh agent/packaging/sign-windows.sh /app/agents/*.exe; \
      rm -f /tmp/jsign.jar; \
    else \
      echo "Windows code signing not configured; agent left unsigned"; \
    fi

# Install golang-migrate for the entrypoint
RUN apk add --no-cache curl && \
    ARCH=$(uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/') && \
    curl -fsSL "https://github.com/golang-migrate/migrate/releases/download/v4.20.1/migrate.linux-${ARCH}.tar.gz" | tar -xz -C /usr/local/bin migrate

FROM alpine:3.25

RUN apk add --no-cache ca-certificates tzdata && \
    adduser -D -u 1000 rmm

COPY --from=builder /app/rmmserver /app/rmmserver
COPY --from=builder /usr/local/bin/migrate /usr/local/bin/migrate
COPY --from=builder /app/agents/ /app/agents/
COPY server/migrations/ /app/migrations/
COPY server/docker-entrypoint.sh /app/docker-entrypoint.sh

RUN chmod +x /app/docker-entrypoint.sh && \
    chown -R rmm:rmm /app

USER rmm
EXPOSE 8080

HEALTHCHECK --interval=10s --timeout=3s --start-period=15s \
  CMD wget -qO- http://127.0.0.1:8080/healthz || exit 1

ENTRYPOINT ["/app/docker-entrypoint.sh"]
CMD ["--roles=api,gateway,worker"]
