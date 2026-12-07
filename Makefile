# build-tags.txt is copied unchanged from pocketcontext-core: the SQLite features, plus tailscale.com tags Drop does not use.
TAGS := $(shell cat build-tags.txt)
VERSION ?= $(shell git describe --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/pocketcontext-labs/pocketcontext-drop/internal/buildinfo.Version=$(VERSION)
GOBUILD := go build -trimpath -tags $(TAGS) -ldflags "$(LDFLAGS)"

.PHONY: ui ui-install build build-fast test names identity e2e
ui-install:
	cd ui && pnpm install --frozen-lockfile
ui:
	@if [ ! -f ui/node_modules/.modules.yaml ] || [ ui/pnpm-lock.yaml -nt ui/node_modules/.modules.yaml ]; then \
		(cd ui && pnpm install --frozen-lockfile); \
	fi
	cd ui && pnpm build
build:
	CGO_ENABLED=1 $(GOBUILD) -o bin/drop ./cmd/drop
build-fast:
	CGO_ENABLED=1 go build -trimpath -tags $(TAGS) -o bin/drop ./cmd/drop
test:
	CGO_ENABLED=1 go test -tags $(TAGS) ./...
	python3 -B -m unittest discover -s tests -p 'test_*.py'
# The repository and the binary must not contain the retired product name.
names: build
	python3 tests/name_check.py --binary bin/drop
# No template identity may remain in the repository or the binary.
identity: build
	python3 tests/identity_check.py --binary bin/drop
e2e: names identity
	python3 tests/public_routes.py --binary bin/drop
	python3 tests/e2e.py --binary bin/drop
	python3 tests/drop_e2e.py --binary bin/drop
