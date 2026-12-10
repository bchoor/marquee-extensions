# radarr

Download extension for movies. Finds a film's releases from every indexer (ranked the way the Marquee app ranks sources), grabs one exact release, sends a stream's torrent straight to the torrent client, reads the queue, cancels, deletes files and removes the film. Radarr owns the download clients and the library import; this extension never talks to a download client or indexer itself.

```sh
RADARR_URL=http://host:7878 RADARR_API_KEY=<key> go run ./radarr
```

## Environment

| Variable | Meaning |
|---|---|
| `RADARR_URL` | Radarr's base URL. |
| `RADARR_API_KEY` | Radarr's API key (sent in a header, never logged). Without URL and key every download route answers 503. |
| `EXTENSION_LISTEN` | Listen address. Default `:8101`. |
| `MARQUEE_EXTENSION_TOKEN` | Required: every call must send it as `X-Marquee-Extension-Token`. Use the value the server sends this extension (`MARQUEE_EXTENSION_TOKEN_<ID>` there, else its shared one). The older `MARQUEE_PLUGIN_TOKEN` and `X-Marquee-Plugin-Token` still work. Without a token the extension will not start, unless `MARQUEE_EXTENSION_INSECURE=true`. |

## Manifest

```json
{"id":"radarr","name":"Movie downloads","version":"1.0.0","api":1,
 "capabilities":["download"],"download":{"kinds":["movie"],"send":true}}
```

## Routes

The item id is Radarr's film id. Wherever a route takes `item`, `tmdb:<id>` also works: the film is added (unmonitored, no search, tagged `marquee`) when Radarr does not have it, so nothing downloads until a release is picked.

| Route | Answer |
|---|---|
| `GET /manifest` | the manifest above |
| `GET /download/item?tmdb=<id>` (or `?item=<film id>`) | `{"item":{"id","title","state","has_file","year","monitored"}}`; 404 when Radarr holds no such film (it is not added) |
| `GET /download/releases?item=` | `{"item":{"id","has_file"},"releases":[{"id","title","size","quality","age_h","peers","source","rejected","reason","best",...}]}`, best first, `best` marks the pick. `peers` is -1 when not known. `source` is the indexer's display name. Disc images, other films and releases Radarr cannot send are left out. |
| `POST /download/grab` `{"item","release"}` | `{"queued":true,"to":"<client name>"}`; 410 when the search expired |
| `POST /download/send` `{"item","stream"}` | `{"queued":true,"to":"<client name>"}`: the stream's `infoHash` and trackers become a link pushed to the torrent client with no indexer search; 422 with Radarr's reason when it turns it down |
| `GET /download/queue?keys=<film id>,...` | `{"queue":[Entry]}`; `key` and `item` are the film id; `quality` reads like `2160p DV Remux` |
| `DELETE /download/queue/{film id}` | takes the film's downloads out of the queue and the client and blocklists them; a film this extension added leaves Radarr, another is unmonitored. `{"ok":true,"removed":bool}` |
| `DELETE /download/item/{film id}` | drops the film (files kept, no import exclusion). `?files=1` deletes its files first; `?files=1&keep=1` deletes only the files and keeps the film (a redownload). `{"ok":true,"deleted":n}` |
| `POST /download/hook` | Radarr's webhook (On Grab, On Import, On Download Failure). Answers `{"events":[{"item","state"}]}` (`downloading`, `ready`, `failed`, `stuck`). |
