.PHONY: build test lint image run-example

IMAGE ?= anvil-base:latest
REPO ?= https://forgejo.example.com/marco/example-api.git
TASK ?= Add a health endpoint and tests

build:
	go build ./cmd/anvil

test:
	go test ./...

lint:
	go vet ./...

image:
	docker build -t $(IMAGE) images/base

run-example:
	go run ./cmd/anvil run --repo $(REPO) --task "$(TASK)" --image $(IMAGE) --keep-workspace
