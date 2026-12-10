# marquee-plugins

Public plugins for [marquee-server](https://github.com/bchoor/marquee-server). Each plugin is a small HTTP service, written in Go with the standard library only, that answers marquee-server's plugin contract (`GET /manifest` plus the routes of the capabilities it lists).

`catalog.json` at the root lists every plugin: id, name, description, kinds, capabilities, where its source lives and how to run it.

## Install a plugin

1. Run the plugin where marquee-server can reach it (see the plugin's own README for its environment variables):

   ```sh
   go run github.com/bchoor/marquee-plugins/<id>@latest
   ```

   or build the container, choosing the plugin with the `PLUGIN` build argument:

   ```sh
   docker build --build-arg PLUGIN=<id> -t marquee-plugin-<id> .
   docker run --rm -p 8099:8099 --env-file <id>.env marquee-plugin-<id>
   ```

2. In marquee-server's admin page, open Settings, Plugins, give the plugin's base URL (for example `http://plugins.lan:8099`) and press Check, then Install. The plugin's manifest `id` must equal the id you install it under. Or set `MARQUEE_PLUGINS=<id>=<url>` and restart.

3. Set `MARQUEE_EXTENSION_TOKEN` on the plugin to the value the server sends it (`MARQUEE_EXTENSION_TOKEN_<ID>` on the server, else its shared `MARQUEE_EXTENSION_TOKEN`). The plugin refuses any caller without it and does not start without one.

A plugin listens on `PLUGIN_LISTEN` (default differs per plugin, see its README).

## Plugins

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
