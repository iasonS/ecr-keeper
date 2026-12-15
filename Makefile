GO_IMAGE := golang:1.26
GO := docker run --rm -v $(CURDIR):/src -w /src -v ecr-keeper-gocache:/go -e GOOS -e GOARCH -e CGO_ENABLED=0 $(GO_IMAGE)

HOST_OS := $(shell uname -s | tr A-Z a-z)
HOST_ARCH := $(shell uname -m | sed 's/x86_64/amd64/;s/aarch64/arm64/')

test:
	$(GO) sh -c 'go vet ./... && go test ./...'
	helm lint charts/ecr-keeper

lint:
	docker run --rm -v $(CURDIR):/src -w /src -v ecr-keeper-lint:/root/.cache golangci/golangci-lint:v2.16.0 golangci-lint run ./...

# bin/ecr-keeper for this machine
build:
	GOOS=$(HOST_OS) GOARCH=$(HOST_ARCH) $(GO) go build -buildvcs=false -trimpath -o bin/ecr-keeper ./cmd/ecr-keeper

# needs docker, kind, kubectl, helm, go and curl on this machine
e2e:
	test/e2e/run.sh

tidy:
	$(GO) go mod tidy

image:
	docker build -t ecr-keeper:local .

.PHONY: test lint build e2e tidy image
