# syntax=docker/dockerfile:1

FROM node:22-slim AS web-builder
WORKDIR /src/web
COPY web/package.json web/package-lock.json* ./
RUN npm ci || npm install
COPY web/ ./
RUN npm run build

FROM golang:1.24-bookworm AS go-builder
ENV GOTOOLCHAIN=auto
ENV CGO_ENABLED=0
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN go build -trimpath -ldflags="-s -w" -o /out/9crewd ./cmd/9crewd

FROM python:3.12-slim AS runtime
WORKDIR /app
COPY --from=go-builder /out/9crewd /app/9crewd
COPY --from=web-builder /src/web/dist /app/web/dist
COPY sidecar/ /app/sidecar/
COPY .kiro/ /app/.kiro/
COPY scripts/docker-entrypoint.sh /app/docker-entrypoint.sh
RUN chmod +x /app/9crewd /app/docker-entrypoint.sh

ENV PORT=8080
ENV NINECREW_9P_SOCK=/tmp/9crew-9p.sock
ENV NINECREW_FORECAST_SOCK=/tmp/9crew-forecast.sock
ENV NINECREW_DB=/tmp/9crew.db
ENV NINECREW_WEB_DIR=/app/web/dist
ENV NINECREW_KIRO_DIR=/app/.kiro

EXPOSE 8080
CMD ["/app/docker-entrypoint.sh"]
