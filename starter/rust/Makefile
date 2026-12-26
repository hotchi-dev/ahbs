help: ## show this
	@grep -hE '^[a-z]+:.*##' $(MAKEFILE_LIST) | sed -E 's/:.*## /\t/' | expand -t 10

build: ## an optimised binary in target/release/
	cargo build --release --locked

run: build ## build and start
	./run

test: ## all tests, in parallel
	cargo nextest run

check: ## format and clippy
	cargo fmt --check
	cargo clippy --all-targets -- -D warnings

fmt: ## format the code
	cargo fmt

vendor: ## copy the libraries here. Commit vendor/ and .cargo/, the build has no network
	cargo update --workspace
	mkdir -p .cargo && cargo vendor --locked > .cargo/config.new && mv .cargo/config.new .cargo/config.toml

clean: ## remove what was built
	cargo clean

.PHONY: help build run test check fmt vendor clean
