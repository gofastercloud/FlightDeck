.PHONY: build test install build-pi site clean

BIN ?= bsq
LOCAL_BIN ?= $(HOME)/.local/bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

build:
	go build -ldflags="-s -w -X main.Version=$(VERSION)" -o $(BIN) ./cmd/bsq

test:
	go test -v ./...

install: build
	mkdir -p $(LOCAL_BIN)
	rm -f $(LOCAL_BIN)/$(notdir $(BIN))
	install -m 755 $(BIN) $(LOCAL_BIN)/$(notdir $(BIN))
	$(LOCAL_BIN)/$(notdir $(BIN)) install --bin $(LOCAL_BIN)/$(notdir $(BIN))

build-pi:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w -X main.Version=$(VERSION)" -o dist/bsq-linux-arm64 ./cmd/bsq

site:
	go run ./cmd/sitegen --root . --site site --out _site

clean:
	rm -rf $(BIN) dist _site
