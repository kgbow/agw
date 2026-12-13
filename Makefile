GO ?= $(shell which go 2>/dev/null || echo $(HOME)/.local/go/bin/go)
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test build-linux-amd64 build-linux-arm64 clean

build:
	$(GO) build -ldflags "$(LDFLAGS)" -o agw .

test:
	$(GO) test -v ./...

build-linux-amd64:
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -ldflags "$(LDFLAGS)" -o dist/agw-linux-amd64 .

build-linux-arm64:
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 $(GO) build -ldflags "$(LDFLAGS)" -o dist/agw-linux-arm64 .

clean:
	rm -rf agw dist
