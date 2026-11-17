.PHONY: build test fmt-check jstest run dev samba-up samba-down integration

build:
	go build -o sudr ./cmd/sudr

test:
	go test ./...
	$(MAKE) jstest

# fmt-check fails and lists the tracked Go files that gofmt would change.
# It names them because "gofmt -l ." also walks directories that are not
# tracked, which the host user may not be able to read.
fmt-check:
	@out=$$(gofmt -l $$(git ls-files '*.go')) && test -z "$$out" || { echo "gofmt would change:" >&2; echo "$$out" >&2; exit 1; }

# jstest runs the tests of the browser's part. The glob is Node's own and is
# quoted, so the shell hands it over untouched: Node 24 does not take a
# directory here.
jstest:
	node --test 'web/static/*_test.mjs'

run:
	go run ./cmd/sudr -config dev/sudr.json

# dev runs the service with the fakes beside it: the two engines, the
# identity provider and the WebDAV server. Ctrl-C stops both of them: the
# terminal's signal reaches the whole group.
dev:
	@go run ./cmd/devfakes & go run ./cmd/sudr -config dev/sudr.json & wait

# integration runs the tests that need the Samba container. The container is
# started first, so that the share is there.
integration: samba-up
	go test -count=1 -tags integration ./...

samba-up:
	./dev/samba.sh up

samba-down:
	./dev/samba.sh down
