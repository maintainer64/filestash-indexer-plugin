# Filestash for Windows

This optional build runs a shared, writable file library behind HTTPS with OpenID Connect. It includes the feed, duplicate cleanup, photo and video previews, document viewers, background thumbnail processing and local administration for the indexer, MCP and [Immich View](../../immich/README.md). File clicks open a new tab. Preview and cache work runs in the Filestash process. The indexer and Immich View run separately.

**Everyone admitted by the identity provider can see and change the entire shared root.** Use this profile only with trusted accounts. Start with a disposable test library. For a read-only viewer on one machine, follow the [local-only instructions](../README.md) instead. Use one Filestash profile at a time.

## 1. Build

Use Git, Go 1.27.x, Python 3.11+ and a clean checkout. This script fetches [Filestash at a pinned revision](https://github.com/mickael-kerjean/filestash/tree/086af95ca498141a3bfebfdbef694a2bd53b541b) into a temporary directory. It applies both patches, installs the templates, verifies external inputs, runs tests and builds a Windows x64 ZIP. From the repository root run

```powershell
py -3 filestash/windows/build.py --output filestash.zip
Get-FileHash .\filestash.zip -Algorithm SHA256
Expand-Archive .\filestash.zip -DestinationPath .\windows-bin
```

Keep both executables and the notices together, outside the shared root. Restrict writes to the binaries to administrators. The server checks the bundled FFmpeg hash at startup. To test just the overlay, use `--test-only`. To provide local inputs, see `--help` for `--source`, `--plugin`, `--ffmpeg` and `--packages`. The last option expects the pinned archives listed in [office.py](office.py), as named by `npm pack --ignore-scripts`. A hash mismatch stops the build. Review the upstream changes before updating a pin.

The [OpenID extension](https://www.filestash.app/setup-oidc.html) by Mickaël Kerjean is fetched separately under [CC BY-NC 4.0](https://creativecommons.org/licenses/by-nc/4.0/). Check the vendor's terms for commercial use. Public release ZIPs contain our build scripts and patches. Build the Windows profile locally. The built server offers its corresponding source at `/source.zip`, including the upstream license and notices. Runtime settings and credentials stay outside that archive.

## 2. Prepare the host

Use dedicated, existing absolute directories on local disks. The library, server state, indexer state, keys and thumbnail store must be separate, with no junctions or shared mount points between them. Keep the binaries and temporary files outside the library. Grant access to the private directories only to the accounts that need them. The file server needs modify access to the library, its state and the cache. The indexer needs read access to the library and write access to its own state. Keep the admin password and OIDC secret out of Git and command history.

Start the [indexer](../../README.md) on this host with `--admin` during initial setup and `--admin-token-file` at runtime. Keep its HTTP port at 8335. For MCP, configure the additional [MCP listener](../../docs/mcp.md) and use separate scoped client tokens.

Register a confidential OIDC client with an HTTPS issuer such as Authelia. Use authorization code, PKCE S256, client secret basic, scopes `openid profile email` and a `preferred_username` claim. Set the exact callback to `https://files.example.org/api/session/auth/`, including the final slash. Restrict access to trusted accounts and require MFA. For Finder device login, also allow `urn:ietf:params:oauth:grant-type:device_code`. This optional login uses Authelia's device and userinfo endpoints and its verification page.

Populate the key directory before setup. Keep key files readable only by the required local identities.

| File | Source |
| --- | --- |
| `filestash.oidc` | Client secret matching the provider, at least 48 bytes, plain UTF-8 without a BOM or line break |
| `indexer.token` | The indexer's private `api.token`, used for the library and thumbnail queue |
| `indexer-admin.token` | The separate indexer `admin.token` for local settings and MCP management |
| `immich-admin.token` | Optional dedicated token matching the gateway's `--admin-token` |

Set these values in the environment for setup **and** every start. Replace the sample names and paths. Use lowercase DNS names with no port, protocol only on the issuer, and no trailing slash.

```powershell
$env:FILESTASH_HOST = 'files.example.org'
$env:FILESTASH_OIDC_ISSUER = 'https://id.example.org'
$env:FILESTASH_OIDC_CLIENT_ID = 'filestash'
$env:FILESTASH_ROOT = 'D:\ExampleArchive'
$env:FILESTASH_PATH = 'C:\ExamplePrivate\server'
$env:FILESTASH_KEYS = 'C:\ExamplePrivate\keys'
$env:FILESTASH_THUMBNAILS = 'C:\ExamplePrivate\thumbnails-v1'
```

Run `.\windows-bin\filestash.exe setup` once on a new installation. It creates encrypted provider settings, `filestash-admin.txt` under the keys directory and `local.env` under the server state directory. Protect the generated files immediately. Start the server with the generated access hash in its environment. Preserve every character after the first equals sign.

```powershell
$line = [IO.File]::ReadAllText((Join-Path $env:FILESTASH_PATH 'local.env')).TrimEnd()
if (!$line.StartsWith('FILESTASH_ACCESS_HASH=')) { throw 'Unexpected local.env' }
$env:FILESTASH_ACCESS_HASH = ($line -split '=', 2)[1]
.\windows-bin\filestash.exe serve
```

Use `serve-metrics` to additionally expose Prometheus metrics at `http://127.0.0.1:8336/metrics`. For an existing installation keep the access hash, state, keys and original OIDC client. Configure the same host and issuer. Do not run setup again.

## 3. Restrict the proxy

Use a dedicated TLS virtual host on a trusted network. Replace the example subnet, certificate paths and host. Keep privileged routes and service ports on loopback. For example, inside the Nginx HTTP configuration

```nginx
server {
    listen 443 ssl;
    server_name files.example.org;
    ssl_certificate /etc/nginx/tls/files.crt;
    ssl_certificate_key /etc/nginx/tls/files.key;
    allow 127.0.0.1;
    allow 192.0.2.0/24;
    deny all;
    location ~* ^/admin { return 403; }
    location / {
        proxy_http_version 1.1;
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-Host $http_host;
        proxy_set_header X-Forwarded-Proto https;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header X-Real-IP $remote_addr;
        client_max_body_size 1g;
        proxy_request_buffering off;
        proxy_buffering off;
        proxy_pass http://127.0.0.1:8334;
    }
}
```

Check `nginx -t` before reloading. Confirm that `/admin` returns 403 from a client. On the host, open [the local console](http://127.0.0.1:8334/admin) with the generated password. The console and OIDC have separate credentials. For Finder, enter only the server origin in the desktop client, then use `/mac` in a normal browser to approve the displayed device code.

## 4. Test with sample files

1. Sign in to the site. Open `/library`, filter by date and verify the full relative paths. Open a photo, a short video and a document. HEIC and HEIF previews require HEVC content. Office previews run in an isolated browser frame and require HTTPS. The first Office preview may download a large local WebAssembly bundle.
2. Check [Indexer](http://127.0.0.1:8334/admin/indexer). The thumbnail worker consumes the indexer's queue. The default disk budget is 12 GiB, adjustable from 1 to 20 GiB. It stores JPEG previews up to 400 pixels. If the dedicated cache is omitted, previews use memory. Use the same persistent directory for Immich View and MCP preview access. Clearing the thumbnail cache resets its queue. A full index rebuild can read substantial data.
3. Check [MCP tokens](http://127.0.0.1:8334/admin/mcp) and [Immich](http://127.0.0.1:8334/admin/immich) only for services you enabled. Start Immich in viewing mode. Test mobile uploads with a disposable file before allowing a shared account to upload.
4. Test `/library#mode=duplicates` with two copies of a disposable file. **Confirmed cleanup bypasses the recycle bin.** Check the complete paths in the dialog and leave at least one copy. A batch may contain up to 5,000 selected files. Filestash checks permissions, pins both file versions, compares their bytes and skips unsafe files. Stopping a batch leaves completed deletions in place. MCP has no cleanup operation.

Before updates, back up the server state, credentials, index state, upload receipts and original files. Test new binaries on an isolated copy. To roll back, stop the affected services and restore the matching binaries, state and settings. Check client grants before reconnecting devices.
