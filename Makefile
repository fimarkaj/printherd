# printherd build targets. Run from the repository root.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: test build-pi run-sim clean

## test: go vet, then every test with the race detector
test:
	go vet ./...
	go test -race ./...

## build-pi: static linux/arm64 binary for the Raspberry Pi 5, written to dist/
build-pi:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/printherd ./cmd/printherd

## run-sim: 10 simulated printers, dirs under ./devdata, dashboard on :8080
run-sim:
	go run ./cmd/printherd -sim 10 -settings-dir ./devdata/settings -library-dir ./devdata/library -staging-dir ./devdata/staging

clean:
	rm -rf dist
