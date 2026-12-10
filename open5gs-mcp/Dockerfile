FROM golang:1.27.3-bookworm AS build

ENV GOTOOLCHAIN=local
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY *.go ./
RUN CGO_ENABLED=0 go test ./...
RUN CGO_ENABLED=0 go build -trimpath -o /out/open5gs-mcp .

FROM scratch
ARG MCP_GIT_SHA
LABEL org.opencontainers.image.revision="${MCP_GIT_SHA}"
COPY --from=build /out/open5gs-mcp /open5gs-mcp
USER 65532:65532
ENV MCP_VERSION=v1
EXPOSE 8765
ENTRYPOINT ["/open5gs-mcp"]
CMD ["-http", "0.0.0.0:8765"]
