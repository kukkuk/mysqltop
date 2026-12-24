VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMPOSE := docker compose -f test/integration/docker-compose.yml

.PHONY: build test lint integration integration-down clean

# A fully static Linux binary: no libc, no MySQL client library.
build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/mysqltop ./cmd/mysqltop

test:
	go test ./...

lint:
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed on:"; gofmt -l .; exit 1)
	go vet -tags integration ./...
	@if command -v golangci-lint >/dev/null; then golangci-lint run --build-tags integration; \
	else echo "golangci-lint not installed; ran gofmt and go vet only"; fi

# Runs the client against MySQL 5.7, 8.0 and 8.4 containers.
integration:
	$(COMPOSE) run --rm tests

integration-down:
	$(COMPOSE) down -v

clean:
	rm -rf bin
