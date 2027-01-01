# Filestash integration

Add **Feed** and **Duplicates** to the Filestash file manager. The browser uses the existing Filestash session. Only the server reads the indexer token. The two profiles on this page have no duplicate cleanup action. For writable shared storage with OIDC, preview workers, confirmed duplicate deletion and optional [Immich View](../immich/README.md) controls, see the separate [Windows profile](windows/README.md). Apply only one profile to a fresh source tree.

For a single-user library on this computer, build the **local-only** profile below. It binds HTTP to IPv4 loopback, supports one read-only Local backend and uses the embedded Filestash UI. It includes pure Go image previews on demand. It does not run a background thumbnail generator.

## Quick start

With the indexer running, use the [build](../scripts/build_ui.py) and [start](../scripts/start_ui.py) helpers from the repository root. Pick a new build directory outside your library and pass the private state directory created by `filestash-indexer init`.

```sh
python3 scripts/build_ui.py --output "$HOME/filestash-build"
python3 scripts/start_ui.py --build "$HOME/filestash-build" --state "$HOME/indexer-state"
```

This creates a private profile inside the indexer state and enables Local on first use. Set the administrator password at [setup](http://127.0.0.1:8334/admin/setup) and sign in to [Local](http://127.0.0.1:8334/) with it. Add `--admin` to the start command only if the indexer is running with a separate admin token. The remaining instructions cover manual builds and configuration.

## Build from a clean checkout

Use Git, Python 3.9+ and Go 1.27. Run from the root of this repository. The installer checks the exact upstream commit and requires a clean working tree. Use a new checkout each time.

```sh
git clone -c core.autocrlf=false https://github.com/mickael-kerjean/filestash.git filestash-src
git -C filestash-src checkout --detach 086af95ca498141a3bfebfdbef694a2bd53b541b
python3 filestash/apply.py --local-only filestash-src
cd filestash-src
go generate ./server/pkg/env ./server/pkg/mime
go test ./server/plugin/plg_indexer ./server/plugin/plg_backend_local ./server/pkg/admin
CGO_ENABLED=0 go build -tags fts5 -o dist/filestash ./cmd
```

In PowerShell, use `py -3` for Python and run these last two commands in place of the build line.

```powershell
$env:CGO_ENABLED = "0"
go build -tags fts5 -o dist/filestash.exe ./cmd
```

The executable includes the web assets. Keep `DEBUG` unset. Run the app from a trusted directory with separate private writable state. Keep your previous binary and configuration to roll back.

## Connect the two processes

First start [filestash-indexer](../README.md) on the same computer with `serve --root ABS --state ABS --token-file ABS`. Use the `api.token` created by `filestash-indexer init`. Use a real library directory, never a drive root. Use separate directories for the library, indexer state and Filestash state. Keep credentials, backups and databases outside the library. Use an account that has read-only access to the originals.

In a second terminal set the following variables for **Filestash**. Replace the paths with your own. The examples assume an existing library, initialized indexer and fresh Filestash state.

```sh
umask 077
export FILESTASH_INDEXER_ROOT="$HOME/Pictures"
export FILESTASH_INDEXER_TOKEN_FILE="$HOME/indexer-state/api.token"
export FILESTASH_PATH="$HOME/filestash-state"
mkdir -p "$FILESTASH_PATH/cache" "$FILESTASH_PATH/state/config" \
  "$FILESTASH_PATH/state/db" "$FILESTASH_PATH/state/plugins" "$FILESTASH_PATH/state/log"
./dist/filestash
```

```powershell
$env:FILESTASH_INDEXER_ROOT = "$HOME\Pictures"
$env:FILESTASH_INDEXER_TOKEN_FILE = "$HOME\indexer-state\api.token"
$env:FILESTASH_PATH = "$HOME\filestash-state"
"cache","state/config","state/db","state/plugins","state/log" | ForEach-Object {
    New-Item -ItemType Directory -Force -Path (Join-Path $env:FILESTASH_PATH $_)
}
.\dist\filestash.exe
```

1. Open [Filestash setup](http://127.0.0.1:8334/admin/setup) on this machine and set a strong administrator password. Complete setup before allowing anyone else to access the machine.
2. In **Storage**, enable **Local**, save and open [the file manager](http://127.0.0.1:8334/). Sign in with the admin password or a distinct `LOCAL_BACKEND_SECRET` supplied privately to the Filestash process. Never reuse either service token as a password. The local-only profile maps `/` to the configured library.
3. Open **Feed** from a folder or go to [/library](http://127.0.0.1:8334/library). Search, filter by kind, include subfolders and change list or grid view. **Dates** includes both end dates. Created and modified dates use your browser's time zone. Filename dates use the initial `YYYY-MM-DD` in a name. **Duplicates** shows groups across the indexed folders. Extra logical bytes can exceed the disk space you would recover. Reload the report after the index changes. Controls use Russian for Russian browser locales and English otherwise.

In **All** without search or date filters, a recognized Live Photo appears once with a **LIVE** button. Keep the photo and MOV with matching Apple identifiers in the same folder. Click or tap the button, or focus it and press Enter or Space, to play the muted video in the grid or list. Press it again or use Esc to stop. Selecting the photo still opens the picture. If the browser cannot play the movie, use **Open video** to access the original. Choose **Videos** to browse the MOV files separately. Grouping leaves the original files, file counts and duplicate report unchanged.

If the indexer uses another `--port`, set `FILESTASH_INDEXER_PORT` to that port. The default is `8335`. Restart Filestash after changing the environment or rotating a token.

### Optional admin controls

Create a separate `admin.token` with `init --admin` when initializing a new indexer. Pass its absolute path as `--admin-token-file` to the indexer and as `FILESTASH_INDEXER_ADMIN_TOKEN_FILE` to Filestash. Open [Indexer](http://127.0.0.1:8334/admin/indexer) or [MCP tokens](http://127.0.0.1:8334/admin/mcp) from the admin session on loopback. Omit both settings to leave those controls disconnected. The feed uses only the ordinary API token.

### Access and troubleshooting

- Give access only to users entitled to the entire library. Selecting indexed folders controls the catalog. The Local file manager can still browse the full configured root. The local-only backend rejects writes, creation, renames and deletion and uses Go's `os.Root` to prevent path and symlink escapes. Keep external mounts and hard links to sensitive files out of that tree.
- If the buttons are absent, check the Local connection and absolute paths. Shares, other backends, subfolder sessions and custom path authorization middleware are excluded. The server checks directory identity and individual file metadata before returning paths.
- If the feed is unavailable, check the service, token and port. Both processes must see the same canonical root path. Every successful indexer response must supply a matching `X-Indexer-Root-SHA256` header. Stop both processes before replacing or moving a library.
- To roll back, stop this build and restore the previous executable with its own state and environment. Keep the indexer database separate. The installer edits only the disposable source checkout.

## Existing full Filestash builds

Omitting `--local-only` keeps the upstream plugin list, Local backend, network bindings and build dependencies. Follow the pinned upstream build instructions for that profile. The stock Local plugin is already compiled in. Enable it in **Storage** and enter the exact canonical library path with a trailing slash, e.g. `/srv/library/` or `/D/Photos/` for a Windows drive. The matching session gets the feed.

**Stock Local can choose other paths and modify files with the process's permissions.** The feed checks restrict catalog results only. Use this profile only where you already trust Local users with all files accessible to Filestash, including credentials. Do not expose it to untrusted users. The local-only profile is the safer choice for a dedicated viewer.
