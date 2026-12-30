.PHONY: build test lint smoke postgres browser demo serve
build:
	go build -trimpath -o bin/stiletto ./cmd/stiletto

test:
	go test -race ./...

lint:
	test -z "$$(gofmt -l .)"
	go vet ./...

smoke: build
	python3 scripts/smoke.py bin/stiletto
	python3 scripts/tools_smoke.py bin/stiletto

demo: build
	bin/stiletto tools preview --example | bin/stiletto call preview
	bin/stiletto verify examples/verified.yaml testdata/site/books.suite.json
	bin/stiletto query examples/jsonl.yaml --fixture testdata/site/publisher/books.jsonl --sort price --desc --limit 1

serve:
	python3 scripts/serve_examples.py

postgres:
	./scripts/postgres-test.sh

browser:
	STILETTO_TEST_BROWSER=1 go test -count=1 ./console ./internal/core ./internal/csvreport -run '^TestBrowser'
