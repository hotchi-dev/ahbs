LIBS = $(wildcard vendor/node_modules.tgz)

help: ## show this
	@grep -hE '^[a-z]+:.*##' $(MAKEFILE_LIST) | sed -E 's/:.*## /\t/' | expand -t 10

build: libs ## one file with a source map in dist/. Bun runs it, or node with --target=node
	bun build src/main.ts --target=bun --outdir dist --sourcemap=linked

libs: # unpacks what make vendor has packed
	$(if $(LIBS),[ -d node_modules ] || tar -xzf $(LIBS))

run: build ## build and start
	./run

test: libs ## all tests
	bun test

check: libs ## types
	tsc

fmt: ## nothing is set up for this. Pick a formatter if you want one
	@true

vendor: ## fetch the libraries of package.json. Commit vendor/, the build has no network
	bun install && mkdir -p vendor && tar -czf vendor/node_modules.tgz node_modules

clean: ## remove what was built
	rm -rf dist

.PHONY: help build run test check fmt vendor clean libs
