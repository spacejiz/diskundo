VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build test install clean

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/diskundo ./cmd/diskundo

test:
	go vet ./...
	go test -race ./...

install:
	go install -trimpath -ldflags "$(LDFLAGS)" ./cmd/diskundo

clean:
	rm -rf bin dist
