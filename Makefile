.PHONY: build test lint run-example deploy-local

REPO ?= https://forgejo.example.com/marco/example-api.git
TASK ?= Add a health endpoint and tests

build:
	go build ./cmd/anvil

test:
	go test ./...

lint:
	go vet ./...

run-example:
	go run ./cmd/anvil run --repo $(REPO) --task "$(TASK)" --keep-workspace

deploy-local:
	./scripts/deploy-local.sh
