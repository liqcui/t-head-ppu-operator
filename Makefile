# T-Head PPU GPU Operator
#
# Targets are deliberately short: `verify` is the gate CI runs, `image` builds
# what a release runs, and `push` publishes to Harbor.

SHELL          := /bin/bash
VERSION        ?= v0.1.9
GIT_COMMIT     ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
BUILD_DATE     ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
IMAGE_REGISTRY ?= harbor.isuanova.com/t-head/ppu
OPERATOR_IMAGE ?= $(IMAGE_REGISTRY)/t-head-gpu-operator
AGENT_IMAGE    ?= $(IMAGE_REGISTRY)/t-head-gpu-agent
# Multi-arch release: the reference cluster is amd64; add linux/arm64 when the
# PPU node images support it.
PLATFORMS      ?= linux/amd64
DOCKER         ?= docker
GO             ?= go
GOARCH         ?= amd64
# Builder image; override for a mirror when Docker Hub is unreachable.
GO_IMAGE       ?= golang:1.24
CONTROLLER_GEN_VERSION ?= v0.16.5
# Runtime base for image-runtime. The reference environment can reach this
# mirror but not Docker Hub; override with any glibc image.
RUNTIME_BASE_IMAGE ?= docker.m.daocloud.io/library/ubuntu:24.04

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
	CGO_ENABLED=0 GOOS=linux GOARCH=$(GOARCH) go build -trimpath -ldflags '$(LDFLAGS)' \
		-o bin/t-head-gpu-operator ./cmd/manager
	CGO_ENABLED=0 GOOS=linux GOARCH=$(GOARCH) go build -trimpath -ldflags '$(LDFLAGS)' \
		-o bin/ppu-agent ./cmd/agent

.PHONY: tidy
tidy:
	go mod tidy

## tidy-check: fail if go.mod/go.sum are not tidy (CI).
.PHONY: tidy-check
tidy-check:
	go mod tidy
	git diff --exit-code go.mod go.sum

## tools: install code-generation tools. Requires network or a module proxy.
.PHONY: tools
tools: controller-gen

.PHONY: controller-gen
controller-gen:
	@command -v controller-gen >/dev/null 2>&1 || \
		go install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_GEN_VERSION)

## generate: regenerate DeepCopy implementations.
.PHONY: generate
generate: controller-gen
	controller-gen object paths=./api/...

## manifests: regenerate the CRD. RBAC is hand-maintained because it also
## contains ServiceAccounts and ClusterRoleBindings that controller-gen does
## not model; generating role.yaml in the same directory would silently drop
## them from kustomize.
.PHONY: manifests
manifests: controller-gen
	controller-gen crd paths=./api/... output:crd:dir=deploy/crd

## image: build the two images for the host architecture.
.PHONY: image
image: build
	$(DOCKER) build -f Dockerfile.operator \
		--build-arg GO_IMAGE=$(GO_IMAGE) \
		--build-arg VERSION=$(VERSION) \
		--build-arg GIT_COMMIT=$(GIT_COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		--build-arg GOPROXY=$(GOPROXY) \
		-t $(OPERATOR_IMAGE):$(VERSION) .
	$(DOCKER) build -f Dockerfile.agent \
		--build-arg GO_IMAGE=$(GO_IMAGE) \
		--build-arg VERSION=$(VERSION) \
		--build-arg GIT_COMMIT=$(GIT_COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		--build-arg GOPROXY=$(GOPROXY) \
		-t $(AGENT_IMAGE):$(VERSION) .

## image-multiarch: build a multi-arch image with buildx (does not push).
.PHONY: image-multiarch
image-multiarch:
	$(DOCKER) buildx build --platform $(PLATFORMS) -f Dockerfile.operator \
		--build-arg GO_IMAGE=$(GO_IMAGE) \
		--build-arg VERSION=$(VERSION) \
		--build-arg GIT_COMMIT=$(GIT_COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		--build-arg GOPROXY=$(GOPROXY) \
		-t $(OPERATOR_IMAGE):$(VERSION) --load .
	$(DOCKER) buildx build --platform $(PLATFORMS) -f Dockerfile.agent \
		--build-arg GO_IMAGE=$(GO_IMAGE) \
		--build-arg VERSION=$(VERSION) \
		--build-arg GIT_COMMIT=$(GIT_COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		--build-arg GOPROXY=$(GOPROXY) \
		-t $(AGENT_IMAGE):$(VERSION) --load .

.PHONY: push
push: image
	$(DOCKER) push $(OPERATOR_IMAGE):$(VERSION)
	$(DOCKER) push $(AGENT_IMAGE):$(VERSION)

## image-runtime: build images from prebuilt bin/ binaries. Use when the
## golang builder image cannot be pulled (air-gapped / restricted registry).
.PHONY: image-runtime
image-runtime: build
	$(DOCKER) build -f Dockerfile.operator.runtime \
		--build-arg BASE_IMAGE=$(RUNTIME_BASE_IMAGE) \
		-t $(OPERATOR_IMAGE):$(VERSION) .
	$(DOCKER) build -f Dockerfile.agent.runtime \
		--build-arg BASE_IMAGE=$(RUNTIME_BASE_IMAGE) \
		-t $(AGENT_IMAGE):$(VERSION) .

## push-multiarch: build and push a multi-arch manifest.
.PHONY: push-multiarch
push-multiarch:
	$(DOCKER) buildx build --platform $(PLATFORMS) --push -f Dockerfile.operator \
		--build-arg GO_IMAGE=$(GO_IMAGE) \
		--build-arg VERSION=$(VERSION) \
		--build-arg GIT_COMMIT=$(GIT_COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		--build-arg GOPROXY=$(GOPROXY) \
		-t $(OPERATOR_IMAGE):$(VERSION) .
	$(DOCKER) buildx build --platform $(PLATFORMS) --push -f Dockerfile.agent \
		--build-arg GO_IMAGE=$(GO_IMAGE) \
		--build-arg VERSION=$(VERSION) \
		--build-arg GIT_COMMIT=$(GIT_COMMIT) \
		--build-arg BUILD_DATE=$(BUILD_DATE) \
		--build-arg GOPROXY=$(GOPROXY) \
		-t $(AGENT_IMAGE):$(VERSION) .

## digest: print the digests of the pushed images.
.PHONY: digest
digest:
	@docker buildx imagetools inspect $(OPERATOR_IMAGE):$(VERSION) | head -3
	@docker buildx imagetools inspect $(AGENT_IMAGE):$(VERSION) | head -3

.PHONY: helm-lint
helm-lint:
	helm lint deploy/helm/t-head-gpu-operator

## deploy: render with the real registry and apply. IMAGE_REGISTRY must be set
## (the repository intentionally contains no real registry/IP/hostname).
.PHONY: deploy
deploy:
	IMAGE_REGISTRY=$(IMAGE_REGISTRY) hack/render-harbor.sh | kubectl apply -f -

## deploy-policy: render the sample policy with the real registry and apply.
.PHONY: deploy-policy
deploy-policy:
	IMAGE_REGISTRY=$(IMAGE_REGISTRY) hack/render-policy.sh | kubectl apply -f -

.PHONY: helm-template
helm-template:
	helm template t-head-gpu-operator deploy/helm/t-head-gpu-operator \
		--namespace thead-operator >/tmp/t-head-gpu-operator.rendered.yaml

## offline-bundle: one tarball with both images and their digests, so the
## cluster side needs a single transfer.
.PHONY: offline-bundle
offline-bundle: image
	mkdir -p dist
	$(DOCKER) save $(OPERATOR_IMAGE):$(VERSION) $(AGENT_IMAGE):$(VERSION) \
		-o dist/t-head-gpu-operator_$(VERSION).tar
	sha256sum dist/t-head-gpu-operator_$(VERSION).tar \
		> dist/t-head-gpu-operator_$(VERSION).tar.sha256
	@echo "Load on the cluster with: ctr -n k8s.io images import dist/t-head-gpu-operator_$(VERSION).tar"

.PHONY: clean
clean:
	rm -rf bin dist /tmp/t-head-gpu-operator.rendered.yaml
