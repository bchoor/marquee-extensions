# marquee-extensions

Public extensions for [marquee-server](https://github.com/bchoor/marquee-server). Each extension is a small HTTP service, written in Go with the standard library only, that answers marquee-server's extension contract (`GET /manifest` plus the routes of the capabilities it lists).

`catalog.json` at the root lists every extension: id, name, description, kinds, capabilities, where its source lives and how to run it.

## Install an extension

1. Run the extension where marquee-server can reach it (see the extension's own README for its environment variables):

   ```sh
   go run github.com/bchoor/marquee-extensions/<id>@latest
   ```

   or build the container, choosing the extension with the `EXTENSION` build argument:

   ```sh
   docker build --build-arg EXTENSION=<id> -t marquee-extension-<id> .
   docker run --rm -p 8099:8099 --env-file <id>.env marquee-extension-<id>
   ```

2. In marquee-server's admin page, open Settings, Extensions, give the extension's base URL (for example `http://extensions.lan:8099`) and press Check, then Install. The extension's manifest `id` must equal the id you install it under. Or set `MARQUEE_EXTENSIONS=<id>=<url>` and restart.

3. Set `MARQUEE_EXTENSION_TOKEN` on the extension to the value the server sends it (`MARQUEE_EXTENSION_TOKEN_<ID>` on the server, else its shared `MARQUEE_EXTENSION_TOKEN`). The extension refuses any caller without it and does not start without one.

An extension listens on `EXTENSION_LISTEN` (default differs per extension, see its README).

## Extensions

| id | does |
|---|---|
| `torbox` | Cloud download queue by info-hash: progress, cancel, send a stream |
| `radarr` | Movie downloads: releases, grab, send, queue, cancel, remove, webhook |
| `sonarr` | Episode downloads: releases, grab, queue, cancel |
| `sportarr` | Sports event downloads, plus replays played through a streaming mount |

## Rules

Go standard library only, no unit tests (verify live), hosts but never tokens or stream URLs in logs, secrets only from environment variables. See `CLAUDE.md`.

## Licence

GPL-3.0-or-later, as marquee-server, see `LICENSE`.
