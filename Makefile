# T-Head PPU GPU Operator
#
# Targets are deliberately short: the two useful ones are `verify` (what CI
# runs) and `image` (what a release runs).

VERSION        ?= v0.1.0
GIT_COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE     ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
IMAGE_REGISTRY ?= harbor.isuanova.com/suanova
OPERATOR_IMAGE ?= $(IMAGE_REGISTRY)/t-head-gpu-operator
AGENT_IMAGE    ?= $(IMAGE_REGISTRY)/t-head-gpu-agent

LDFLAGS := -s -w \
	-X github.com/liqcui/t-head-gpu-operator/internal/version.Version=$(VERSION) \
	-X github.com/liqcui/t-head-gpu-operator/internal/version.Commit=$(GIT_COMMIT) \
	-X github.com/liqcui/t-head-gpu-operator/internal/version.BuildDate=$(BUILD_DATE)

.PHONY: all
all: verify build

## verify: the gate. Run this before trusting anything in this repository.
.PHONY: verify
verify: fmt vet test build

.PHONY: fmt
fmt:
	gofmt -l -w $(shell find . -name '*.go' -not -path './vendor/*')
	@test -z "$$(gofmt -l $$(find . -name '*.go' -not -path './vendor/*'))" || \
		(echo "gofmt found unformatted files" && exit 1)

.PHONY: vet
vet:
	go vet ./...

.PHONY: test
test:
	go test ./... -race -count=1

.PHONY: build
build:
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags '$(LDFLAGS)' \
		-o bin/t-head-gpu-operator ./cmd/manager
	CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags '$(LDFLAGS)' \
		-o bin/ppu-agent ./cmd/agent

.PHONY: tidy
tidy:
	go mod tidy

# CRDs are checked in; regenerate only when the API types change and diff.
.PHONY: manifests
manifests:
	controller-gen crd paths=./api/... output:crd:dir=deploy/crd
	controller-gen rbac:roleName=ppu-operator paths=./internal/controller/... output:rbac:dir=deploy/rbac

.PHONY: image
image: build
	docker build -f Dockerfile.operator -t $(OPERATOR_IMAGE):$(VERSION) .
	docker build -f Dockerfile.agent    -t $(AGENT_IMAGE):$(VERSION) .

.PHONY: push
push:
	docker push $(OPERATOR_IMAGE):$(VERSION)
	docker push $(AGENT_IMAGE):$(VERSION)

# Offline packaging: one tarball with both images and their digests, so the
# cluster side needs a single transfer.
.PHONY: offline-bundle
offline-bundle: image
	mkdir -p dist
	docker save $(OPERATOR_IMAGE):$(VERSION) $(AGENT_IMAGE):$(VERSION) \
		-o dist/t-head-gpu-operator_$(VERSION).tar
	sha256sum dist/t-head-gpu-operator_$(VERSION).tar \
		> dist/t-head-gpu-operator_$(VERSION).tar.sha256

.PHONY: clean
clean:
	rm -rf bin dist
