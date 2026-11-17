# súðr

[![License: AGPL-3.0-or-later](https://img.shields.io/badge/license-AGPL--3.0--or--later-cba6f7?style=flat-square&labelColor=313244)](LICENSE)

A small web service that transcribes the recordings of a household. It takes an
audio or video file from anyone in the house, queues it, works it through the
whisper-servers of the house and shows the transcript. A vocabulary, a search
over the transcripts and the exports as JSON, Markdown and PDF are part of it.
Once a transcript is saved, the recording goes to the archive of its owner, an
SMB or a WebDAV folder, or it is deleted.

![The overview: the queue of the person, the last transcripts and the footer](docs/overview.png)

![The transcript page: the tape of the recording, the script with its times and the three exports](docs/transcript.png)

## 🎙️ What it does

- **Overview:** drop a file on the page or press `u`, and it goes into the
  queue of the person who is signed in. The queue shows what waits, what is at
  the engine and what is finished, and it updates itself over Server-Sent
  Events while the page is open.
- **Queue:** ten recordings may wait for the engine at a time. A recording can
  be paused, moved up and down the queue and canceled, and a canceled
  recording is deleted with its file.
- **Transcripts:** every recording keeps its transcript, and the page of one
  shows the tape of the recording and its script with the times. The words are
  drawn by the browser, so a long transcript costs the server nothing but a
  file.
- **Search:** the transcripts are indexed per segment, so a word is found in
  the text of a recording and in its name. The text folds the umlauts, so `Muller`
  finds `Müller`.
- **Vocabulary:** every person has a file of words the engine should hear, and
  the terms are sent with the recording. The file has a budget of 32 estimated
  tokens, and the page says how many words were left out of it.
- **Exports:** a transcript is downloaded as JSON, as Markdown or as a PDF,
  with the times in the accent of the house.
- **Archive:** a recording whose transcript is saved is moved to the SMB or
  WebDAV folder of its owner, or deleted when there is no archive.
- **Profile:** every person has a page of their own: the name the interface
  shows, the numbers of their recordings, their archive, their password, and
  the sign-out.
- **Household:** the accounts of the house are a list, and the transcripts
  that others share are among the reader's own.
- **Admin panel:** an admin sees the accounts, the state of the service, and
  the jobs that need a person.

Nobody sees the recordings of somebody else. A transcript reaches the household
only when its owner shares it, and then read-only.

## 🔑 The sign-in

súðr knows a person by an account: a username, a display name, and two flags,
one that says whether the person is an admin and one that says whether the
person may come in at all. The session cookie holds the username, the epoch of
the account's sessions and the time the session runs out, and it is signed
with a key of the state directory. A session lasts fourteen days at most.
Every request reads the account again, so an account that is gone, switched
off or past the epoch of the cookie is refused at once.

A sign-out ends every session of the account, on every device. So does a new
password, except on the device the person set it on, and so does an admin who
switches the account off or sets its password. The profile asks for the
current password before it changes one, and counts a wrong one like a wrong
sign-in. An admin cannot switch off their own account or take their own admin
flag, so the house never loses its last admin by accident.

There are two doors. An OpenID Connect provider, Authelia or the like, names
the person, and the account is made on the first sign-in, unless another
account already holds that username: it is not taken over. The password of an
account is the second door, and it is the only one of an installation without
a provider, whose first account is made on a first-run page. The two may be
linked: the profile links the house's sign-in to the account.

The password door counts the wrong tries of every name that is typed, an
account or not, so that the waiting tells nothing about which names are real.
After five wrong passwords a name gets one try a minute. The count is
forgotten ten minutes after the last wrong try, and at a restart.

Every write carries a token in the header `X-Sudr-Token`, except the sign-in
and the first-run page, which come before a session. The answer of every
request carries a `Content-Security-Policy` that lets the page load nothing
but its own script and its own style. A request that the browser marks
as coming from another site is refused, unless it is a link that opens one of
the pages.

## 🛠️ Running it

You need Go 1.26.10 or newer, Node and ffmpeg.

```sh
git clone https://github.com/nemesis398/sudr.git
cd sudr
make dev
```

`make dev` starts the service with the fakes beside it: two engines, an
identity provider and a WebDAV server. Open <http://127.0.0.1:8090/>, sign in
and drop a file on the page. The screenshots above come from it, with no real
data in them.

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

## ⚙️ Configuration

One JSON file, given with `-config`. Every key has to be there, and a
configuration that would not run as it is written is refused with the name of
the field that caused it. The provider is optional: an installation without
one has the accounts of the house and their own passwords, and its first
account is made on a first-run page.

| Key | Meaning |
| --- | --- |
| `listen` | The address to listen on, `host:port`. It has to be one address and not `0.0.0.0`, which would listen on every address of the host. |
| `public_url` | The site the browser reaches, and nothing else: no path, no query and no fragment. A plain http site has to be the loopback, because the site sits behind Caddy, which speaks TLS. |
| `state_dir` | Where the database, the uploads and the transcripts live. An absolute path, or one that starts with `~/`. The directory and the files in it are mode `0700` and `0600`. |
| `instances` | The whisper-servers to work on, as `http://127.0.0.1:8081` and the like. Each of them is on the loopback and has no path, because the worker asks it for `/inference`. |
| `oidc.issuer` | The provider the sign-in goes through. It speaks TLS, unless it is the loopback, which is the fake provider of the development. |
| `oidc.client_id` | The name of the client at the provider. |
| `oidc.client_secret_file` | The file the client secret is in. A relative path is taken from the directory of the configuration file. |
| `admins` | The accounts that get the admin flag when they are made. The flag is set on the account and only then: after that the panel owns it. |

The state directory holds the database, the uploads waiting for the engine, the
answers of the engine and three secrets: the client secret is not in there,
but the session key and the token of the writes are. They are made on the first
start and refused afterward if they are not the ones that were made. A file in
`uploads/` that no recording points to, which an upload cut off by a stop
leaves behind, is moved to `uploads/.orphaned/` at the next start and never
deleted.

## 📦 Deployment

súðr runs in the container of the whisper-servers, beside them, as the user
`sudr`. The unit, the example configuration and the binary are in `dist/`:
copy `dist/sudr.service` to `/etc/systemd/system/`, copy `dist/sudr.json` to
`/etc/sudr/sudr.json`, put the client secret in `/etc/sudr/oidc-secret` and
build the binary on a machine with Go 1.26.10 or newer, because the container
has no toolchain.
The service listens on the address of the container and reaches the two
engines on its loopback.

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

## ⚠️ Known limits

- **The PDF has CP1252, not Unicode.** The core fonts of a PDF without font
  files read cp1252, so a letter outside it becomes a `?`. German is in it,
  Polish and Chinese are not.
- **The search finds whole words.** `Muller` finds `Müller`, because the index
  folds the umlauts, but a part of a compound is not found: `bahn` does not
  find `Autobahn`.
- **A name is searched as it is.** The text of a recording is folded, so
  `Muller` finds `Müller`, but the name of a recording is searched with `LIKE`
  and does not fold anything.
- **A recording is at most 4 GB and three hours long.** A file that is bigger
  or longer is refused before it is stored, and nothing of it is left behind.
- **Ten recordings wait at a time.** The eleventh is refused, and the page
  says so.
- **A broken WebDAV write may leave a partial file.** When a WebDAV archive
  refuses a recording or the connection breaks while it is sent, súðr deletes
  nothing there, because the name may belong to an older recording. A half
  written file can stay on the server, and the retry saves the recording under
  the next free name. An SMB share keeps no such file: súðr made it, so it
  takes it away again.
- **A sign-out ends every session.** Signing out, and an admin who switches an
  account off or sets its password, ends every session of that account on
  every device, not only the one in front of the person.
- **Only some containers are read.** ffprobe and ffmpeg may open mov,
  matroska, wav, flac, mp3, ogg, aac, aiff, caf, asf, amr, avi and w64, which
  covers what phones, messengers and browsers send. A `.ts`, `.mpg`, `.flv`,
  `.ac3`, `.wv` or `.ape` file is refused.
- **Building needs Go 1.26.10 or newer.** It is the `go` line of `go.mod`, and
  under `GOTOOLCHAIN=local` an older Go refuses to build instead of fetching a
  newer one.
- **One wrong password a minute keeps a name locked.** Whoever types a known
  name with a wrong password once a minute keeps the password sign-in of that
  name locked, for its owner as well. The sign-in through the provider is not
  affected.

## 📄 License

The code is licensed under [AGPL-3.0-or-later](LICENSE).
