# Build: docker build -f deploy/Dockerfile -t epoch-ledger-guard .
FROM golang:1.26-bookworm AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=1 go build -trimpath -ldflags="-s -w" -o /out/ ./cmd/guardd ./cmd/guardctl \
 && mkdir -p /out/data

# glibc only: no shell, no package manager, runs as an unprivileged user.
FROM gcr.io/distroless/base-debian12:nonroot
COPY --from=build /out/guardd /out/guardctl /usr/local/bin/
COPY --from=build --chown=nonroot:nonroot /out/data /data
VOLUME /data
WORKDIR /data
EXPOSE 8787
ENTRYPOINT ["/usr/local/bin/guardd"]
CMD ["-config", "/etc/guard/guard.json"]
