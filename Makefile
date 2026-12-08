BINARY := dist/bili-cleaner-node
VERSION ?= 1.0.0
DB_PATH ?= server/data/laughing-ghost.sqlite

.PHONY: build test vet run import shards clean docker

build:
	@mkdir -p dist
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w -X main.version=$(VERSION)" -o $(BINARY) ./cmd/bili-cleaner-node

vet:
	go vet ./...

test: vet
	go test -race -v ./...

run: build
	$(BINARY) serve -db $(DB_PATH)

import: build
	@test -n "$(ARCHIVE)" || (echo "Usage: make import ARCHIVE=server/data/archive/database.zip" && exit 1)
	$(BINARY) import -db $(DB_PATH) $(ARCHIVE)

shards: build
	$(BINARY) shards -db $(DB_PATH) -out cloudflare/public/shards

docker:
	docker build --build-arg VERSION=$(VERSION) -t bili-cleaner-node:$(VERSION) .

clean:
	rm -f $(BINARY)
