GO ?= $(shell command -v go 2>/dev/null || echo $(HOME)/go-sdk/go/bin/go)
ARCH := $(shell $(GO) env GOARCH)
RELAY := internal/engine/assets/relay.gz
SLAVE := internal/deploy/assets/slave.gz
SLAVE_CA_FILE := internal/slave/master-ca.pem
export SLAVE_CA
SLAVE_SRC := $(wildcard cmd/slave/*.go internal/slave/*.go internal/engine/*.go internal/engine/assets/*.yml)
.PHONY: all build test check run integration clean
all: build

$(RELAY): $(wildcard cmd/relay/*.go) go.mod go.sum Makefile
	@mkdir -p internal/engine/assets
	# Only the outer binary should carry the checkout's Git revision.
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) $(GO) build -buildvcs=false -trimpath -ldflags="-s -w" -o $@.bin ./cmd/relay
	gzip -cn9 $@.bin >$@.tmp && mv $@.tmp $@
	rm -f $@.bin

# Recheck the contents even when switching paths or removing SLAVE_CA.
.PHONY: FORCE
FORCE:

$(SLAVE_CA_FILE): FORCE
	@set -eu; trap 'rm -f "$@.tmp"' EXIT; \
	if [ -n "$$SLAVE_CA" ]; then \
		$(GO) run ./internal/buildca "$$SLAVE_CA" > "$@.tmp"; \
	else : > "$@.tmp"; fi; \
	cmp -s "$@.tmp" "$@" || mv "$@.tmp" "$@"

bin/devport-slave: $(RELAY) $(SLAVE_CA_FILE) $(SLAVE_SRC) go.mod go.sum Makefile
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) $(GO) build -buildvcs=false -trimpath -ldflags="-s -w" -o $@ ./cmd/slave

$(SLAVE): bin/devport-slave
	gzip -cn9 $< >$@.tmp && mv $@.tmp $@

build: $(SLAVE)
	$(GO) build -trimpath -ldflags="-s -w" -o bin/devport .

run: build
	./bin/devport serve

test: $(SLAVE)
	$(GO) test ./...

check: $(SLAVE)
	$(GO) vet ./...
	$(GO) test -race ./...

integration: $(SLAVE)
	DP_TEST_DOCKER=1 $(GO) test -v -count=1 -run Docker ./...

clean:
	rm -f bin/devport bin/devport-slave bin/api-flow.test $(RELAY) $(SLAVE) $(SLAVE_CA_FILE)

.PHONY: postgres-test mysql-test
postgres-test mysql-test: $(SLAVE)
	GO=$(GO) ./scripts/test-database.sh $(@:-test=)

.PHONY: cluster-test master-browser-test browser-test postgres-browser-test mysql-browser-test
cluster-test: build
	python3 scripts/cluster-test.py

master-browser-test: build
	DP_TEST_MASTER=1 node scripts/browser-test.cjs

browser-test: build
	node scripts/browser-test.cjs

postgres-browser-test mysql-browser-test: build
	./scripts/test-database.sh $(@:-browser-test=) browser

.PHONY: benchmark
benchmark: build
	$(GO) test -run '^$$' -bench WorkspaceVisibility -benchmem ./internal/app
	python3 scripts/benchmark.py

.PHONY: api-test api-live
api-test: $(SLAVE)
	DP_TEST_API=offline $(GO) test -v -count=1 -run '^TestAPIFlow$$' -timeout 6m ./internal/app

api-live: build
	$(GO) test -c -o bin/api-flow.test ./internal/app
	DP_TEST_API=live ./bin/api-flow.test -test.v -test.run '^TestAPIFlow$$' -test.timeout 6m
