.PHONY: web build docker generate test vet check e2e e2e-chart e2e-down ci clean tools tools-cosign chart-test chart-index-test verify-image-test readme helm.create.releases

VERSION ?= dev

# Pinned tool versions. `make tools` installs them into bin/tools.
TOOLS_BIN := $(CURDIR)/bin/tools
HELM_DOCS_VERSION ?= v1.14.2
KUBECONFORM_VERSION ?= v0.8.0
COSIGN_VERSION ?= v2.6.6
# cosign v2.6.6 needs Go 1.27 (its go.mod says go 1.27.0); this repo is on
# Go 1.26. tools-cosign runs go install with this toolchain, which Go
# downloads (about 240 MB) the first time.
COSIGN_GO ?= go1.27.5+auto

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

# e2e-chart runs the M1 flows (TestE2EChart) against the chart installed in
# the rm-argocd kind cluster. RM_E2E_CHART is a chart path, or with
# RM_E2E_CHART_VERSION a Helm repo URL or <repo>/<chart>. RM_E2E_IMAGE is
# built from the tree when its name has no "/", else pulled. See
# test/e2e/chart.sh.
RM_E2E_CHART ?= charts/runtime-manager
RM_E2E_CHART_VERSION ?=
RM_E2E_IMAGE ?= runtime-manager:e2e
e2e-chart:
	RM_E2E_SKIP_UI=1 test/e2e/setup.sh
	RM_E2E_CHART='$(RM_E2E_CHART)' RM_E2E_CHART_VERSION='$(RM_E2E_CHART_VERSION)' RM_E2E_IMAGE='$(RM_E2E_IMAGE)' \
		test/e2e/chart.sh go test -count=1 -v -tags e2e -timeout 30m -run '^TestE2EChart$$' ./test/e2e/...

e2e-down:
	test/e2e/teardown.sh

# tools installs helm-docs and kubeconform into bin/tools (git-ignored). The
# helm-docs version is stamped, as in its release build, so the README footer
# names it. Both build with the Go of go.mod.
tools:
	GOBIN=$(TOOLS_BIN) go install -ldflags "-X main.version=$(HELM_DOCS_VERSION:v%=%)" github.com/norwoodj/helm-docs/cmd/helm-docs@$(HELM_DOCS_VERSION)
	GOBIN=$(TOOLS_BIN) go install github.com/yannh/kubeconform/cmd/kubeconform@$(KUBECONFORM_VERSION)

# tools-cosign installs cosign into bin/tools: the version the release
# workflow uses (scripts/verify-image.sh picks bin/tools/cosign first). It
# builds with Go 1.27 (COSIGN_GO), which Go downloads if needed.
tools-cosign:
	GOTOOLCHAIN=$(COSIGN_GO) GOBIN=$(TOOLS_BIN) go install github.com/sigstore/cosign/v2/cmd/cosign@$(COSIGN_VERSION)

# readme writes charts/runtime-manager/README.md from README.md.gotmpl.
readme:
	$(TOOLS_BIN)/helm-docs -c ./charts/runtime-manager

# chart-test renders the runtime-manager chart with helm and checks the output.
chart-test:
	bash charts/runtime-manager/tests/template_test.sh

# chart-index-test tests the Helm repo guard, scripts/check-chart-index.sh.
chart-index-test:
	bash scripts/check-chart-index_test.sh

# verify-image-test tests scripts/verify-image.sh against unsigned images in a
# local registry:2 container. It needs docker; it installs cosign first.
verify-image-test: tools-cosign
	bash scripts/verify-image_test.sh

# helm.create.releases packages both charts and adds the new versions to
# charts/releases. A version that is already published is never rewritten:
# its .tgz stays as it is, and its index entry comes through byte for byte.
#
# `helm repo index DIR --merge FILE` builds a fresh entry (with a new created
# time) for every .tgz in DIR, and a fresh entry wins over the one in FILE. So
# the index is built in a temp dir that holds only the new .tgz files, and
# --merge copies the old entries from the published index.yaml unchanged.
# Bump the chart version to publish a change. Then run
# scripts/check-chart-index.sh.
#
# The temp dir is removed at the end with `rm -r` on the mktemp path. If a step
# fails, the recipe stops first and the dir stays in $TMPDIR.
RELEASES_DIR := charts/releases
RELEASES_URL ?= https://zufardhiyaulhaq.github.io/runtime-manager/charts/releases
helm.create.releases:
	@set -eu; \
	tmp="$$(mktemp -d)"; \
	mkdir "$$tmp/pkg" "$$tmp/new"; \
	helm package charts/runtime-manager charts/system-namespaces -d "$$tmp/pkg"; \
	for f in "$$tmp"/pkg/*.tgz; do \
		b="$$(basename "$$f")"; \
		if [ -e "$(RELEASES_DIR)/$$b" ]; then \
			echo "$$b is already published; skipped. Bump the chart version to publish a change."; \
		else \
			cp "$$f" "$$tmp/new/"; \
		fi; \
	done; \
	if [ -z "$$(ls "$$tmp/new")" ]; then \
		echo "nothing new to publish; $(RELEASES_DIR) is unchanged"; \
	else \
		if [ -f "$(RELEASES_DIR)/index.yaml" ]; then \
			helm repo index "$$tmp/new" --url "$(RELEASES_URL)" --merge "$(RELEASES_DIR)/index.yaml"; \
		else \
			helm repo index "$$tmp/new" --url "$(RELEASES_URL)"; \
		fi; \
		cp "$$tmp"/new/*.tgz "$$tmp/new/index.yaml" "$(RELEASES_DIR)/"; \
		echo "added to $(RELEASES_DIR):" "$$(cd "$$tmp/new" && echo *.tgz)"; \
	fi; \
	rm -r "$$tmp"

ci: check build

clean:
	rm -rf bin/ internal/ui/dist/ web/e2e-results/
