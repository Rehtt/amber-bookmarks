VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
CONTAINER ?= docker
IMAGE ?= bookmark
GOPROXY ?= $(shell go env GOPROXY 2>/dev/null)

.PHONY: web-install web-build build image ensure-dist test test-chrome lint dev-api dev-web

web-install:
	cd web && pnpm install --frozen-lockfile

web-build:
	cd web && pnpm build

build: web-build
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/bookmark ./cmd/bookmark

image:
	$(CONTAINER) build --build-arg VERSION=$(VERSION) $(if $(GOPROXY),--build-arg GOPROXY=$(GOPROXY)) -t $(IMAGE):$(VERSION) -t $(IMAGE):latest .

# go:embed 要求 web/dist 下至少有一个文件。缺少 index.html 时写占位页，发布构建总是先跑 web-build。
ensure-dist:
	@if [ ! -f web/dist/index.html ]; then \
		mkdir -p web/dist; \
		echo '<!doctype html><title>bookmark</title><p>前端尚未构建，请运行 make web-build。</p>' > web/dist/index.html; \
	fi

test: ensure-dist
	go test ./...
	cd web && pnpm typecheck && pnpm test

test-chrome: build
	BOOKMARK_TEST_CHROME=1 go test -count=1 ./internal/snapshot/... ./cmd/bookmark

lint: ensure-dist
	@out="$$(gofmt -l cmd internal web/embed.go)"; \
	if [ -n "$$out" ]; then echo "gofmt 需要格式化:"; echo "$$out"; exit 1; fi
	go vet ./...
	cd web && pnpm lint

dev-api: ensure-dist
	go run ./cmd/bookmark --data-dir ./data-dev --dev

dev-web:
	cd web && pnpm dev
