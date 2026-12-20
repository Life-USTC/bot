BUILD_FLAGS ?=
BUILD_LDFLAGS ?=
BUILD_REVISION ?= $(shell git rev-parse --verify HEAD 2>/dev/null)
BUILD_MODIFIED ?= $(shell if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then if test -n "$$(git status --porcelain)"; then echo true; else echo false; fi; fi)
RELEASE_LDFLAGS = $(strip $(BUILD_LDFLAGS) $(if $(BUILD_REVISION),-X main.builtRevision=$(BUILD_REVISION)) $(if $(BUILD_MODIFIED),-X main.builtModified=$(BUILD_MODIFIED)))
BUILD_OUTPUT ?=
BUILD_PACKAGE ?= ./...

.PHONY: build dev-e2e check-scripts

build:
	go build $(BUILD_FLAGS) $(if $(RELEASE_LDFLAGS),-ldflags="$(RELEASE_LDFLAGS)") $(if $(BUILD_OUTPUT),-o $(BUILD_OUTPUT)) $(BUILD_PACKAGE)

dev-e2e:
	./scripts/dev-e2e.sh

check-scripts:
	bash scripts/deploy-mac.test.sh
	python3 -B scripts/history_maintenance_test.py
