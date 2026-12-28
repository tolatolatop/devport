GO ?= $(shell command -v go 2>/dev/null || echo $(HOME)/go-sdk/go/bin/go)
ARCH := $(shell $(GO) env GOARCH)
RELAY := internal/engine/assets/relay.gz
.PHONY: all build test check run integration clean
all: build

$(RELAY): $(wildcard cmd/relay/*.go) go.mod go.sum Makefile
	@mkdir -p internal/engine/assets
	# Only the outer binary should carry the checkout's Git revision.
	CGO_ENABLED=0 GOOS=linux GOARCH=$(ARCH) $(GO) build -buildvcs=false -trimpath -ldflags="-s -w" -o $@.bin ./cmd/relay
	gzip -cn9 $@.bin >$@.tmp && mv $@.tmp $@
	rm -f $@.bin

build: $(RELAY)
	$(GO) build -trimpath -ldflags="-s -w" -o bin/devport .

run: build
	./bin/devport serve

test: $(RELAY)
	$(GO) test ./...

check: $(RELAY)
	$(GO) vet ./...
	$(GO) test -race ./...

integration: $(RELAY)
	DP_TEST_DOCKER=1 $(GO) test -v -count=1 -run Docker ./...

clean:
	rm -f bin/devport bin/api-flow.test $(RELAY)

.PHONY: postgres-test mysql-test
postgres-test mysql-test: $(RELAY)
	GO=$(GO) ./scripts/test-database.sh $(@:-test=)

.PHONY: browser-test postgres-browser-test mysql-browser-test
browser-test: build
	node scripts/browser-test.cjs

postgres-browser-test mysql-browser-test: build
	./scripts/test-database.sh $(@:-browser-test=) browser

.PHONY: benchmark
benchmark: build
	$(GO) test -run '^$$' -bench WorkspaceVisibility -benchmem .
	python3 scripts/benchmark.py

.PHONY: api-test api-live
api-test: $(RELAY)
	DP_TEST_API=offline $(GO) test -v -count=1 -run '^TestAPIFlow$$' -timeout 6m .

api-live: build
	$(GO) test -c -o bin/api-flow.test .
	DP_TEST_API=live ./bin/api-flow.test -test.v -test.run '^TestAPIFlow$$' -test.timeout 6m
