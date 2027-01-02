# Immich View

Immich View is an independent Go service for browsing a shared photo and video library from the Immich iOS app. It implements a subset of the Immich 4.0.1 mobile API, including login, timeline sync, metadata search, previews, originals, video playback and optional uploads. There is no Immich web interface, album editing, deletion, face editing or transcoding.

Run [Filestash Indexer](../README.md) separately on the same machine. It owns the SQLite catalog. Immich View reads that catalog directly and needs no indexer credential for basic browsing. For optional semantic search and People, see [shared photo search](#share-photo-search-and-people-with-filestash). The Filestash UI is optional.

**Every account allowed to sign in to this OIDC client sees the same indexed media.** Restrict access at the provider before enabling the proxy. Filestash user permissions and MCP grants do not apply here. Start with a small test library and leave mobile backup off.

## 1. Build and check the catalog

Download the `immich-view` ZIP matching your OS and CPU from [Releases](https://github.com/maintainer64/filestash-indexer-plugin/releases/latest). Check SHA256SUMS and extract to a new folder. Substitute the executable name in the examples below, for instance `immich-view-windows-amd64.exe` on Windows x64.

To build from this directory, with Go 1.26 or newer, run

```sh
go mod verify
go test ./...
go vet ./...
go build -trimpath -buildvcs=false -o immich-view .
```

For Windows use `-o immich-view.exe`. Use absolute paths with the same spelling as the indexer. Keep the original library, index state and thumbnail cache in three separate directories on local storage, without links. The service needs read access to the originals, the cache, `catalog.sqlite`, `catalog.sqlite-wal` and `catalog.sqlite-shm`. The indexer must be running and its database must match the selected root.

These shell examples use the library and state from the [indexer setup](../README.md). Set `thumbs` to an existing private directory containing compatible `thumbnails-v1` files. An empty directory works for testing. To populate it, finish an index scan, stop Immich View and the indexer, run `filestash-indexer previews --root "$root" --state "$state" --cache "$thumbs"`, then restart the indexer.

```sh
root="$HOME/ExampleArchive"
state="$HOME/.example-index"
thumbs="$HOME/.example-previews"
./immich-view check --root "$root" --db "$state/catalog.sqlite" --thumbnails "$thumbs"
```

The command reports visible photo and video counts, how many of the first ten visible items have cached previews and the number of Live Photos (`livePhotos`, included in `photos`). A cache miss returns 404 on the thumbnail route. It never triggers a read of the original. The cache holds JPEG previews up to 400 pixels per side. If you use the Windows Filestash profile, pass the same cache directory as `FILESTASH_THUMBNAILS`. The standalone preview builder supports a subset of image formats.

### Live Photos already in the library

Keep both original files in the same folder. An indexer with the `live_pairs` view can recognize a still and a video by their matching embedded Apple content identifier. The filenames can differ. Matching names alone are insufficient. The gateway uses the indexer's results in viewing mode as well as upload mode. Older catalogs still support pairs recorded by the uploader.

The timeline, statistics and search show one photo for each pair. Use `{"isMotion":true}` with `POST /api/search/metadata` to find Live Photos. The photo's `livePhotoVideoId` points to a hidden video that syncs with the app. A signed-in client can play the original clip with `GET /api/assets/<video-id>/video/playback`, including HTTP byte ranges. The photo's original remains available separately.

Both files must be in the selected folders, fully indexed and at their recorded versions. A pending folder move, missing file or replacement can temporarily remove a link. After the indexer finishes, sync again. Explicit upload links take priority over inferred matches while both upload receipts are current.

## Share photo search and People with Filestash

Use matching versions of the two services. The integration is optional and disabled until configured. All accounts using this shared library will see the same visible face groups, names and portraits. The phone stores synchronized metadata and may cache thumbnails locally. Confirm that this is appropriate for all OIDC users before enabling it.

1. Set up [local photo analysis](../docs/smart.md) and enable description search and face grouping in the indexer. Start with the 500-photo sample. Semantic results and faces are limited to the images already analyzed. New uploads enter the analysis queue automatically only when manual-only mode is off.
2. Generate a dedicated random credential outside the library and cache. Use at least 32 random bytes encoded as hex or Base64 in a private text file readable only by the two service accounts and administrators. Keep the API, administration and MCP credentials separate.
3. Append `--photo-search-token-file /absolute/path/immich-rank.token` to both `serve` commands. Start the indexer first. If its port differs from 8335, also pass `--indexer-port PORT` to Immich View. The service calls only `127.0.0.1` and validates the catalog root. Keep the indexer API on loopback. Its private `POST /v1/photo-search` accepts just a query or a current thumbnail reference and returns ordered asset UUIDs.
4. If the reverse proxy uses an allowlist, permit `POST /api/search/smart` alongside metadata search, the existing sync routes and authenticated GETs under `/api/people` and `/api/search/person`. Keep destructive methods blocked. Restarting Immich View invalidates sessions, so sign in again and let the iPhone complete synchronization.
5. Enter a description in the Immich search field, or select a portrait in People. Search uses the same text model and ranking as Filestash. Immich matches file names without disclosing parent directories. The app can also find similar photos using an indexed image as the query. Portraits are cropped from cached JPEGs in memory. Missing previews never trigger reads of originals.

The bridge implements the [4.0.1 mobile search requests](https://github.com/immich-app/immich/blob/v4.0.1/mobile/lib/infrastructure/repositories/search_api.repository.dart) and sends people and face associations through [mobile sync](https://github.com/immich-app/immich/blob/v4.0.1/mobile/lib/infrastructure/repositories/sync_api.repository.dart). Unnamed groups appear in People, search, photo details and mobile sync once they have three distinct visible photos. Repeated detections and paths to the same indexed photo count once. Named groups remain available with even one visible photo. Earlier observations stay in the index. The next sync after the third match includes the earlier photos too. Use the Windows Filestash timeline to rename a group, merge groups or pick a different portrait from its photos. Hide or split groups in local Filestash administration. Edits to people from the phone are unsupported. To disable these features, turn off the corresponding modules in Filestash, sync existing phones and remove the optional flags from both services. Local device caches can outlive a server session.

## 2. Configure login and run the service

Register a **public** OIDC client. Require authorization code flow with PKCE S256, no client secret, explicit consent and multi-factor authentication. Set the exact redirect URI to `app.immich:///oauth-callback` including all three slashes. Allow `openid profile email`. See the [example client entry](client.example.yml).

The provider must support HTTPS discovery, RS256 ID tokens with a single audience, and a UserInfo response containing the same subject and a nonempty email. Configure the exact issuer, including any path and trailing slash. Discovery runs at startup and must return HTTPS authorization, token, UserInfo and JWKS endpoints. The service rejects redirects for its own HTTP requests to the provider.

Replace the example domains with your own. Use a dedicated HTTPS origin without a path, query, credentials or fragment. The optional `--alias` flag can be repeated. Each accepted host keeps its own discovery URL and host-only cookies. The default client ID is `immich-view`.

```sh
./immich-view serve --root "$root" --db "$state/catalog.sqlite" --thumbnails "$thumbs" \
  --external-url https://photos.example.org --alias https://media.example.org \
  --oidc-issuer https://id.example.org --oidc-client-id immich-view
```

Replace `serve` with `check` to test discovery without opening listeners. Omit all URL and OIDC flags from `check` to test the catalog alone.

## 3. Connect a reverse proxy

The mobile API listens on `127.0.0.1:8339`. Terminate HTTPS on the same host, preserve the external Host header including any nonstandard port, and overwrite `X-Forwarded-Proto` with `https`. Use certificates trusted by the phone for every configured host. Restrict the proxy to your intended users or network.

Example Nginx server block for the two names above. Replace the certificate paths. Only the exact upload route accepts large streamed requests.

```nginx
server {
    listen 443 ssl;
    server_name photos.example.org media.example.org;
    ssl_certificate     /etc/nginx/tls/photos.crt;
    ssl_certificate_key /etc/nginx/tls/photos.key;

    proxy_http_version 1.1;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-Proto https;
    proxy_buffering off;
    client_max_body_size 1m;

    location = /api/assets {
        client_max_body_size 8193m;
        proxy_request_buffering off;
        proxy_read_timeout 7300s;
        proxy_send_timeout 7300s;
        proxy_pass http://127.0.0.1:8339;
    }

    location / {
        proxy_pass http://127.0.0.1:8339;
    }
}
```

Keep the separate admin listener on port 8340 out of the proxy. Validate the proxy configuration, then check `GET /api/server/ping` for `{"res":"pong"}` and `GET /api/users/me` for HTTP 401 before login. In Immich enter the HTTPS origin without `/api`, select **OpenID Connect** and sign in. Try opening a photo and seeking through a video. Originals support HEAD and HTTP Range. Playback requires a codec supported by the phone.

Sessions expire after seven days and live only in memory. Restarting the service signs out everyone. For immediate revocation, remove access at the provider and restart Immich View. Existing phone caches may remain.

## 4. Optional uploads and local administration

With just the flags above, media access is read-only. To add upload support, first create the following directories.

| Directory | Purpose |
| --- | --- |
| `$root/Immich` | Writable destination. The indexer must include either the whole library or the entire `Immich` subtree. |
| `$HOME/.example-stage` | Private temporary storage on the **same filesystem** as the destination, outside the library. |
| `$HOME/.example-receipts` | Private writable state for `uploads.sqlite`, separate from staging, originals, index and cache. |

Restrict write access to the service and trusted administrators. Make sure the indexer can read published files. For admin controls, generate a dedicated high-entropy token in a private, regular file outside the library. Use at least 32 random bytes encoded as hex, on one line. Keep it separate from indexer tokens and share it only with the local administrator or the Filestash admin backend.

Append the following flags to both `check` and `serve`. The first two must be supplied together. The third enables the local control API.

```sh
--upload-stage "$HOME/.example-stage" --upload-state "$HOME/.example-receipts" \
  --admin-token "$HOME/.example-keys/immich-admin.token"
```

A fresh store starts in viewing mode. In the [Windows Filestash profile](../filestash/windows/README.md), point `--admin-token` at the same `immich-admin.token` file under `FILESTASH_KEYS` and use the local Immich admin page to change modes. Without Filestash, use the loopback API directly.

Both control endpoints require a single bearer header and reject cookies, Origin, forwarded client IP and query parameters. `GET http://127.0.0.1:8340/v1/admin/live-pairs` lets the local Filestash backend read current same-account upload pairs. It returns a JSON array with library-relative `photo` and `video` paths, `photo_stamp`, `video_stamp`, `photo_bytes`, `video_bytes`, `photo_modified_ms` and `video_modified_ms`. The endpoint uses catalog and receipt data only and omits inferred pairs. Keep it private because the paths can identify users and folders.

Use `GET http://127.0.0.1:8340/v1/admin/immich` to read settings. POST the complete JSON object to that URL with the current `revision` and `Content-Type: application/json`. For example, if GET returned revision 1, this enables uploads.

```json
{"enabled":true,"uploads":true,"folder":"Immich","layout":"quarter","revision":1}
```

Set `uploads` to false to return to viewing mode. Set both booleans to false to return 503 on the mobile API. Settings persist across restarts. A stale revision returns 409. Saving while a transfer is in progress can prevent it from committing. A download already in progress may finish.

- Only authenticated `POST /api/assets` adds files. Manual uploads and automatic backup use the same endpoint. Disable backup in the app for manual uploads. The service cannot erase or overwrite media. Keep an independent verified backup before freeing space on the phone.
- The destination is `Immich/<account>/<year>/Q1` through `Q4`. One optional subfolder under `Immich` is allowed. Use `"layout":"month"` for `01`–`12`. The server uses the phone's `fileCreatedAt` in the server's local timezone. Changing the layout leaves existing files in place. On Linux, the indexer uses the file modification time for the timeline. Edited media may therefore appear under a different date in the timeline.
- Supported uploads are HEIC, HEIF, JPEG, PNG, WebP, GIF, MOV, MP4 and M4V. For a Live Photo, upload the motion video first, then send its ID as `livePhotoVideoId` with the still under the same account. Retrying the still can attach a missing motion clip or repair a link after the video is restored. The maximum is 8 GiB per file and three concurrent transfers. New uploads require at least 34 GiB free. After a crash, inspect any `iv-*.part` files with the service stopped.
- Published files appear after indexing. Windows watches for changes by default. On Linux and macOS, request [reconciliation](../docs/api.md#administration) or restart the indexer. Metadata requests check for catalog changes on demand. Media reads recheck the indexed scope and version.

## Existing data and upgrades

Stop Immich View before backing up its state. Keep the originals, index state and upload state together in your backup plan. The upload database stores settings, account folders, per-account SHA-256 receipts and Live Photo associations. Reuse the same upload state and preserve existing paths, including older `iPhone/` folders. Repeated uploads use receipts for the same account and unchanged file version. There is no library-wide duplicate search on upload.

Keep the issuer and provider subject stable to preserve user identities. Keep the same library root, relative paths and file versions to preserve asset IDs. Moving or editing an original can change its ID and break retry detection or Live Photo links. When replacing the service, pass every previous public origin explicitly, verify with `check`, then start `serve` and sign in again. Removing the proxy and stopping Immich View leaves the indexer and Filestash operational.

## Video duration

The timeline and mobile sync read milliseconds from the matching indexed file version. An unknown duration is null. A completed duration update is delivered on the next sync for the existing asset ID. No re-upload or manual reset of the client database is needed. For older libraries see the [one-time metadata job](../docs/api.md#video-durations).
