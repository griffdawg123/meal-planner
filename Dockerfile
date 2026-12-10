# Builds a container image for self-hosting. See docs/self-hosting.md.
#
#   docker build -t meal-planner .

FROM golang:1.27.1 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# The SQLite driver is pure Go, so the binary is static and needs no C library.
RUN CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o /out/meal-planner ./cmd/meal-planner \
    && mkdir -p -m 700 /out/rootfs/data

# The distroless "nonroot" image has no shell or package manager and runs as UID 65532.
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/meal-planner /usr/local/bin/meal-planner
# The database directory is owned by the program's user and closed to everyone else, so the
# database inside stays private even though the program creates it with mode 644.
COPY --from=build --chown=65532:65532 /out/rootfs/ /
VOLUME /data
ENTRYPOINT ["/usr/local/bin/meal-planner", "-db", "/data/meal-planner.db"]
