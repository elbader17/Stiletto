.PHONY: build test lint smoke postgres browser
build:
	go build -trimpath -o bin/stiletto ./cmd/stiletto

test:
	go test -race ./...

lint:
	test -z "$$(gofmt -l .)"
	go vet ./...

smoke: build
	python3 scripts/smoke.py bin/stiletto

postgres:
	./scripts/postgres-test.sh

browser:
	STILETTO_TEST_BROWSER=1 go test -count=1 ./internal/core -run TestBrowserResourcesUseSharedGateway
