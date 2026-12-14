# súðr

[![License: AGPL-3.0-or-later](https://img.shields.io/badge/license-AGPL--3.0--or--later-cba6f7?style=flat-square&labelColor=313244)](LICENSE)

Drop in a recording, get the transcript. A small web interface for a [whisper](https://github.com/ggml-org/whisper.cpp) server at home.

![The overview: a queue of ten recordings, two of them running and one paused, and the last transcripts](docs/overview.webp)

## 🧭 Why I built it

I have a whisper server at home, and I wanted a nice page for it. You drop in a recording, súðr puts it in the queue, passes it on to the server and shows you the transcript. It's the same idea as my [skrá](https://github.com/nemesis398/skra), just for speech.

## 🎙️ What it does

- **Queue:** up to ten recordings wait for the engine. Pause them, move them up and down, or cancel them. The page updates itself while it's open.
- **Transcripts:** every recording gets a page with its times and a tape that shows where somebody talks.
- **Search:** find a word in all transcripts. `Muller` finds `Müller`, too.
- **Vocabulary:** a list of names and words of your own that the engine should hear.
- **Exports:** JSON, Markdown and PDF.
- **Archive:** a finished recording moves to your SMB or WebDAV folder, or is deleted.
- **For the whole household:** everybody has an account and sees only their own recordings. A transcript can be shared, read-only.

[What súðr does](docs/features.md) has the details.

## 🖼️ More pictures

| ![A transcript: the tape of the recording, the text with its times and the buttons for the exports](docs/transcript.webp) | ![The search for "weather" in all transcripts, with the line that matches under each recording](docs/search.webp) |
| --- | --- |
| A transcript with its tape and its times. | The search shows the line that matches. |

The pictures show a local copy with invented recordings.

## 🛠️ Try it

You need Go 1.26.10 or newer, Node and ffmpeg.

```sh
git clone https://github.com/nemesis398/sudr.git
cd sudr
make dev
```

`make dev` starts súðr with fakes beside it: two engines, an identity provider and a WebDAV server. Open <http://127.0.0.1:8090/>, sign in and drop a file on the page. With the fakes you always get the same made-up answer. For real transcripts, point súðr to your whisper server, see [Configuration and deployment](docs/configuration.md).

## 📚 More

- [What súðr does](docs/features.md), in full.
- [The sign-in](docs/sign-in.md): accounts, passwords and an OpenID Connect provider.
- [Configuration and deployment](docs/configuration.md): every key of the JSON file, and the systemd unit.
- [Development](docs/development.md): the tests and the budgets.
- [Known limits](docs/known-limits.md)

## 📄 License

The code is licensed under [AGPL-3.0-or-later](LICENSE).
