.PHONY: build test run

build:
	go build -o sudr ./cmd/sudr

test:
	go test ./...

run:
	go run ./cmd/sudr -config dev/sudr.json
