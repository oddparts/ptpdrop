# ptpdrop

`ptpdrop` pulls photos and videos from Canon Wi-Fi cameras over PTP/IP and lands
them atomically in local destination folders without writing to the camera or
changing its settings.

The repository also hosts **`ptpip`**, a zero-dependency Go library for PTP/IP
(CIPA DC-X005), PIMA 15740 (`ptp`, `ptpusb`), and Canon Wi-Fi extensions (`canon`).
See [ptpip/README.md](ptpip/README.md) for the library packages and examples.

## What `ptpdrop` does

- Connects to Canon cameras over Wi-Fi PTP/IP (TCP port 15740), one session per
  camera at a time.
- Enumerates the card using cached metadata and Canon batch info where available,
  with live `GetObjectHandles` ground truth so additions and removals stay exact.
- Stages downloads as `.part` files, verifies size before commit, sets capture
  modification times, and renames atomically into place.
- Never overwrites existing destination files and records upload history in a
  local SQLite ledger (`state_dir`) so restarts and reconnects don't re-pull.
- Per-camera modes: `all`, `protected`, `camera_list`, or `manual` (on-demand pull
  via `ptpdrop pull` or the HTTP API).
- Optional `ntfy` notifications and a local status UI / API.
- Safe defaults: `remote_mode = false` and `event_mode = false` by default — no
  clock sets, deletes, or property writes unless you explicitly opt in.

## Library (`ptpip`)

`ptpip` is a nested Go module with **zero non-standard-library dependencies**
(including its tests). `oddparts.dev` serves the `go-import` meta tag for
`oddparts.dev/ptpdrop`, so once a `ptpip/v*` tag is published you can run:

```sh
go get oddparts.dev/ptpdrop/ptpip@latest
```

For development against a local checkout, use a `replace` directive — see
[ptpip/README.md](ptpip/README.md#getting-the-module-into-another-project).

Subpackages include `ptp` (PIMA datasets, properties, objects, sessions),
`canon` (Canon EOS `GetObjectInfoEx` batch metadata, PowerShot, pairing profiles,
SSDP discovery and UPnP advertisement), `ptpcat` (card metadata enumeration),
`ptpfs` (`io/fs.FS` over camera storage), `ptpdl` (atomic file download),
`ptpusb` (PIMA USB transport), and `ptpsim` (in-process PTP/IP simulator).

## Configuration

Copy and edit [deploy/config.example.toml](deploy/config.example.toml):

```toml
state_dir = "/var/lib/ptpdrop"

[web]
listen = "127.0.0.1:8787"

[[cameras]]
name = "eos"
ip = "192.0.2.93"          # camera Wi-Fi IP; use a DHCP reservation
dir = "/srv/photos/import/eos"
extensions = [".CR2", ".JPG", ".MP4"]
mode = "all"                # all | protected | camera_list | manual
layout = "flat"             # flat | year | month | date | folder | camera_year
# poll_interval = "15s"     # optional card scan interval
# chunk_size = 131072       # optional bytes per partial read
```

Pass `--config /path/to/config.toml` to subcommands.

## CLI

Build with Go 1.27+:

```sh
go build ./cmd/ptpdrop
```

| Command | Purpose |
| --- | --- |
| `ptpdrop run --config CONFIG` | Run the daemon (`--log-level`, `--log-format`). |
| `ptpdrop pull --config CONFIG (--camera NAME \| --all) [--force] [--json]` | Bounded one-shot pull (`--timeout` caps total time; `--force` includes already-recorded handles without overwriting files; `--json` outputs a batch summary). |
| `ptpdrop probe --config CONFIG --camera NAME --capabilities` | Read-only capability report as JSON; requires the camera lock (stop the daemon for that camera first). |
| `ptpdrop preview --config CONFIG [--camera NAME] [--live]` | Show where files would land (`--sample` runs offline, `--json` for machine output). |
| `ptpdrop list --config CONFIG --camera NAME [--pending] [--cached]` | List files on a camera and whether they were already imported. |
| `ptpdrop check-config --config CONFIG` | Validate configuration and layout templates offline. |

The HTTP server (`[web] listen`) serves a status UI plus `/healthz`, `/metrics`,
`/api/status`, and `POST /api/cameras/{name}/scan` and `/download` endpoints.
`/api/status` includes live transfer progress and resumable partial counts per camera.
Bind it to localhost or behind your own reverse proxy — it has no built-in auth.

For containers, build [Containerfile](Containerfile) and adapt
[deploy/ptpdrop.container](deploy/ptpdrop.container) (adjust volume paths to
your host).

## Testing

- `cd ptpip && go test -race ./...` — library tests (pure stdlib).
- `go test -race ./internal/... ./cmd/...` — daemon unit tests.
- `test/` holds end-to-end tests against `ptpsim`; CI runs `ci/check`.

## License

BSD-3-Clause for original code (see [LICENSE](LICENSE)). Constant generation and
reference-only sources are documented in
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
