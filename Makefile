BINARY := tea-hc
DIST_DIR := dist
VERSION ?= 0.1.0
LDFLAGS := -s -w -X main.appVersion=$(VERSION)

.PHONY: web build build-headless build-linux-headless build-darwin-headless skill-zip test test-headless check

web:
	cd web && pnpm build

build: web
	GOWORK=off go build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY) ./cmd/tea-hc

build-headless:
	GOWORK=off CGO_ENABLED=0 go build -tags headless -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY)-headless ./cmd/tea-hc

build-linux-headless:
	mkdir -p $(DIST_DIR)
	GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -tags headless -trimpath -ldflags="$(LDFLAGS)" -o $(DIST_DIR)/$(BINARY)-linux-amd64 ./cmd/tea-hc
	GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -tags headless -trimpath -ldflags="$(LDFLAGS)" -o $(DIST_DIR)/$(BINARY)-linux-arm64 ./cmd/tea-hc

build-darwin-headless:
	mkdir -p $(DIST_DIR)
	GOWORK=off CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 go build -tags headless -trimpath -ldflags="$(LDFLAGS)" -o $(DIST_DIR)/$(BINARY)-darwin-arm64-headless ./cmd/tea-hc

skill-zip:
	mkdir -p $(DIST_DIR)
	rm -f $(DIST_DIR)/tea-hc-skill.zip
	cd skills && zip -q -r ../$(DIST_DIR)/tea-hc-skill.zip tea-hc

test:
	GOWORK=off go vet ./...
	GOWORK=off go test -race ./...

test-headless:
	GOWORK=off go vet -tags headless ./cmd/tea-hc ./internal/...
	GOWORK=off go test -tags headless -race ./cmd/tea-hc ./internal/cli/...

check: test test-headless
	sh -n scripts/install.sh
	tea-guard check --all
	tea-guard test
