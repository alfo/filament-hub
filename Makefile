# Build, test and package Filament Hub.
#
#   make core      fetch the pinned Prusa Connect checkout into .core/ and build its UI packages
#   make client    regenerate the typed client in ui/src/client/generated from openapi.json
#   make check     everything CI runs: Go vet and tests, the UI's lint, format, types and build
#   make ui-build  the browser bundle, in ui/dist
#   make release   the release directory the marketplace takes, in release/
#
# Until the Prusa Connect SDK and the @prusa npm packages are published, both
# halves build against a checkout of Prusa Connect at CORE_REF.

CORE_REPO ?= https://github.com/prusa3d/prusa-connect.git
CORE_REF ?= v0.1.0-beta.1
CORE := .core

NAME := $(shell sed -n 's/^name:[[:space:]]*//p' module.yaml | head -1)
VERSION := $(shell sed -n 's/^version:[[:space:]]*//p' module.yaml | head -1)
PLATFORMS := $(shell sed -n '/^platforms:/,/^[a-z]/s/^ *- *//p' module.yaml)

RELEASE := release
export CI ?= true

.PHONY: core client check go-check ui-check ui-build release

$(CORE)/.git:
	git -c advice.detachedHead=false clone --quiet --depth 1 --branch $(CORE_REF) $(CORE_REPO) $(CORE)

$(CORE)/packages/svelte/dist/build/module.js: | $(CORE)/.git
	cd $(CORE)/packages/svelte && pnpm install --frozen-lockfile
	cd $(CORE)/packages/svelte && pnpm run build

$(CORE)/packages/typescript/dist/index.js: | $(CORE)/.git
	cd $(CORE)/packages/typescript && pnpm install --frozen-lockfile
	cd $(CORE)/packages/typescript && pnpm run build

core: $(CORE)/packages/svelte/dist/build/module.js $(CORE)/packages/typescript/dist/index.js

client: core
	sh scripts/generate-client.sh

check: go-check ui-check

go-check: | $(CORE)/.git
	go vet ./...
	go test ./...

ui/node_modules/.modules.yaml: ui/package.json ui/pnpm-lock.yaml | core
	cd ui && pnpm install --frozen-lockfile

ui-check: ui/node_modules/.modules.yaml
	cd ui && pnpm run check
	cd ui && pnpm run build

ui-build: ui/node_modules/.modules.yaml
	cd ui && pnpm run build

# ui/dist is already the release layout: module.yaml at its root and the
# bundle under ui/. Each binary is built with CGO off and -trimpath.
release: ui-build
	rm -rf ./$(RELEASE)
	cp -R ui/dist ./$(RELEASE)
	cp openapi.json LICENSE README.md ./$(RELEASE)/
	@for platform in $(PLATFORMS); do \
		goos=$${platform%%_*}; goarch=$${platform#*_}; \
		echo "building $(NAME)_$$platform"; \
		CGO_ENABLED=0 GOOS=$$goos GOARCH=$$goarch go build -trimpath -ldflags='-s -w' -o ./$(RELEASE)/$(NAME)_$$platform . || exit 1; \
	done
	@echo "$(NAME) $(VERSION) is in $(RELEASE)/"
