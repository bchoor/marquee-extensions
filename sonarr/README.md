# sonarr

Download extension for TV episodes. The app names an episode by its series' IMDb (or TVDB) id, season and number; the extension finds the series in Sonarr (adding it unmonitored, nothing downloads), finds the episode, lists its releases from every indexer ranked like films', grabs one exact release and reads the queue. Season packs are left out. Sonarr owns the download clients and the import.

```sh
SONARR_URL=http://host:8989 SONARR_API_KEY=<key> go run ./sonarr
```

## Environment

| Variable | Meaning |
|---|---|
| `SONARR_URL` | Sonarr's base URL. |
| `SONARR_API_KEY` | Sonarr's API key (sent in a header, never logged). Without URL and key every download route answers 503. |
| `EXTENSION_LISTEN` | Listen address. Default `:8102`. |
| `MARQUEE_EXTENSION_TOKEN` | Required: every call must send it as `X-Marquee-Extension-Token`. Use the value the server sends this extension (`MARQUEE_EXTENSION_TOKEN_<ID>` there, else its shared one). The older `MARQUEE_PLUGIN_TOKEN` and `X-Marquee-Plugin-Token` still work. Without a token the extension will not start, unless `MARQUEE_EXTENSION_INSECURE=true`. |

## Manifest

```json
{"id":"sonarr","name":"Episode downloads","version":"1.0.0","api":1,
 "capabilities":["download"],"download":{"kinds":["episode"],"send":false}}
```

## Routes

The item id is Sonarr's episode id.

| Route | Answer |
|---|---|
| `GET /manifest` | the manifest above |
| `GET /download/item?imdb=tt..&season=N&episode=M` (or `tvdb=` in place of `imdb`; or `?item=<episode id>`) | `{"item":{"id","title","state","has_file","series_id","season","episode"}}`. A series Sonarr does not hold is added unmonitored. 404 when the series has no such episode. |
| `GET /download/releases?item=<episode id>` | `{"item":{"id"},"releases":[...]}`, best first, `best` marks the pick; fields as in `radarr/README.md` |
| `POST /download/grab` `{"item","release"}` | marks the episode wanted, sends the release: `{"queued":true}`; 410 when the search expired |
| `GET /download/queue?keys=<episode id>,...` | `{"queue":[Entry]}`; `key` and `item` are the episode id |
| `DELETE /download/queue/{episode id}` | unmonitors an episode with no file, takes its downloads out of the queue and client, blocklists the release: `{"ok":true,"removed":bool}` |

`send` is not offered (`"send":false`), and there is no item removal: those answer a JSON 404.
