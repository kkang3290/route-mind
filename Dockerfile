FROM node:24.14.1-alpine AS frontend
WORKDIR /src/web
COPY web/package.json web/package-lock.json web/.npmrc ./
RUN npm ci --ignore-scripts
COPY web/ ./
RUN npm run build

FROM golang:1.26.12-alpine AS go-base
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY cmd ./cmd
COPY internal ./internal
COPY pkg ./pkg
COPY migrations ./migrations

# The migration target does not depend on Node or generated console assets.
FROM go-base AS migration-build
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/migrate ./cmd/migrate

FROM go-base AS application-build
COPY --from=frontend /src/internal/webui/dist ./internal/webui/dist
RUN CGO_ENABLED=0 go build -tags=console -trimpath -ldflags='-s -w' -o /out/route-mind ./cmd/route-mind

FROM gcr.io/distroless/static-debian12:nonroot AS migration
COPY --from=migration-build /out/migrate /app/migrate
ENTRYPOINT ["/app/migrate"]
CMD ["status"]

FROM gcr.io/distroless/static-debian12:nonroot AS runtime
WORKDIR /app
COPY --from=application-build /out/route-mind /app/route-mind
COPY configs/providers.example.yaml /app/config.yaml
EXPOSE 8000
ENTRYPOINT ["/app/route-mind"]
CMD ["serve", "-conf", "/app/config.yaml"]
