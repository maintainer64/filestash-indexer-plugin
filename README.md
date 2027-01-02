# Filestash Indexer

**[Скачать для Windows, Linux и macOS](https://github.com/maintainer64/filestash-indexer-plugin/releases/latest) · [Подробная инструкция на русском](docs/README.ru.md) · [MCP на русском](docs/mcp.md)**

Browse a local archive as a single timeline in [Filestash](https://github.com/mickael-kerjean/filestash). Pick a date range, search across folders, or find byte-identical copies with their full relative paths. Keep the SQLite catalog, access keys and thumbnail cache outside the originals.

Use the regular search field in a folder or the timeline. It always searches file names and paths. With [local photo analysis](docs/smart.md) enabled, it can also find a named person, a place or a scene such as `sunset by the sea`. On Windows x64, install **Search by description** to match multilingual queries with SigLIP 2. You can analyze cached thumbnails or request larger frames decoded from originals. To group faces, install **People** separately. The models run in the indexer and are off by default. Weights are separate downloads. [InsightFace limits the supplied Buffalo L models to non-commercial research](https://github.com/deepinsight/insightface/blob/master/model_zoo/README.md).

## Choose your services

| Service | What it does | Installation |
| --- | --- | --- |
| **Indexer** | Owns the SQLite catalog, duplicate detection and thumbnail queue. Optional scoped MCP access and Prometheus metrics. | Start here with the indexer ZIP. |
| **Filestash** | Adds the feed and admin tools. Choose the [read-only local viewer](filestash/README.md), standard overlay or [writable Windows profile](filestash/windows/README.md) with OIDC, previews, duplicate cleanup and gateway settings. | Download [Windows x64](https://github.com/maintainer64/filestash-indexer-plugin/releases/latest/download/filestash-windows-amd64.zip) and install the pinned FFmpeg helper, or build a profile from source. |
| **[Immich View](immich/README.md)** | Serves a shared timeline and optional uploads to the Immich iOS app over HTTPS. Reads the same catalog and thumbnail cache. | Start the separate gateway with its own OIDC client. Viewing only by default. |

All three run independently. The indexer works on its own. The gateway requires a running indexer and can run without Filestash. Its mobile API implements part of the Immich protocol. This is an independent community project.

### Live Photos

Update the indexer first, then use Filestash and Immich View from the same release. Keep the current state, cache and originals. The indexer recognizes one HEIC, HEIF or JPEG still and one MOV in the same folder with the same embedded Apple content ID. Renaming a file is fine. Missing IDs and ambiguous groups stay separate. An explicit Immich upload association takes priority. Both originals remain independently accessible on disk.

In Filestash, press **LIVE** on a feed tile to play the motion clip on demand. Use **Videos** to find the separate MOV. Sync the Immich app to see the pair as one photo with motion playback. Viewing works with uploads disabled.

The first upgrade queues existing MOV metadata in the background. Only folders with identified videos need still metadata. Results persist per file version, including misses. Each probe reads up to 512 KiB. The metrics `library_live_metadata_pending` and `library_live_photos` report work left and matches by metadata. The local file API opts in with `live=1`. A backend that checks permissions before hiding a video can request `live=1&companions=1` to receive both rows with `live_video` and `live_still` in the unfiltered feed. MCP and duplicate reports keep their original per-file semantics.

## 1. Download

Choose a **filestash-indexer** ZIP and download [SHA256SUMS](https://github.com/maintainer64/filestash-indexer-plugin/releases/latest/download/SHA256SUMS) from the same release. The binaries are unsigned. Compare the hash before extracting into a new directory outside your library.

| Platform | Intel / AMD 64-bit | ARM64 |
| --- | --- | --- |
| Windows | [x64](https://github.com/maintainer64/filestash-indexer-plugin/releases/latest/download/filestash-indexer-windows-amd64.zip) | [ARM64](https://github.com/maintainer64/filestash-indexer-plugin/releases/latest/download/filestash-indexer-windows-arm64.zip) |
| Linux | [x64](https://github.com/maintainer64/filestash-indexer-plugin/releases/latest/download/filestash-indexer-linux-amd64.zip) | [ARM64](https://github.com/maintainer64/filestash-indexer-plugin/releases/latest/download/filestash-indexer-linux-arm64.zip) |
| macOS | [Intel](https://github.com/maintainer64/filestash-indexer-plugin/releases/latest/download/filestash-indexer-darwin-amd64.zip) | [Apple silicon](https://github.com/maintainer64/filestash-indexer-plugin/releases/latest/download/filestash-indexer-darwin-arm64.zip) |

For the optional phone gateway, download `immich-view-<system>-<arch>.zip` from [the same release](https://github.com/maintainer64/filestash-indexer-plugin/releases/latest) and extract it separately. For example, on Windows x64 choose `immich-view-windows-amd64.zip`. Follow the [gateway guide](immich/README.md) before connecting the phone. The [Windows Filestash build](filestash/windows/README.md) has its own dependencies, including an external noncommercial OIDC plugin. The ZIPs contain the build scripts for that profile.

On Windows use `Get-FileHash -Algorithm SHA256 .\filestash-indexer-windows-amd64.zip`. On Linux use `sha256sum`, on macOS `shasum -a 256`, followed by the ZIP name. If your OS blocks unsigned executables, you can build the source locally.

## 2. Run the indexer

Use an existing, small, dedicated folder for the first run. These examples use `ExampleArchive` in your home folder. Replace it with your own. Everything under it is in scope by default. Do not choose a drive root, home folder or any directory containing secrets. Use a private local disk for state. The parent must exist, and the new state folder must not already exist. Run the commands from the extracted ZIP.

**PowerShell**

```powershell
$exe = '.\filestash-indexer-windows-amd64.exe'
$root = Join-Path $HOME 'ExampleArchive'
$state = Join-Path $HOME '.example-index'
& $exe version
& $exe init --root $root --state $state --admin
& $exe serve --root $root --state $state --token-file "$state\api.token" --admin-token-file "$state\admin.token"
```

**Linux and macOS** — select your binary, e.g. `./filestash-indexer-darwin-arm64` on Apple silicon.

```sh
exe=./filestash-indexer-linux-amd64
root="$HOME/ExampleArchive"
state="$HOME/.example-index"
chmod +x "$exe"
"$exe" version
"$exe" init --root "$root" --state "$state" --admin
"$exe" serve --root "$root" --state "$state" \
  --token-file "$state/api.token" --admin-token-file "$state/admin.token"
```

Run `init` **once**. It creates the database, service token and optional administrator token without scanning. Stop on any error. For a feed without administration, omit `--admin` and `--admin-token-file` everywhere. Keep the terminal with `serve` open. Use Ctrl+C to stop. To restart, use the same paths and just run `serve`.

- `serve` checks the selected directories once at startup. A first pass publishes the list, then verifies duplicates. There is no hourly scan. Windows subscribes to file events, queues work in SQLite and reconciles after notification gaps. Linux and macOS use startup and manual reconciliation.
- For a one-off JSON report, use `scan --root ABS --state ABS` **instead of** `serve`. Use one writer per state directory. To verify the results, put equal nonempty files in two different test folders and look for one group after verification completes.
- Try `curl -i http://127.0.0.1:8335/healthz` in a second terminal. HTTP 200 indicates a live process. See the [HTTP API](docs/api.md) to check completion, filter files, request maintenance or monitor activity.

## 3. Add the Filestash UI

Optional. Install Git, Python 3.11+ with SQLite and Go 1.27.x. Building requires internet access. From a second terminal in the extracted directory, run the following. Choose a **new** build folder outside the library. The helper fetches [this Filestash revision](https://github.com/mickael-kerjean/filestash/tree/086af95ca498141a3bfebfdbef694a2bd53b541b), installs the overlay in that checkout, runs tests and builds the viewer. It keeps the modified source under `source/`.

```powershell
py -3 scripts/build_ui.py --output "$HOME\filestash-build"
py -3 scripts/start_ui.py --build "$HOME\filestash-build" --state "$HOME\.example-index" --admin
```

```sh
python3 scripts/build_ui.py --output "$HOME/filestash-build"
python3 scripts/start_ui.py --build "$HOME/filestash-build" --state "$HOME/.example-index" --admin
```

1. Set a strong password immediately at [Admin setup](http://127.0.0.1:8334/admin/setup) on the same trusted machine. The helper enables **Local** in a dedicated `filestash` profile under the private state directory.
2. Sign in at [Local](http://127.0.0.1:8334/) with that password. Open **Feed** from a folder and switch on subfolders. **Dates** includes both days. **Duplicates** compares the entire indexed selection. Marking results only estimates space.
3. In [Indexer](http://127.0.0.1:8334/admin/indexer), enter one existing relative folder per line or a single dot for all. **Check** reuses valid fingerprints. **Rebuild** rechecks contents and can keep disks busy. The folder filter controls catalog inclusion. Anyone signed in to Local can still browse the entire root.
4. On later starts, run `serve` and `start_ui.py`. Use `--indexer-port N` on the helper if you changed `--port N` on the server. Keep the UI and API on loopback. Use separate credentials for each trust level.

For an existing source build see [manual integration, compatibility and rollback](filestash/README.md). The standard profile preserves upstream backend permissions and network bindings. Only the supplied local-only build restricts file access to a read-only root.

## 4. Optional features

- [Configure MCP](docs/mcp.en.md). Enable `--mcp-port 8338` on the server, then issue folder-scoped expiring credentials in [MCP tokens](http://127.0.0.1:8334/admin/mcp) or via the CLI. Metadata is the default. Cached previews and original reads are separate opt-ins. Keep `api.token` and `admin.token` out of AI clients.
- To prepare MCP thumbnails, stop the server after an index completes and run `previews --root ABS --state ABS --cache ABS`. Use a separate, private, hard-link-capable local directory. Restart with `--mcp-port 8338 --mcp-cache ABS`. The budget is 12 GiB by default, adjustable from 1 to 20 GiB. Existing entries are preserved. This cache is independent of Filestash’s on-demand browser previews.
- `--metrics-port 8337` exposes aggregate counters on a separate loopback listener. Only enable it on a trusted host.

## 5. Updates, support and source

Stop the viewer and indexer before copying the entire private state folder for backup. Extract a new release separately, rebuild the optional viewer in a new directory and reuse your original root and state. To roll back, stop both, restore the matching state backup and previous binaries, and recheck MCP grants before enabling clients. A restored database can also restore revoked grants.

When [reporting an issue](https://github.com/maintainer64/filestash-indexer-plugin/issues), include the version, OS, architecture, backend profile and a small synthetic reproduction. Omit tokens, databases, private paths and real file listings.

Build the indexer from a source checkout with Go 1.26+.

```sh
go mod verify
go vet ./...
go test ./...
go build -trimpath -o filestash-indexer .
```

Run `go vet ./...` and `go test -count=1 ./...` in **both** the root and the independent `immich/` module. To verify the two binaries together, run `python3 scripts/check_catalog.py /path/to/filestash-indexer /path/to/immich-view`. The check uses temporary media and its own SQLite database.

### Releases

From a clean checkout with Go 1.27.x and Python 3.11+, run `python3 scripts/release.py vX.Y.Z` with a numeric version. Each component has six targets. The script checks the [indexer notices](THIRD_PARTY_NOTICES.txt) and [gateway notices](immich/THIRD_PARTY_NOTICES.txt). Run `python3 scripts/notices.py` from the root or `python3 ../scripts/notices.py` from the gateway directory to review dependency changes.

Pushing a version tag such as `v0.3.0` runs the [test and release workflow](https://github.com/maintainer64/filestash-indexer-plugin/blob/main/.github/workflows/ci.yml). It publishes the two sets of standalone ZIPs and SHA256SUMS only after tests and the Windows profile build pass. The indexer and gateway ZIPs include both services' sources. The Windows x64 Filestash archive includes its versioned source and a separate FFmpeg installer. See [GNU AGPL version 3](LICENSE) and the [upstream Filestash project](https://github.com/mickael-kerjean/filestash).
