FROM golang:1.24-bookworm AS api-build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=1 go build -trimpath -ldflags='-s -w' -o /profile-api .

FROM debian:trixie-slim
RUN groupadd --system profileapi \
    && useradd --system --gid profileapi --no-create-home --shell /usr/sbin/nologin profileapi \
    && install -d -o profileapi -g profileapi /var/lib/profile-api
COPY --from=api-build /profile-api /usr/local/bin/profile-api
USER profileapi
EXPOSE 8787
ENTRYPOINT ["/usr/local/bin/profile-api"]
