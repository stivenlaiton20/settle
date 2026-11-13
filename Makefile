VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
IMAGE   ?= settle:$(VERSION)

.PHONY: dev test vet build image manifests

## Run everything locally: embedded PostgreSQL, sample data, API docs.
dev:
	go run ./cmd/settle-dev

## Unit and integration tests. The integration tests start a real PostgreSQL.
test:
	go test ./...

vet:
	gofmt -l . && go vet ./...

build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/settle ./cmd/settle

image:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE) .

## Print the Kubernetes manifests for an overlay: make manifests OVERLAY=local
OVERLAY ?= local
manifests:
	kubectl kustomize deploy/k8s/overlays/$(OVERLAY)
