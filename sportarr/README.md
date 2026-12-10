# sportarr

Extension for sports events. As a download extension it finds the event for an app event (league prefix, day, name), lists that event's releases from every indexer (ranked like films'), grabs one exact release and reads the queue. With a streaming mount configured it also answers `stream` and `catalog/item`, so a replay can be played straight from usenet through the mount, from the same releases.

```sh
SPORTARR_URL=http://host:port SPORTARR_API_KEY=<key> go run ./sportarr
```

## Environment

| Variable | Meaning |
|---|---|
| `SPORTARR_URL` | Sportarr's base URL. |
| `SPORTARR_API_KEY` | Sportarr's API key (sent in a header, never logged). Without URL and key every route answers 503. |
| `ALTMOUNT_URL` | The streaming mount's base URL. With `ALTMOUNT_DOWNLOAD_KEY` it turns `stream` and `catalog` on (the manifest lists them only then). |
| `ALTMOUNT_DOWNLOAD_KEY` | The mount's key. It is part of every play link: those links are never logged. |
| `ALTMOUNT_NZB_HOST` | Optional. Replaces a literal private IP in an NZB link with this name, keeping the port (the mount refuses IPs, accepts names). |
| `EXTENSION_LISTEN` | Listen address. Default `:8103`. |
| `MARQUEE_EXTENSION_TOKEN` | Required: every call must send it as `X-Marquee-Extension-Token`. Use the value the server sends this extension (`MARQUEE_EXTENSION_TOKEN_<ID>` there, else its shared one). The older `MARQUEE_PLUGIN_TOKEN` and `X-Marquee-Plugin-Token` still work. Without a token the extension will not start, unless `MARQUEE_EXTENSION_INSECURE=true`. |

## Manifest

```json
{"id":"sportarr","name":"Sports downloads","version":"1.0.0","api":1,
 "capabilities":["download","stream","catalog"],"download":{"kinds":["event"],"send":false}}
```

`stream` and `catalog` are listed only when the mount is configured.

## Routes

The item id is Sportarr's event id.

| Route | Answer |
|---|---|
| `GET /manifest` | the manifest above |
| `GET /download/item?event=<id>` | `{"item":{"id","title","state","has_file","league","file_path"}}`; `file_path` is where the event was imported, so the app can find the library's copy |
| `GET /download/item?league=f1&day=2026-11-29&name=Qatar+Grand+Prix` | finds Sportarr's own event: the league the prefix names (`f1`, `ufc`, `motogp`, or a league name), within a day and a half of `day`, sharing the most words with `name`; a race beats the other sessions of the weekend. 404 when there is none. |
| `GET /download/releases?item=<event id>` | `{"item":{"id"},"releases":[...]}`. Sportarr's search returns the whole season, so only releases of this event stay (its year, its place or card number, and for a race no other session). `release.id` is the release's guid. |
| `POST /download/grab` `{"item","release"}` | sends a release of the last search (kept for an hour) to Sportarr's download client: `{"queued":true}`; 410 when that search is gone |
| `GET /download/queue?keys=<event id>,...` | `{"queue":[Entry]}`; `key` and `item` are the event id |
| `DELETE /download/queue/{event id}` | takes the event's download out of the queue and its client: `{"ok":true,"removed":bool}` |
| `GET /stream/{event id}` | the best usenet release, played through the mount: `{"manifest_url":<play link>,"manifest_type":"file","headers":{},"drm":null,"subtitles":[],"resume_s":0,"live":false,"title","size","alternatives":[{"title","url","size","quality","source"}]}`. The search takes a while; it is shared by callers and kept for 10 minutes. 404 when no usenet release matches. |
| `GET /catalog/item/{event id}` | `{"id","type":"movie","title","description":<league>,"air_date","year"}` |

`manifest_type` is `file` because the mount serves a plain file, not a DASH or HLS manifest; the contract in `docs/extensions.md` lists only `dash` and `hls`. `alternatives` and `size` are additions to the contract's stream answer.

`send` is not offered (`"send":false`).
