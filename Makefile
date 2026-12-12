.PHONY: web build docker generate test vet check e2e e2e-down ci clean

VERSION ?= dev

# web builds the UI into internal/ui/dist. npm runs no package scripts.
web:
	npm --prefix web ci --ignore-scripts
	npm --prefix web run build

# build embeds the UI (the ui tag). Plain `go build` makes a binary without it.
build: web
	go build -tags ui -ldflags "-X main.version=$(VERSION)" -o bin/runtime-manager ./cmd/runtime-manager

# docker builds the image (UI included). It does not need `make web` first.
docker:
	docker build --build-arg VERSION=$(VERSION) -t runtime-manager:$(VERSION) .

generate:
	go generate ./...
	npm --prefix web ci --ignore-scripts
	npm --prefix web run gen:api

test:
	go test -count=1 ./...

vet:
	go vet ./...

# check = what CI runs on every PR. Generated code must be committed.
check: generate vet test
	git diff --exit-code

# e2e builds the UI first: the server in the test embeds it (the ui tag), and
# TestE2EUI drives it with Playwright. RM_E2E_SKIP_UI=1 skips only that subtest.
e2e: web
	test/e2e/setup.sh
	go test -count=1 -v -tags e2e,ui -timeout 45m ./test/e2e/...

e2e-down:
	test/e2e/teardown.sh

ci: check build

clean:
	rm -rf bin/ internal/ui/dist/ web/e2e-results/
