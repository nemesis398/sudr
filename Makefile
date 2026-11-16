.PHONY: build test jstest run dev samba-up samba-down integration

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

# dev runs the service with the fakes beside it: the two engines, the
# identity provider and the WebDAV server. Ctrl-C stops both of them: the
# terminal's signal reaches the whole group.
dev:
	@go run ./cmd/devfakes & go run ./cmd/sudr -config dev/sudr.json & wait

# integration runs the tests that need the Samba container. The container is
# started first, so that the share is there.
integration: samba-up
	go test -tags integration ./...

samba-up:
	./dev/samba.sh up

samba-down:
	./dev/samba.sh down
