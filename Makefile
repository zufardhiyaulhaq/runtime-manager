.PHONY: web build docker generate test vet check e2e e2e-down ci clean tools chart-test readme

VERSION ?= dev

# Pinned tool versions. `make tools` installs them into bin/tools.
TOOLS_BIN := $(CURDIR)/bin/tools
HELM_DOCS_VERSION ?= v1.14.2
KUBECONFORM_VERSION ?= v0.8.0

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

# tools installs helm-docs and kubeconform into bin/tools (git-ignored). The
# helm-docs version is stamped, as in its release build, so the README footer
# names it.
tools:
	GOBIN=$(TOOLS_BIN) go install -ldflags "-X main.version=$(HELM_DOCS_VERSION:v%=%)" github.com/norwoodj/helm-docs/cmd/helm-docs@$(HELM_DOCS_VERSION)
	GOBIN=$(TOOLS_BIN) go install github.com/yannh/kubeconform/cmd/kubeconform@$(KUBECONFORM_VERSION)

# readme writes charts/runtime-manager/README.md from README.md.gotmpl.
readme:
	$(TOOLS_BIN)/helm-docs -c ./charts/runtime-manager

# chart-test renders the runtime-manager chart with helm and checks the output.
chart-test:
	bash charts/runtime-manager/tests/template_test.sh

ci: check build

clean:
	rm -rf bin/ internal/ui/dist/ web/e2e-results/
