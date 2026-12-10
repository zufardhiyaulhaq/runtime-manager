.PHONY: build generate test vet check e2e e2e-down ci clean

VERSION ?= dev

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/runtime-manager ./cmd/runtime-manager

generate:
	go generate ./...

test:
	go test -count=1 ./...

vet:
	go vet ./...

# check = what CI runs on every PR. Generated code must be committed.
check: generate vet test
	git diff --exit-code

e2e:
	test/e2e/setup.sh
	go test -count=1 -v -tags e2e -timeout 30m ./test/e2e/...

e2e-down:
	test/e2e/teardown.sh

ci: check build

clean:
	rm -rf bin/
