.PHONY: build test install build-pi clean

BIN ?= flightdeck
LOCAL_BIN ?= $(HOME)/.local/bin

build:
	go build -o $(BIN) ./cmd/flightdeck

test:
	go test -v ./...

install: build
	mkdir -p $(LOCAL_BIN)
	cp $(BIN) $(LOCAL_BIN)/$(BIN)
	$(LOCAL_BIN)/$(BIN) install --bin $(LOCAL_BIN)/$(BIN)

build-pi:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o dist/flightdeck-linux-arm64 ./cmd/flightdeck

clean:
	rm -rf $(BIN) dist
