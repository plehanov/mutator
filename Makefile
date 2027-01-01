GO ?= go
export GOMAXPROCS ?= 1
MUTATOR ?= $(dir $(abspath $(lastword $(MAKEFILE_LIST))))bin/mutator
WORKSPACE ?=
ENGINE_CONFIG ?=
MUTANTS ?=
RUN ?=
NOTIFY_CONFIG ?=
NO_NOTIFY ?=
WAIT_TIMEOUT_SEC ?= 86400
NOTIFY_ARG = $(if $(strip $(NOTIFY_CONFIG)),--notify "$(NOTIFY_CONFIG)",$(if $(filter 1,$(NO_NOTIFY)),--no-notify,))

.PHONY: build test-tools test test-python race vet check install dist
.PHONY: help mutation-validate mutation-prepare mutation-run mutation-background mutation-status mutation-wait mutation-notify
.PHONY: require-mutation require-run require-notification require-mutator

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

help:
	@printf '%s\n' \
	  'make build / check / race / install / dist' \
	  'make mutation-run WORKSPACE=/srv/checks ENGINE_CONFIG=/srv/project/engine.json MUTANTS=change-a,change-b' \
	  'make mutation-background WORKSPACE=... ENGINE_CONFIG=... MUTANTS=... NOTIFY_CONFIG=/srv/client/notify.json' \
	  'make mutation-status WORKSPACE=... RUN=/absolute/run' \
	  'make mutation-wait WORKSPACE=... RUN=/absolute/run' \
	  'make mutation-notify WORKSPACE=... RUN=/absolute/run NOTIFY_CONFIG=...' \
	  'No implicit full selection. Background delivery requires NOTIFY_CONFIG or explicit NO_NOTIFY=1.'

require-mutator:
	@test -x "$(MUTATOR)" || { printf '%s\n' 'Mutator binary not found. Run make build or set MUTATOR=/absolute/binary.' >&2; exit 2; }

require-mutation: require-mutator
	@test -n "$(strip $(WORKSPACE))" -a -n "$(strip $(ENGINE_CONFIG))" -a -n "$(strip $(MUTANTS))" || { printf '%s\n' 'WORKSPACE, ENGINE_CONFIG and explicit nonempty MUTANTS are required.' >&2; exit 2; }
	@test -z "$(strip $(NOTIFY_CONFIG))" -o "$(NO_NOTIFY)" != "1" || { printf '%s\n' 'NOTIFY_CONFIG and NO_NOTIFY=1 conflict.' >&2; exit 2; }

require-run: require-mutator
	@test -n "$(strip $(WORKSPACE))" -a -n "$(strip $(RUN))" || { printf '%s\n' 'WORKSPACE and RUN are required.' >&2; exit 2; }

require-notification:
	@test -n "$(strip $(NOTIFY_CONFIG))" -o "$(NO_NOTIFY)" = "1" || { printf '%s\n' 'Set NOTIFY_CONFIG, or NO_NOTIFY=1 to store completion without notification delivery.' >&2; exit 2; }

mutation-validate: require-mutation
	"$(MUTATOR)" mutation validate-external --workspace "$(WORKSPACE)" --config "$(ENGINE_CONFIG)" --mutants "$(MUTANTS)"

mutation-prepare: require-mutation
	"$(MUTATOR)" mutation prepare-external --workspace "$(WORKSPACE)" --config "$(ENGINE_CONFIG)" --mutants "$(MUTANTS)"

mutation-run: require-mutation
	"$(MUTATOR)" mutation run-external --workspace "$(WORKSPACE)" --config "$(ENGINE_CONFIG)" --mutants "$(MUTANTS)" --wait-timeout-sec "$(WAIT_TIMEOUT_SEC)" $(NOTIFY_ARG)

mutation-background: require-mutation require-notification
	"$(MUTATOR)" mutation run-external --workspace "$(WORKSPACE)" --config "$(ENGINE_CONFIG)" --mutants "$(MUTANTS)" --detach $(NOTIFY_ARG)

mutation-status: require-run
	"$(MUTATOR)" mutation report-external --workspace "$(WORKSPACE)" --run "$(RUN)"

mutation-wait: require-run
	"$(MUTATOR)" mutation wait-external --workspace "$(WORKSPACE)" --run "$(RUN)" --wait-timeout-sec "$(WAIT_TIMEOUT_SEC)"

mutation-notify: require-run
	@test -n "$(strip $(NOTIFY_CONFIG))" || { printf '%s\n' 'NOTIFY_CONFIG is required.' >&2; exit 2; }
	"$(MUTATOR)" mutation notify-external --workspace "$(WORKSPACE)" --run "$(RUN)" --notify "$(NOTIFY_CONFIG)"
