# Common tasks. Releases: docs/decisions/049-releases-and-hoist-update.md.

VERSION_PKG := github.com/rasalas/hoist/internal/version
LDFLAGS := -X $(VERSION_PKG).version=$(shell git describe --tags --always --dirty) \
	-X $(VERSION_PKG).commit=$(shell git rev-parse HEAD) \
	-X $(VERSION_PKG).date=$(shell date -u +%Y-%m-%dT%H:%M:%SZ)

.PHONY: help build lint test test-integration snapshot screenshots release-dry release

help:
	@echo "make build              build ./hoist with version info"
	@echo "make test               go vet, gofmt and the unit tests"
	@echo "make test-integration   the integration suite against the Docker servers"
	@echo "make snapshot           build every release archive into dist/ (no tag needed)"
	@echo "make screenshots        render docs/images from hoist demo (tmux, freeze, rsvg-convert, ffmpeg)"
	@echo "make release-dry        show the next version and its changelog; change nothing"
	@echo "make release            write CHANGELOG.md, commit and tag the release (asks first; never pushes)"

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o hoist .

lint:
	go vet ./...
	go vet -tags integration ./...
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt: the files above need formatting"; exit 1; }

test: lint
	go test ./...

test-integration:
	go test -tags integration -p 1 ./...

snapshot:
	goreleaser release --snapshot --clean

screenshots:
	@bash scripts/screenshots.sh

release-dry:
	@sh scripts/release.sh --dry

release:
	@sh scripts/release.sh
