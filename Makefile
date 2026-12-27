GO ?= go
# What is left uncovered is mostly failures of git and the file system.
COVER_MIN ?= 85
export GOWORK := off

.DEFAULT_GOAL := help
.PHONY: help fmt fmt-check tidy vet fix test integration cover check install clean

help: ## List targets
	@awk 'BEGIN { FS = ":.*## " } /^[a-z-]+:.*## / { printf "  %-12s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

fmt: ## Format Go files
	gofmt -w .

fmt-check: ## Check formatting
	@test -z "$$(gofmt -l .)"

tidy: ## Fail if go.mod or go.sum need tidying
	$(GO) mod tidy -diff

vet: ## Run go vet
	$(GO) vet ./...
	$(GO) vet -tags=integration ./...

fix: ## Fail if go fix would change a file (the CI gate)
	@out=$$($(GO) fix -diff ./...) || exit 1; if [ -n "$$out" ]; then printf '%s\n' "$$out"; exit 1; fi

test: ## Run the tests
	$(GO) test -count=1 ./...

integration: ## Test deployments on a disposable systemd host in Docker
	GO="$(GO)" ./scripts/integration.sh

cover: ## Run shuffled race tests and check coverage against COVER_MIN percent
	$(GO) test -race -shuffle=on -count=1 -coverprofile=coverage.out ./...
	@$(GO) tool cover -func=coverage.out | awk -v min="$(COVER_MIN)" '/^total:/ { print; exit ($$NF+0 < min) }'

check: fmt-check tidy vet fix cover ## Run the same checks as CI

install: ## Install tug into GOBIN
	$(GO) install .

clean: ## Remove files created by cover
	rm -f coverage.out
