# Build and check Gramux. Run from this directory.

GO ?= go

.PHONY: build check fmt vet lint test vuln snapshot

build:
	$(GO) build -o bin/gramux ./cmd/gramux

# check is the gate for every change: formatting, vet, lint and race tests.
check: fmt vet lint test

fmt:
	@out=$$(gofmt -l *.go cmd internal); \
	if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

vet:
	$(GO) vet ./...

lint:
	@v=$$(golangci-lint version 2>/dev/null); case "$$v" in *"version 2."*|*"version v2."*) ;; \
	*) echo "make lint needs golangci-lint v2, as in docs/development.md; found: $${v:-none}"; exit 1;; esac
	golangci-lint run ./...

test:
	$(GO) test -race -count=1 ./...

# vuln reports known vulnerabilities in the dependencies and the standard
# library. It needs network access and runs a pinned govulncheck; raise the version now and then.
vuln:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

# snapshot builds the release archives in dist/ without publishing them. It
# needs goreleaser and syft.
snapshot:
	./scripts/licenses.sh
	goreleaser release --snapshot --clean
