# ⚠️ Known limits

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
