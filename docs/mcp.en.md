# Connect an MCP client to Filestash Indexer

[Русская версия](mcp.md)

The built-in Model Context Protocol (MCP) server lets a local assistant search an indexed folder and find verified duplicates. You can use the standalone binary without a web interface or a Filestash installation. MCP is off until you set `--mcp-port`.

Start with metadata only. For example, a client with access to `Photos/Trips` can answer “Which photos in Sea have identical copies?” without opening the original files. You can grant thumbnail access or full file reads separately.

[Local photo analysis](smart.md) can extend the usual `search_files` query with names, places and multilingual descriptions. Only the enabled features granted to the token participate. Preview and original file access remain separate.

## 1. Start a local server

Choose a small existing test library. The examples use `ExampleArchive` under your home directory with a `Photos/Trips` subfolder. Replace these paths with yours. The indexer needs read access to the library and write access to the parent of the new private state directory. Use absolute paths and keep these directories outside one another.

Run the commands in order from the directory containing the executable. Stop if a command fails. For an existing catalog, skip `init` and use its existing token file. Run only one server per state directory.

### Windows PowerShell

```powershell
$exe = '.\filestash-indexer-windows-amd64.exe'
$root = Join-Path $HOME 'ExampleArchive'
$state = Join-Path $HOME '.example-index'

& $exe init --root $root --state $state
& $exe mcp issue --state $state --name reader --folder 'Photos/Trips' --ttl 24h
& $exe mcp list --state $state
& $exe serve --root $root --state $state --token-file "$state\api.token" --mcp-port 8338
```

### Linux or macOS

Pick the binary for your system, for example `./filestash-indexer-darwin-arm64` on Apple silicon. Give it execute permission if needed.

```sh
exe=./filestash-indexer-linux-amd64
root="$HOME/ExampleArchive"
state="$HOME/.example-index"

"$exe" init --root "$root" --state "$state"
"$exe" mcp issue --state "$state" --name reader --folder 'Photos/Trips' --ttl 24h
"$exe" mcp list --state "$state"
"$exe" serve --root "$root" --state "$state" --token-file "$state/api.token" --mcp-port 8338
```

`init` creates a new private directory, a SQLite catalog and `api.token`. Its parent must already exist. It will refuse even an empty existing state directory. Use the account that will run the server. On Windows the state volume needs persistent ACL support.

`mcp issue` writes `mcp-reader.token` in that private directory. The output contains the path in `token_file`. Save the token in the client's secret store. Give the client just that one secret. Keep `api.token`, the optional `admin.token` and the database private.

`serve` stays in the foreground and indexes in the background. The local service API uses port `8335` by default. The example gives MCP its own port `8338`. Leave this terminal running and use another to test. A new catalog can report `indexed: false` until the first directory walk completes. Duplicate verification may continue afterwards.

## 2. Connect and check access

Use a native client with the following settings.

| Setting | Value |
| --- | --- |
| Transport | MCP Streamable HTTP |
| Endpoint | `http://127.0.0.1:8338/mcp` |
| Authentication | Bearer token from `mcp-reader.token` |
| First request | List tools, then call `catalog_status` with `{}` |

The metadata token should show three tools. Try “Search for photos in Sea, list up to five paths and show their sizes.” Paths start at the granted folder. A result such as `Sea/boat.jpg` refers to `Photos/Trips/Sea/boat.jpg` in the library.

The listener binds to IPv4 loopback. For remote use, forward only the MCP port through an authenticated tunnel. For example, with a configured SSH alias `archive-host` and a verified host key, run the following on the client.

```sh
ssh -N -o StrictHostKeyChecking=yes -o ExitOnForwardFailure=yes \
  -L 127.0.0.1:18338:127.0.0.1:8338 archive-host
```

Use `http://127.0.0.1:18338/mcp` on that client. Keep the service and administration ports private. Avoid placing tokens in URLs, command-line arguments, logs, repository files or chat messages. A client may send names, images and file contents to a model provider. Treat all returned content as untrusted data.

### Optional protocol check with Python 3

The following example uses the standard library and protocol revision `2025-11-25`. Save it as `check_mcp.py` outside the library. It prints available tool names and aggregate status. Run it locally as the state owner with `python3 check_mcp.py "$HOME/.example-index/mcp-reader.token"`, or `py -3 check_mcp.py "$HOME\.example-index\mcp-reader.token"` in PowerShell.

```python
import http.client
import json
import sys
from pathlib import Path

token = Path(sys.argv[1]).read_text(encoding="ascii").strip()
headers = {
    "Authorization": "Bearer " + token,
    "Content-Type": "application/json",
    "Accept": "application/json, text/event-stream",
}

def rpc(method, params, request_id=None):
    msg = {"jsonrpc": "2.0", "method": method, "params": params}
    if request_id is not None:
        msg["id"] = request_id
    conn = http.client.HTTPConnection("127.0.0.1", 8338, timeout=15)
    try:
        conn.request("POST", "/mcp", json.dumps(msg), headers)
        response = conn.getresponse()
        body = response.read()
        if response.status not in (200, 202):
            raise SystemExit(f"HTTP {response.status} on {method}")
    finally:
        conn.close()
    if request_id is None:
        return
    reply = json.loads(body)
    if "error" in reply or reply["result"].get("isError"):
        raise SystemExit(f"{method} failed")
    return reply["result"]

hello = rpc("initialize", {
    "protocolVersion": "2025-11-25",
    "capabilities": {},
    "clientInfo": {"name": "catalog-check", "version": "1"},
}, 1)
headers["MCP-Protocol-Version"] = hello["protocolVersion"]
rpc("notifications/initialized", {})
print([tool["name"] for tool in rpc("tools/list", {}, 2)["tools"]])
status = rpc("tools/call", {"name": "catalog_status", "arguments": {}}, 3)
print(status["structuredContent"])
```

The server uses stateless HTTP with JSON responses. Send a single `Authorization: Bearer <token>` header on every request. Requests with an `Origin` header are rejected. Use the exact `/mcp` path without query parameters. The request body limit is 32 KiB. With this protocol revision send both accepted media types as in the example, then reuse the negotiated protocol version. Check both JSON-RPC errors and `result.isError`.

## 3. Choose permissions

| Client grant | Additional tool | Reads from |
| --- | --- | --- |
| Default | `catalog_status`, `search_files`, `find_duplicates` | Published catalog |
| `--previews` | `get_thumbnail` when `--mcp-cache` is configured | Existing cached JPEG |
| `--originals` | `read_file` | Original file on the library drive |
| `--faces` | Extends `search_files` | Visible group IDs and manually assigned names |
| `--locations` | Extends `search_files` | EXIF including exact GPS coordinates, places |
| `--semantic` | Extends `search_files` | Free-form description search and perceptual similarity |

The three photo grants are independent. An existing `--semantic` grant includes description search as soon as the server enables `description`. Review existing grants before enabling it. `catalog_status.semantic_enabled` means the token has this permission and the server has enabled `description`, `similar` or both. It does not indicate whether CLIP vectors are ready. The server keeps face boxes and embeddings out of MCP responses.

The preview and original file grants are independent. A client with `--originals` can copy every accessible file in full. Grant this only to trusted clients, preferably for a narrow folder and a short lifetime. All MCP tools are read-only. Clients cannot modify files, start scans or issue tokens over MCP.

- `--name` must match `[a-z0-9][a-z0-9_-]{0,63}`. Use a distinct name for each client. Expired records still reserve their names.
- `--folder` is mandatory. Use exact case and forward slashes, without a leading or trailing slash. A single `.` grants access to the entire indexed selection. A narrower grant covers its intersection with that selection, including files added there later. Issuing a key does not check whether the folder exists.
- `--ttl` accepts durations from `1s` to `8760h` and defaults to `720h`. The grant's `expires` field is Unix time in seconds.
- A grant operates independently of any web login. A moved file can remain in the published snapshot until the next update. Revoke a grant promptly if its owner should lose access.

### Optional thumbnails

To build a cache locally, stop `serve` with Ctrl+C. Run the following using the shell variables above. On Windows use the same arguments with `& $exe` and the corresponding absolute paths.

```sh
cache="$HOME/.example-previews"
"$exe" scan --root "$root" --state "$state"
"$exe" previews --root "$root" --state "$state" --cache "$cache"
"$exe" mcp issue --state "$state" --name viewer --folder 'Photos/Trips' --ttl 24h --previews
"$exe" serve --root "$root" --state "$state" --token-file "$state/api.token" \
  --mcp-port 8338 --mcp-cache "$cache"
```

Use a dedicated private cache outside the library and state directories. Let `previews` create it under an existing parent. This explicit operation opens eligible originals. It prioritizes newer images and respects the configured cache budget. It supports JPEG/JFIF, PNG and the first frame of a GIF, up to 32 MiB and 16 million pixels per image, with at most 16,384 pixels per side. The output JPEG fits within 400 × 400 pixels. EXIF orientation is not applied.

Connect with `mcp-viewer.token`. `get_thumbnail` verifies an existing cache entry. A missing or invalid thumbnail returns an error without opening the original. Rerun the offline cache step for new files as needed.

### Optional original reads

For a short export, issue a separate key while the server is running.

```sh
"$exe" mcp issue --state "$state" --name export --folder 'Photos/Trips/Sea' --ttl 2h --originals
```

Connect with `mcp-export.token`. For this key the path is `boat.jpg`. Reading may wake the library drive. The server checks the indexed version and folder selection before returning data. Pending changes, mismatched versions, symbolic links, reparse points and multiple hard links prevent reads.

The preview builder requires hard link support for atomic publication. Use a private cache on NTFS, APFS or ext4.

## 4. Use the tools

These examples show the `arguments` object for `tools/call` using the `Photos/Trips` grant. Use the exact paths returned by `search_files`.

| Tool | Example arguments | Result |
| --- | --- | --- |
| `catalog_status` | `{}` | Snapshot readiness, watch state, file and byte counts, pending paths, enabled rights and `expires_unix` |
| `search_files` | `{"folder":"Sea","kind":"photo","sort":"path","order":"asc","limit":5}` | Relative paths, kinds, byte sizes and filesystem times in Unix milliseconds |
| `find_duplicates` | `{"folder":"Sea","limit":5}` | Groups containing at least two verified copies inside the requested subtree. Counts include all matches in scope, with up to 40 sample paths per group |
| `get_thumbnail` | `{"path":"Sea/boat.jpg"}` | An MCP image block containing a cached JPEG |
| `read_file` | `{"path":"Sea/notes.txt","offset":0,"size":4096}` | One Base64-encoded chunk and its version |

`search_files` always matches `q` against relative paths, including file names, without regard to case. Matches appear once per path. With the appropriate grants, the next matches are person names, `#12` for a group ID or places, followed by photos ranked by description similarity. Sort settings break ties. The explicit filters `person`, `person_name`, `place` and `similar` (photo path relative to the granted folder) narrow these results.

Clients upgrading from older versions should drop the retired `smart` argument and pass search text in `q`. To try a description with a `--semantic` token, install and enable `description` on a Windows x64 indexer and process a sample of cached thumbnails. Send the usual `search_files` arguments.

```json
{"q":"red bicycle by the sea","kind":"photo","limit":10}
```

The description model accepts queries containing at least three letters, up to 256 Unicode characters, without `/`, `\`, `.` or `#`. Other matches remain available when the model is skipped or unavailable. The overall `q` limit is 1,024 UTF-8 bytes.

Use `direct_only: true` to omit subfolders. The supported kinds are `photo`, `video`, `document`, `other` and `all`. Sort by `created`, `modified`, `size` or `path` with `asc` or `desc`. The default is newest creation time first. Linux uses modification time for creation time.

For example, to search for photos whose names begin with a date in June, pass the following arguments.

```json
{"kind":"photo","time_field":"filename","from":"2025-06-01","until":"2025-07-01"}
```

`from` is inclusive and `until` exclusive. `filename` reads the first 10 characters of the file name as `YYYY-MM-DD`. The other choices, `created` and `modified`, accept UTC dates or RFC 3339 timestamps. EXIF capture time does not affect these date filters. For another page pass `next_offset` back as `offset`. Search returns 25 files by default, at most 100. Duplicate search returns 10 groups by default, at most 20. Positions may shift across catalog updates.

For full reads, `size` counts original bytes, from 1 to 65,536, with a default of 16,384. Decode each `data_base64` value separately. Append the bytes in order. Until `eof` is true, send `next_offset` as the next `offset` and the first response's `version` with every request. Check the final byte count against `total_bytes`. If the version changed, discard partial output and restart after the catalog refreshes.

## 5. Optional local administration API

CLI management works without an admin key. To enable HTTP management on a fresh installation, add `--admin` to `init` and `--admin-token-file "$state/admin.token"` to `serve`. Protect this credential like full library access. It can issue grants for originals.

Use `http://127.0.0.1:8335/v1/admin/mcp` on the service port. Authenticate every request with the separate administrator Bearer token. Use a trusted local program without an `Origin` header and set `Content-Type: application/json` on POST. Keep responses out of logs.

- `GET` returns `{"clients":[...]}` with `name`, `folder`, `previews`, `originals` and `expires`. It includes expired grants. Tokens and hashes are omitted.
- `POST` the example below to issue a key. The only copy returned by the API is in the response's `token` field. Store it securely immediately. No token file is created. `ttl_hours` accepts an integer from 1 to 8760 and defaults to 720. Both permissions default to false.
- `POST {"action":"revoke","name":"reports"}` returns `{"revoked":true}`. HTTP revocation leaves any CLI token file in place.

```json
{
  "action": "issue",
  "name": "reports",
  "folder": "Photos/Trips",
  "ttl_hours": 24,
  "previews": false,
  "originals": false
}
```

An invalid request returns 400, a missing client on revoke returns 404 and a duplicate name returns 409. If the issue response is lost, revoke the grant and issue a new one.

## 6. Troubleshoot, rotate or uninstall

| Symptom | What to check |
| --- | --- |
| Connection refused or 404 | Confirm `serve` is running with `--mcp-port`. Use the MCP port and `/mcp` without a trailing slash |
| 401 or 403 | Check the client token, expiration and system clock. Use a native client without browser `Origin` |
| Empty or outdated search | Check `catalog_status`, exact folder spelling and the indexed selection. Windows watches by default. Linux and macOS index on startup without scheduled rescans. To refresh, restart `serve` or use the authenticated admin `POST /v1/admin/reconcile` with `{}` |
| Missing optional tool | Check `previews_enabled` and `originals_enabled`. For thumbnails also check the cache path. Reconnect with the right token |
| Client name unavailable | Revoke the old record first. CLI issuance also refuses to overwrite a file that already exists |

Run `mcp list` and `mcp revoke` from a second terminal on the server with the same executable and state paths. Revoke by name, for example with `"$exe" mcp revoke --state "$state" --name reader` or `& $exe mcp revoke --state $state --name reader`. CLI revocation removes a matching issuance file if still present. Deleting a file alone does not revoke a grant. Revocation applies to the next HTTP request. An in-flight request may finish.

To rotate a key, issue a new name, switch clients, test access and revoke the old name. Review grants before restoring a backup, as it may contain previously revoked keys.

To disable MCP, revoke unused grants, remove the client configuration and stored secrets, close any tunnel, then restart `serve` without `--mcp-port` and `--mcp-cache`. To uninstall the standalone indexer as well, stop the process and any service that relaunches it. Remove its executable. After checking your backups, remove only dedicated state and cache directories you no longer need. Keep the original library intact.
