help: ## show this
	@grep -hE '^[a-z]+:.*##' $(MAKEFILE_LIST) | sed -E 's/:.*## /\t/' | expand -t 10

build: ## a static binary in bin/
	CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o bin/entry .

run: build ## build and start
	./run

test: ## all tests, with the race detector
	go test -race ./...

check: ## format, vet and staticcheck
	@test -z "$$(gofmt -l $$(git ls-files -co --exclude-standard '*.go' ':!vendor'))" || { echo 'run make fmt'; exit 1; }
	go vet ./...
	staticcheck ./...

fmt: ## format the code
	gofmt -w $$(git ls-files -co --exclude-standard '*.go' ':!vendor')

vendor: ## copy the libraries here. Commit vendor/, the build has no network
	go mod tidy && go mod vendor

clean: ## remove what was built
	rm -rf bin

.PHONY: help build run test check fmt vendor clean
