# galah - family photo frame backend
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: build build-linux test vet run clean

build: ## native binary in ./bin/galah
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/galah ./cmd/galah

build-linux: ## static Debian 13 amd64 binary in ./bin/galah-linux-amd64
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/galah-linux-amd64 ./cmd/galah

test:
	go vet ./...
	go test ./...

# Local run with a throw-away data dir; admin UI at http://127.0.0.1:8080/admin
run:
	mkdir -p data
	GALAH_DATA_DIR=$(CURDIR)/data GALAH_LISTEN=127.0.0.1:8080 go run ./cmd/galah

clean:
	rm -rf bin data
