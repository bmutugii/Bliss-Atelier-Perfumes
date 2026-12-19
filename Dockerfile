FROM golang:1.27.5@sha256:6d027efad34ec364b07fab03a7e27202f8be911509c6145fd7c35cdc5f251f3c AS templ
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
RUN go install github.com/a-h/templ/cmd/templ@v0.3.1100
COPY web ./web
RUN cd web && templ generate --watch=false

FROM golang:1.27.5@sha256:6d027efad34ec364b07fab03a7e27202f8be911509c6145fd7c35cdc5f251f3c AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download && go mod verify
COPY --from=templ /src/web ./web
COPY cmd ./cmd
COPY internal ./internal
RUN CGO_ENABLED=0 go build -mod=readonly -trimpath -ldflags="-s -w" -o /out/ ./cmd/api ./cmd/worker ./cmd/migrate ./cmd/devstack ./cmd/web ./cmd/fakeprovider ./cmd/probe ./cmd/stock

FROM scratch AS runtime
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=build /out/ /app/
USER 10001:10001
EXPOSE 5001 8080
ENTRYPOINT ["/app/api"]
