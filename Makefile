.PHONY: build generate test vet check e2e ci clean

VERSION ?= dev

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/addon-manager ./cmd/addon-manager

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
	go test -count=1 -tags e2e -timeout 30m ./test/e2e/...

ci: check build

clean:
	rm -rf bin/
