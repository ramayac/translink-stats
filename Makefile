.PHONY: help build test lint vuln docker clean

help: ## Display this help message
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n\nTargets:\n"} /^[a-zA-Z_-]+:.*?##/ { printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

build: ## Build the binary
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o translink-stats .

test: ## Run unit tests
	go test -v ./...

lint: ## Run linter (go vet)
	go vet ./...

vuln: ## Run vulnerability check
	govulncheck ./...

docker: ## Build Docker image
	docker build -t translink-stats:local .

clean: ## Remove build artifacts and temporary files
	rm -f translink-stats coverage.out
