# 🛠️ Development

`make dev` starts the service with the fakes beside it: two engines, an
identity provider and a WebDAV server.

```sh
make test          unit tests, no container needed
make integration   starts the Samba container, then runs every test against it
make build         builds the binary into ./sudr
```

`make test` runs the tests of the Go code and the tests of the browser's part.
`make integration` also runs the tests that need a Samba share, in a container
of its own.

The acceptance against the live site runs in a browser of its own, with a
debug port: the content security policy of the pages lets a page talk to
nothing but itself, and the headless browser of the tools has no clipboard,
so a password would end up in the transcript. The command `cdp-drive` (kept
in the maintainer's dotfiles, not in this repository) drives that browser over the
protocol and puts what is in the clipboard into a field, so that a secret never
goes through a command line.

## ⚡ Budgets

Each one is a test in `internal/web/budget_test.go`, run by `make integration`.

| Path | Budget | Measured |
| --- | --- | --- |
| Any page, server time | p95 under 1 ms, p99 under 5 ms | about 0.8 ms |
| A queue action | p95 under 1 ms, p99 under 5 ms | about 0.24 ms |
| A finished transcript, served | p95 under 1 ms, p99 under 5 ms | about 0.15 ms |
| The search | p95 under 5 ms, p99 under 20 ms | about 2.9 ms |
| An export | p95 under 50 ms, p99 under 200 ms | about 15 ms |
| The upload of a 500 MB file | p95 under 2 s | about 0.64 s |
| Page, style and script together | under 200 KB | 52 KB |
| Resident memory, idle | under 100 MB | about 4 MB |

The page is measured with the overview full: ten rows in the queue and twenty
transcripts in the list. The search is measured over 128 transcripts, and the
export is the PDF of a one-hour recording with 9,000 words. The memory is
measured after the pages have been served and the heap has gone back to the
system, so it is what the service holds and not what it needed at its
busiest.
