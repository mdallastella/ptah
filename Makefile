BINARY  := ptah
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

# libpipewire and libsndfile are reached through cgo.
export CGO_ENABLED := 1
# PipeWire >= 1.x puts -fno-strict-overflow in its pkg-config cflags; its
# inline headers rely on it, but it is not on cgo's flag allowlist.
export CGO_CFLAGS_ALLOW := -fno-strict-overflow

.PHONY: build test test-integration lint fmt clean

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY) ./cmd/ptah

test:
	go test -race ./...

# Needs a running PipeWire; never run in CI.
test-integration:
	go test -race -tags integration -count=1 ./...

lint:
	golangci-lint run ./...

fmt:
	gofmt -w .

clean:
	rm -rf bin dist
