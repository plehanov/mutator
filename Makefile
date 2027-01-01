GO ?= go
export GOMAXPROCS ?= 1

.PHONY: build test-tools test test-python race vet check install dist

build:
	CGO_ENABLED=0 $(GO) build -p 1 -trimpath -ldflags="-s -w" -o bin/mutator ./cmd/mutator

test-tools: build
	CGO_ENABLED=0 $(GO) build -p 1 -trimpath -ldflags="-s -w" -o bin/fixture ./cmd/fixture

test:
	$(GO) test -p 1 ./...

test-python:
	python3 -m unittest discover -s tests -p 'test_*.py'

race:
	CGO_ENABLED=1 $(GO) test -race -p 1 ./...

vet:
	$(GO) vet -p 1 ./...

check: test test-python vet

install: build
	bash scripts/install.sh

dist: build
	bash scripts/package.sh
