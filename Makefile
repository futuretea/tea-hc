BINARY := tea-hc
DIST_DIR := dist

.PHONY: web build build-headless build-linux-headless test test-headless check

web:
	cd web && pnpm build

build: web
	go build -o $(BINARY) ./cmd/tea-hc

build-headless:
	CGO_ENABLED=0 go build -tags headless -trimpath -ldflags="-s -w" -o $(BINARY)-headless ./cmd/tea-hc

build-linux-headless:
	mkdir -p $(DIST_DIR)
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -tags headless -trimpath -ldflags="-s -w" -o $(DIST_DIR)/$(BINARY)-linux-amd64 ./cmd/tea-hc
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags headless -trimpath -ldflags="-s -w" -o $(DIST_DIR)/$(BINARY)-linux-arm64 ./cmd/tea-hc

test:
	go vet ./...
	go test -race ./...

test-headless:
	go vet -tags headless ./...
	go test -tags headless -race ./cmd/tea-hc ./internal/cli/...

check: test test-headless
	tea-guard check --all
	tea-guard test
