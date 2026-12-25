# HTTP interfaces

printherd has two interfaces for other programs:

- [The OctoPrint-compatible part](#octoprint-compatible-upload), which PrusaSlicer uses
- [`/link/v1`](#the-link-interface-linkv1), which one printherd uses to talk to another. **It is internal and can change in any version.**

The routes that the dashboard's own pages use are internal too, and are not described here. This includes `/setup` and the download of the PrusaSlicer setup file. They need an admin login, and the API key does not open them.

## The API key

Both interfaces use the same key. Send it with every request:

```
X-Api-Key: <API-KEY>
```

An admin finds it in **Settings > API key**. It cannot be sent in the address. It can start, stop and rename printers, so treat it like a password. The connection is plain HTTP, and others on the network may be able to read it. See [SECURITY-MODEL.md](SECURITY-MODEL.md#who-can-do-what).

A login cookie does not work here, and the key does not work on the dashboard's pages.

## OctoPrint-compatible upload

This is only the small part of OctoPrint's interface that PrusaSlicer needs. **It has not been tested with a real PrusaSlicer yet.** Other programs made for OctoPrint will probably not work.

Every printer has its own base address:

```
http://<PI-ADDRESS>/printer/<name>
```

`<name>` is the printer's name or one of its old names. Upper and lower case count. On a main Pi it can also be a printer of a linked Pi. The request is then passed on.

### `GET /printer/<name>/api/version`

Checks the address and the key.

```
curl -H "X-Api-Key: <API-KEY>" http://<PI-ADDRESS>/printer/<name>/api/version
```

Answer `200`:

```json
{"api":"0.1","server":"1.10.0","text":"OctoPrint 1.10.0 (printherd)"}
```

`text` always starts with `OctoPrint`, because PrusaSlicer checks this. The number is not the version of printherd.

### `POST /printer/<name>/api/files/local`

Stores a file in the library. The body is `multipart/form-data` with these fields:

| Field | Needed | Meaning |
|---|---|---|
| `print` | no | `true` for "Upload and print". Anything else only stores the file |
| `path` | no | Is ignored, because uploads always go to the top folder. A value with `..` is refused |
| `file` | yes | One file, with a name that ends in `.gcode`. At most 500 MB (500,000,000 bytes) |

```
curl -H "X-Api-Key: <API-KEY>" -F print=false -F file=@part.gcode http://<PI-ADDRESS>/printer/<name>/api/files/local
```

Answer `201`, with the header `Location: /printer/<name>/api/files/local/part.gcode`:

```json
{
  "done": true,
  "effectivePrint": false,
  "effectiveSelect": false,
  "files": {"local": {"name": "part.gcode", "origin": "local", "path": "part.gcode"}}
}
```

- `name` is the name in the library. If the name was taken, it is different from yours, such as `part (2).gcode`. A file is never replaced.
- `effectivePrint` is `true` only if the printer has started.
- `effectiveSelect` is `true` if you sent `print=true`.

**What `print=true` does** depends on the setting "Allow PrusaSlicer to start prints directly". It is off on a new install.

- **Off:** the file is marked as ready for this printer. A person starts it on the dashboard and answers the bed-clear question.
- **On:** an idle printer starts at once. **Nobody is asked if the bed is clear.** If the printer is not idle, or the file is damaged, incomplete or without PrusaSlicer's end marker, the file is marked as ready instead.

In all these cases the answer is `201`, because the upload itself worked. Look at `effectivePrint`.

### Errors

The body is one line of plain text that can be shown to a person.

| Status | When |
|---|---|
| `400` | The request or the file name is not valid, there is no file or more than one, `path` contains `..`, or saving failed |
| `403` | The API key is missing or wrong |
| `404` | No printer has this name |
| `405` | Wrong method, such as `GET` on `files/local`. The body is the standard text of the web server |
| `409` | The library is offline, or the disk is too full. With linked Pis: the other Pi does not answer, refuses the key or gives a wrong answer, or two printers have the same name |
| `413` | The file is larger than 500 MB |
| `415` | The file name does not end in `.gcode` |

PrusaSlicer may send a file again after `408` or a status from `500` up. That is why lasting problems have a status below 500 here.

An upload that sends nothing for a minute is ended. After the first two minutes it must also reach 8 KiB per second on average.

Other OctoPrint addresses, such as `/api/job` or `/api/printer`, do not exist.

## The link interface: `/link/v1`

**Internal.** A main Pi uses it to show and control the printers of a linked Pi. It can change or go away in any version, without notice. Do not build on it. It is described here so you know what the API key can do.

- Only the Pi's own printers are here, never those of Pis that are linked to it.
- `<id>` is the `id` from the list of printers. It is the name that the printer had when the program started. It is not always its present name.
- Form values are sent as `application/x-www-form-urlencoded`, with at most 64 KiB.
- A missing or wrong key gives `403`. An unknown path gives `404`. Errors are one line of plain text.

### `GET /link/v1/printers`

Answer `200`: `{"printers": [...]}`. Each entry is what the dashboard shows on a card. Some of the fields:

| Field | Meaning |
|---|---|
| `id`, `name` | See above |
| `state` | `disconnected`, `connecting`, `idle`, `printing`, `pausing`, `paused`, `needs_attention`, `connection_lost`, `error` or `sd_printing` |
| `stateLabel` | The same, as shown to people |
| `nozzle`, `bed` | Temperatures as text |
| `file`, `percent`, `timeLeft` | The print |
| `lastError`, `attention` | Why the printer needs someone |
| `ready` | The file that is ready for this printer |
| `alert`, `alertText` | `finished`, `failed`, `interrupted`, `connection_lost`, `needs_attention`, `stopped_at_printer`, or empty |

The optional value `reserve`, which can be repeated, holds printer names that the main Pi uses. For the next 10 minutes, renaming a printer here to one of them is refused.

### `POST /link/v1/printers/<id>/<action>`

| Action | Form values | Does |
|---|---|---|
| `pause`, `resume`, `cancel` | | The same as the buttons |
| `speed` | `change`: `up`, `down` or `reset` | Changes the speed by 10%, or back to 100% |
| `clear-error`, `restart` | | The same as the buttons for the admin |
| `identify` | | Shows the name on the printer's screen, and beeps |
| `rename` | `name` | Gives the printer a new name |
| `dismiss` | | Removes the alert from the card |

| Status | When |
|---|---|
| `204` | Done |
| `400` | A value is not valid |
| `404` | Unknown printer or action |
| `409` | Not possible in this state, or the name is taken |
| `500`, `503` | It failed, or the program is stopping |

### `POST /link/v1/start/prepare`

Asks the bed-clear question. Nothing starts yet.

| Form value | Meaning |
|---|---|
| `file` | The path in this Pi's library |
| `printer` | An `<id>`. Repeat it for more printers |
| `size`, `sha256` | Optional. Size and SHA-256 of the file that is meant. If this Pi's file is different, the start is refused |

Answer `200`:

```json
{"token": "<token>", "file": "part.gcode", "printers": ["1"], "question": "Is the bed clear on: 1?"}
```

`warning` is added if the file has no PrusaSlicer end marker. If you sent `sha256`, then `size` and `sha256` of this Pi's own copy are added.

Errors: `400` (a value is missing or not valid), `404` (unknown printer or file), `409` (a printer is not idle, the library is offline, the file is still being copied, damaged or different, or there is not enough memory), `413` (the file is larger than 500 MB), `500` (the file could not be copied).

### `POST /link/v1/start`

The only form value is `token`. **Sending it means that a person has looked at the beds and said yes.** It starts the printers from the question. A token works once, for 2 minutes.

Answer `200` if at least one printer started, or `409` if none did:

```json
{"started": ["1"], "failed": [{"printer": "2", "error": "2 is not idle any more."}]}
```

A token that is wrong, used or too old gives `403`.

### `GET /link/v1/history`

The print history of this Pi, newest first.

| Value | Meaning |
|---|---|
| `printer` | Only this printer: its name, an old name or its `<id>` |
| `outcome` | Only `finished`, `cancelled`, `failed` or `interrupted` |
| `limit` | How many, 100 if missing, at most 5000 |

Answer `200`:

```json
{
  "records": [
    {"printer": "1", "file": "part.gcode", "started": "2026-01-01T10:00:00Z", "ended": "2026-01-01T11:00:00Z", "outcome": "finished", "source": "browser"}
  ],
  "partial": false,
  "linked": []
}
```

`source` is `browser`, `prusaslicer` or `sd`. `partial` and `linked` are always as shown here. The dashboard's own history uses them. A value that is not valid gives `400`.
