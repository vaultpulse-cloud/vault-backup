FROM node:22-alpine AS frontend
WORKDIR /app/frontend
COPY frontend/package*.json ./
RUN npm ci --no-audit --no-fund
COPY frontend/ ./
ENV NEXT_PUBLIC_API_URL=/api/v1
ENV NEXT_TELEMETRY_DISABLED=1
RUN npm run build

FROM golang:1.27-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o server ./cmd/server

FROM alpine:3.20
RUN apk add --no-cache ca-certificates tzdata git git-lfs && \
    addgroup -S app && adduser -S -G app app
WORKDIR /app
COPY --from=builder /app/server /app/server
COPY --from=frontend /app/frontend/out /app/public
COPY LICENSE NOTICE /app/
COPY LICENSES /app/LICENSES
ENV PUBLIC_DIR=/app/public
USER app
EXPOSE 8080
ENTRYPOINT ["/app/server"]
