.PHONY: dev lint test build gen gen-server docker docker-multiarch docker-save docker-smoke docker-verify-restore

# The supervisor owns process groups so pnpm/Vite descendants stop with make.
dev:
	sh server/dev.sh

lint:
	cd server && go vet ./...
	pnpm --dir web lint

test:
	cd server && go test ./...
	pnpm --dir web test

build:
	pnpm --dir web build
	rm -rf server/web/static/dist
	mkdir -p server/web/static/dist bin
	cp -R web/dist/. server/web/static/dist/
	cd server && CGO_ENABLED=0 go build -trimpath -o ../bin/my-library ./cmd/my-library

gen: gen-server
	pnpm --dir web gen:api

gen-server:
	cd server && go tool sqlc generate
	cd server && go run ./cmd/openapi openapi.json

IMAGE ?= my-library:local
PLATFORM ?= linux/arm64

# Build for the host architecture and load it into the local image store (nothing is pushed).
docker:
	docker build -t $(IMAGE) .

# Verify both architectures build. Results stay in the build cache; nothing is pushed or loaded.
docker-multiarch:
	docker buildx build --platform linux/amd64 -o type=cacheonly .
	docker buildx build --platform linux/arm64 -o type=cacheonly .

# Export one architecture as a tarball for `docker load` on the NAS: make docker-save PLATFORM=linux/amd64
docker-save:
	mkdir -p bin
	docker buildx build --platform $(PLATFORM) -t $(IMAGE) -o type=docker,dest=bin/my-library-$(subst /,-,$(PLATFORM)).tar .

# Isolated compose smoke (own project name, temporary volume, test credentials). Removes only what it created.
docker-smoke:
	sh scripts/docker-smoke.sh

# Backup -> restore into a new empty volume -> compare data (isolated, throwaway credentials).
docker-verify-restore:
	sh scripts/verify-restore.sh
