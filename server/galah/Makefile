# galah - family photo frame backend
ROOT := $(abspath $(dir $(lastword $(MAKEFILE_LIST)))/../..)
GUARD := $(ROOT)/firmware/scripts/main-guard.sh
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: main-guard build build-linux test vet run clean

main-guard:
	@if [ "$${WEATHER_TEST_BUILD:-0}" = "1" ]; then \
		echo "refusing: test builds are not allowed for galah server builds" >&2; exit 1; \
	fi
	@$(GUARD) "$(ROOT)" HEAD

build: main-guard ## native binary in ./bin/galah
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/galah ./cmd/galah

build-linux: main-guard ## static Debian 13 amd64 binary in ./bin/galah-linux-amd64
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
