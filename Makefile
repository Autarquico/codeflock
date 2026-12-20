MODULE   := github.com/Autarquico/codeflock
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT   ?= $(shell git rev-parse HEAD 2>/dev/null)
DATE     ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS  := -s -w \
	-X $(MODULE)/internal/buildinfo.version=$(VERSION) \
	-X $(MODULE)/internal/buildinfo.commit=$(COMMIT) \
	-X $(MODULE)/internal/buildinfo.date=$(DATE)
GORELEASER ?= go run github.com/goreleaser/goreleaser/v2@v2.18.3
# Same version as CI (.github/workflows/ci.yml): keep both in step.
GOLANGCI_LINT ?= go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.14.0
TARGETS  := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64

export CGO_ENABLED := 0

.PHONY: build test test-race test-integration test-timing lint fmt cover cross release-snapshot test-installer clean

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/cflk ./cmd/cflk

test:
	go test ./...

# go test's -timeout counts per package and a package may start minutes into the job, so it sits
# well under the job's timeout-minutes (20 unit, 30 integration): a hung test dies with its name.
test-race:
	CGO_ENABLED=1 go test -race -count=1 -timeout 10m ./...

test-integration:
	CGO_ENABLED=1 go test -race -tags integration -count=1 -timeout 15m ./...

# The tests that compare wall-clock times (build tag timing, files *_timing_test.go), alone and
# without -race: inside the parallel suite a busy machine trips them. A new one goes in a
# *_timing_test.go and in the -run and packages below.
test-timing:
	go test -tags timing -count=1 -run 'NotQuadratic|PlanQuotaTiming' ./internal/domain ./cmd/cflk

lint:
	$(GOLANGCI_LINT) run

fmt:
	$(GOLANGCI_LINT) fmt

cover:
	go test -coverprofile=coverage.out ./...
	go tool cover -func=coverage.out | tail -1

cross:
	@for t in $(TARGETS); do \
		os=$${t%/*}; arch=$${t#*/}; \
		echo "build $$os/$$arch"; \
		GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' -o bin/cflk-$$os-$$arch ./cmd/cflk || exit 1; \
	done

release-snapshot:
	$(GORELEASER) release --snapshot --clean

test-installer:
	sh packaging/release/test/run.sh

clean:
	rm -rf bin dist coverage.out
