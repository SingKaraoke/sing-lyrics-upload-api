# Self-contained build: sing-lyrics-pkg is fetched as a normal Go module
# dependency (see go.mod) - no sibling repo needed in the build context.
FROM golang:latest AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/upload-api ./cmd/server

FROM gcr.io/distroless/base-debian12
COPY --from=build /out/upload-api /usr/local/bin/upload-api
EXPOSE 8081
ENTRYPOINT ["/usr/local/bin/upload-api"]
