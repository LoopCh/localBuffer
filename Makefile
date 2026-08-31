BINARY  := localbuffer
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/LoopCh/localBuffer/internal/server.Version=$(VERSION)
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64

.PHONY: help
help: ## Show this help
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | \
		awk 'BEGIN{FS=":.*?## "}{printf "  \033[36m%-12s\033[0m %s\n", $$1, $$2}'

.PHONY: build
build: ## Build the binary (UI included)
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o $(BINARY) .

.PHONY: run
run: ## Run on :8080 with data in ./data
	go run . -addr :8080 -data ./data

.PHONY: dev
dev: ## Run with the UI served from web/ so edits need no rebuild
	go run . -addr :8080 -data ./data -web ./web

.PHONY: test
test: ## Run the test suite
	go test ./...

.PHONY: check
check: ## Vet, format check and test
	gofmt -l . | tee /dev/stderr | (! read)
	go vet ./...
	go test -race ./...

.PHONY: install
install: build ## Install as a systemd service (needs root)
	./deploy/install.sh

.PHONY: docker
docker: ## Build the container image
	docker build --build-arg VERSION=$(VERSION) -t $(BINARY):$(VERSION) -t $(BINARY):latest .

.PHONY: up
up: ## Start with docker compose
	docker compose up -d --build

.PHONY: down
down: ## Stop the docker compose stack
	docker compose down

.PHONY: release
release: ## Cross-compile into dist/
	@rm -rf dist && mkdir -p dist
	@for platform in $(PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; \
		ext=""; [ "$$os" = windows ] && ext=".exe"; \
		echo "  $$os/$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath \
			-ldflags "$(LDFLAGS)" -o dist/$(BINARY)-$$os-$$arch$$ext . || exit 1; \
	done
	@ls -la dist

.PHONY: clean
clean: ## Remove build output
	rm -rf $(BINARY) dist
