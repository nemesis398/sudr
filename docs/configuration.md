# ⚙️ Configuration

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
