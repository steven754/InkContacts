GO ?= go
BIN := inkcontacts

.PHONY: build test vet run build-linux-amd64 build-linux-arm64 clean

build:
	$(GO) build -o $(BIN) ./cmd/inkcontacts

test:
	$(GO) test ./...

vet:
	$(GO) vet ./...

run:
	$(GO) run ./cmd/inkcontacts

build-linux-amd64:
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GO) build -o $(BIN)-linux-amd64 ./cmd/inkcontacts

build-linux-arm64:
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -o $(BIN)-linux-arm64 ./cmd/inkcontacts

clean:
	rm -f $(BIN) $(BIN)-linux-amd64 $(BIN)-linux-arm64
