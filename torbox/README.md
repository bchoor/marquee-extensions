# torbox

Download extension for a cloud torrent account (TorBox). Shows how far the account has got with a torrent, cancels it, and sends a stream's torrent to the account.

```sh
TORBOX_API_KEY=<key> go run ./torbox        # or go run github.com/bchoor/marquee-extensions/torbox@latest
```

## Environment

| Variable | Meaning |
|---|---|
| `TORBOX_API_KEY` | The account's API key. Without it every download route answers 503. |
| `TORBOX_URL` | API base. Default `https://api.torbox.app` (set to point at a stand-in). |
| `TORBOX_NOSEED_AFTER` | Go duration. A torrent nobody seeds is deleted after this long, counted from when it is first asked about with no seeds. Default `10m`. |
| `TORBOX_DISPLAY_NAME` | The name `send` answers in `to`. Default `Cloud download`. |
| `EXTENSION_LISTEN` | Listen address. Default `:8100`. |
| `MARQUEE_EXTENSION_TOKEN` | Required: every call must send it as `X-Marquee-Extension-Token`. Use the value the server sends this extension (`MARQUEE_EXTENSION_TOKEN_<ID>` there, else its shared one). The older `MARQUEE_PLUGIN_TOKEN` and `X-Marquee-Plugin-Token` still work. Without a token the extension will not start, unless `MARQUEE_EXTENSION_INSECURE=true`. |

## Manifest

```json
{"id":"torbox","name":"Cloud download","version":"1.0.0","api":1,
 "capabilities":["download"],"download":{"kinds":["movie","episode"],"send":true}}
```

## Routes

| Route | Answer |
|---|---|
| `GET /manifest` | the manifest above |
| `GET /download/queue?keys=<hash>,<hash>` | `{"queue":[Entry]}`; `key` and `item` are the info-hash; a hash the account does not hold is left out; no `keys` lists every torrent. A torrent with no seeds carries `cancel_in_s` and state `stuck`. |
| `DELETE /download/queue/{hash}` | `{"ok":true}`; 404 when the account does not hold it |
| `POST /download/send` `{"item","stream"}` | `{"queued":true,"to":"Cloud download"}`. `stream` is the add-on stream object: its `infoHash` (or a `magnet:` `url`) and `tracker:` sources make the link. |

Item lookup, releases, grab and item removal are not offered (the manifest lists only what is answered): they answer a JSON 404.
