APP_NAME       := zkwatch
BINARY         ?= $(APP_NAME)
GO             ?= go
GOLANGCI_LINT  ?= golangci-lint
DOCKER         ?= docker
DOCKER_COMPOSE ?= docker compose
IMAGE_NAME     ?= $(APP_NAME)
IMAGE_TAG      ?= latest
CONF           ?= .zkwatch.yaml
LDFLAGS        ?= -s -w

.DEFAULT_GOAL := help

.PHONY: help build run test coverage fmt vet lint tidy check clean \
	docker-build up down logs

help: ## Show this help message
	@awk 'BEGIN {FS = ":.*##"; printf "Usage:\n  make \033[36m<target>\033[0m\n\nTargets:\n"} /^[a-zA-Z0-9_-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## Build the binary
	$(GO) build -trimpath -ldflags="$(LDFLAGS)" -o $(BINARY) .

run: ## Run the application locally
	$(GO) run . --conf $(CONF)

test: ## Run tests with race detector
	$(GO) test -v -race ./...

coverage: ## Run tests and display coverage summary
	$(GO) test -race -coverprofile=coverage.out ./...
	$(GO) tool cover -func=coverage.out

fmt: ## Format Go source files
	$(GO) fmt ./...

vet: ## Run go vet
	$(GO) vet ./...

lint: ## Run golangci-lint
	@command -v $(GOLANGCI_LINT) >/dev/null 2>&1 || { echo "Error: $(GOLANGCI_LINT) is not installed"; exit 1; }
	$(GOLANGCI_LINT) run ./...

tidy: ## Tidy and verify Go module dependencies
	$(GO) mod tidy
	$(GO) mod verify

check: fmt vet lint test ## Run format, vet, lint, and tests

clean: ## Remove build and coverage artifacts
	rm -f $(BINARY) coverage.out *.test

docker-build: ## Build the Docker image
	$(DOCKER) build -t $(IMAGE_NAME):$(IMAGE_TAG) .

up: ## Start services with Docker Compose
	$(DOCKER_COMPOSE) up -d --build

down: ## Stop services with Docker Compose
	$(DOCKER_COMPOSE) down

logs: ## Follow Docker Compose logs
	$(DOCKER_COMPOSE) logs -f
