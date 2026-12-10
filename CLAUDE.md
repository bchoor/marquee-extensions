# marquee-plugins: agent rules

- Public plugins for marquee-server; each plugin is its own HTTP service answering the plugin contract (`docs/plugins.md` in marquee-server) and, for download plugins, the `download` capability. One directory per plugin, each its own `main` package (`go run ./radarr`). Shared helpers live in `internal/`.
- **No unit tests, ever.** No `_test.go`, no harnesses, no test scripts. Verify live: run the plugin, `curl` it, point it at a stand-in or the real service, and say what was not verified. `go vet ./... && go build ./...` must pass; Actions may be blocked, so run them yourself and report the result in the PR.
- **Go stdlib first.** Add a dependency only when the stdlib cannot do the job, and say why in the PR.
- **Never log tokens or stream URLs.** Log hosts only. That covers API keys, the plugin token, magnet links, indexer download links and any URL carrying a key. Do not log request paths or queries.
- **Secrets only from environment variables**, named in each plugin's README. Never committed: not in code, docs, examples, the Dockerfile or `catalog.json`; examples use placeholders.
- **Neutral field names.** Nothing a plugin answers and the app shows may carry a protocol or service word. A release's `source` field may carry an indexer's display name as data.
- **Public repo.** Nothing from the private marquee-plugins-private repo may be copied in.
- **GPL-3.0-or-later** for all code, as marquee-server (see LICENSE). The plugins are ported from marquee-server's own code.
- Check each plugin's token handling: a plugin will not start without `MARQUEE_EXTENSION_TOKEN` (or the older `MARQUEE_PLUGIN_TOKEN`), and every route refuses a call without a matching `X-Marquee-Extension-Token` (or `X-Marquee-Plugin-Token`).
