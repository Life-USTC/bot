BUILD_FLAGS ?=
BUILD_OUTPUT ?=
BUILD_PACKAGE ?= ./...

.PHONY: build dev-e2e check-scripts

build:
	go build $(BUILD_FLAGS) $(if $(BUILD_OUTPUT),-o $(BUILD_OUTPUT)) $(BUILD_PACKAGE)

dev-e2e:
	./scripts/dev-e2e.sh

check-scripts:
	bash scripts/deploy-mac.test.sh
