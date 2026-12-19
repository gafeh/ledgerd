ARG GO_VERSION=1.27-alpine

FROM golang:${GO_VERSION} AS build
# The official images set GOTOOLCHAIN=local, which makes the build fail
# rather than fetch the version go.mod asks for. Let it fetch.
ENV GOTOOLCHAIN=auto
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/ledgerd ./cmd/ledgerd \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/migrate ./cmd/migrate \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/seed ./cmd/seed \
 && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /out/reconcile ./cmd/reconcile

FROM alpine:3.21
RUN apk add --no-cache ca-certificates \
 && adduser -D -u 10001 ledger
WORKDIR /app
COPY --from=build /out/ /usr/local/bin/
COPY db/migrations /app/db/migrations
USER ledger
ENV PORT=8080
EXPOSE 8080
CMD ["ledgerd"]