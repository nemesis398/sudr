.PHONY: build test jstest run

build:
	go build -o sudr ./cmd/sudr

test:
	go test ./...
	$(MAKE) jstest

# jstest runs the tests of the browser's part. The glob is Node's own and is
# quoted, so the shell hands it over untouched: Node 24 does not take a
# directory here.
jstest:
	node --test 'web/static/*_test.mjs'

run:
	go run ./cmd/sudr -config dev/sudr.json
