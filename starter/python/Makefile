WHEELS = $(wildcard wheels)

help: ## show this
	@grep -hE '^[a-z]+:.*##' $(MAKEFILE_LIST) | sed -E 's/:.*## /\t/' | expand -t 10

build: ## .venv with the libraries from wheels/
	python3 -m venv --system-site-packages .venv
	$(if $(WHEELS),.venv/bin/python -m pip install -q --no-index --find-links wheels -r requirements.txt)
	.venv/bin/python -m compileall -q entry

run: build ## build and start
	./run

test: build ## all tests
	.venv/bin/python -m pytest -q

check: build ## format, lint and types
	ruff format --check entry tests
	ruff check entry tests
	ty check entry tests

fmt: ## format the code
	ruff format entry tests
	ruff check --fix entry tests

vendor: ## fetch the libraries as wheels. Commit wheels/, the build has no network
	rm -rf wheels
	for a in x86_64 aarch64; do python3 -m pip download -q -d wheels --only-binary=:all: --python-version 3.13 \
	  --platform manylinux2014_$$a --platform manylinux_2_17_$$a --platform manylinux_2_28_$$a -r requirements.txt || exit 1; done

clean: ## remove what was built
	rm -rf .venv

.PHONY: help build run test check fmt vendor clean
