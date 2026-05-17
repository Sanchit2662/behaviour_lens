# ── Stage 1: Build the React frontend ────────────────────────────────────────
# The Go binary embeds the frontend via go:embed, so we must build it first.
FROM node:20-alpine AS frontend

WORKDIR /workspace

# Pre-create the output directory that vite.config.js points to
RUN mkdir -p Backend/cmd/server/ui

COPY Frontend/package*.json Frontend/
WORKDIR /workspace/Frontend
RUN npm ci
COPY Frontend/ ./
# vite.config.js: outDir = "../Backend/cmd/server/ui"
RUN npm run build


# ── Stage 2: Build the Go binary ──────────────────────────────────────────────
FROM golang:1.23-alpine AS gobuilder

WORKDIR /workspace/Backend

COPY Backend/go.mod Backend/go.sum ./
RUN go mod download

COPY Backend/ ./

# Overlay the real frontend build on the placeholder ui/index.html
COPY --from=frontend /workspace/Backend/cmd/server/ui ./cmd/server/ui

RUN CGO_ENABLED=0 GOOS=linux go build \
    -trimpath \
    -ldflags="-s -w" \
    -o server ./cmd/server


# ── Stage 3: Minimal production image ─────────────────────────────────────────
FROM alpine:3.19

RUN apk add --no-cache ca-certificates tzdata wget
RUN addgroup -S app && adduser -S app -G app

WORKDIR /home/app
COPY --from=gobuilder /workspace/Backend/server .

USER app

EXPOSE 8080

HEALTHCHECK --interval=15s --timeout=5s --start-period=10s --retries=3 \
    CMD wget -qO- http://localhost:8080/health || exit 1

CMD ["./server"]
