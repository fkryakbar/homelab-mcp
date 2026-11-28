FROM golang:1.26-bookworm AS build

WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY cmd/ ./cmd/
COPY internal/ ./internal/
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/homelab-mcp ./cmd/homelab-mcp

FROM scratch

COPY --from=build /out/homelab-mcp /homelab-mcp
ENV HOMELAB_LISTEN_ADDR=0.0.0.0:8080
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/homelab-mcp"]
