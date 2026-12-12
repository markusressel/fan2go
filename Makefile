.DEFAULT_GOAL := build
.PHONY: help test build build-no-nvml build-cross build-cross-no-nvml deploy run clean docs docs-serve docs-at cold-read

GO_FLAGS   ?=
NAME       := fan2go
OUTPUT_BIN ?= bin/${NAME}
PACKAGE    := github.com/markusressel/$(NAME)
GIT_REV    ?= $(shell git rev-parse --short HEAD)
SOURCE_DATE_EPOCH ?= $(shell date +%s)
DATE       ?= $(shell date -u -d @${SOURCE_DATE_EPOCH} +"%Y-%m-%dT%H:%M:%SZ")
VERSION    ?= 0.16.0

# Shared linker flags for all targets
LDFLAGS := -w -s \
	-X ${NAME}/cmd/global.Version=${VERSION} \
	-X ${PACKAGE}/cmd/global.Version=${VERSION} \
	-X ${NAME}/cmd/global.Commit=${GIT_REV} \
	-X ${PACKAGE}/cmd/global.Commit=${GIT_REV} \
	-X ${NAME}/cmd/global.Date=${DATE} \
	-X ${PACKAGE}/cmd/global.Date=${DATE}

test:   ## Run all tests (with the race detector)
	@go clean --testcache && go test -race -tags disable_nvml -v ./...

coverage: ## Run all tests with coverage and show summary
	@go test -coverprofile=coverage.out ./...
	@go tool cover -func=coverage.out

coverage-html: ## Run all tests with coverage and open HTML report
	@go test -coverprofile=coverage.out ./...
	@go tool cover -html=coverage.out

build:  ## Builds the CLI for the native architecture
	@go build ${GO_FLAGS} \
	-ldflags "${LDFLAGS} -extldflags=-Wl,-z,lazy" \
	-a -tags netgo -o "${OUTPUT_BIN}" main.go

build-no-nvml: ## Builds the CLI without nvml (nvidia GPU) support for the native architecture
	@go build ${GO_FLAGS} \
	-ldflags "${LDFLAGS}" \
	-a -tags netgo,disable_nvml -o "${OUTPUT_BIN}" main.go

# Cross-compilation targets: set CC, GOOS, GOARCH, and OUTPUT_BIN via environment or make variables.
# Example: make build-cross CC=powerpc64le-linux-gnu-gcc GOOS=linux GOARCH=ppc64le OUTPUT_BIN=dist/fan2go-linux-ppc64le
build-cross: ## Builds the CLI for a foreign architecture via CGO cross-compilation
	CGO_ENABLED=1 go build ${GO_FLAGS} \
	-ldflags "${LDFLAGS}" \
	-a -tags netgo -o "${OUTPUT_BIN}" main.go

build-cross-no-nvml: ## Builds the CLI without nvml for a foreign architecture via CGO cross-compilation
	CGO_ENABLED=1 go build ${GO_FLAGS} \
	-ldflags "${LDFLAGS}" \
	-a -tags netgo,disable_nvml -o "${OUTPUT_BIN}" main.go

run: build
	./${OUTPUT_BIN}

deploy: build
	sudo cp "${OUTPUT_BIN}" "/usr/bin/${NAME}"

clean:
	go clean
	rm -f "${OUTPUT_BIN}"

# The documentation site (zensical.toml), with the Zensical version of .github/workflows/docs.yml. Needs uv.
ZENSICAL   ?= uvx zensical@0.1.6
DOCS_PORT  ?= 8001

docs: ## Build the documentation site into site/ (a broken link or anchor fails)
	${ZENSICAL} build --clean --strict
	python3 scripts/check-terms.py site

docs-serve: ## Serve the documentation on http://localhost:$(DOCS_PORT), rebuilt on changes
	${ZENSICAL} serve --dev-addr localhost:${DOCS_PORT}

docs-at: ## Serve the documentation of a commit, tag or branch: make docs-at REF=1.0.0
	@test -n "${REF}" || { echo "usage: make docs-at REF=<commit|tag|branch>"; exit 2; }
	dir="$$(mktemp -d)" && git worktree add --detach "$$dir" "${REF}" && \
		trap 'git worktree remove --force "$$dir"' EXIT && \
		cd "$$dir" && ${ZENSICAL} serve --dev-addr localhost:${DOCS_PORT}

cold-read: ## A cold read of a documentation page: make cold-read PAGE=docs/getting-started/first-steps.md
	@test -n "${PAGE}" || { echo "usage: make cold-read PAGE=docs/<page>.md [REPORT=<file>]"; exit 2; }
	scripts/cold-read.sh "${PAGE}" ${REPORT}
