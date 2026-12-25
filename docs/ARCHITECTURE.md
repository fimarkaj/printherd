# Architecture

printherd is one Go program. It uses the Go standard library, `go.bug.st/serial` for the USB ports and `golang.org/x/crypto` for the password hash. There is no database and no build step for the web pages. The pages are built into the binary.

[DESIGN.md](DESIGN.md) says what the program does. This page says how the code is arranged.

## Packages

| Package | Job |
|---|---|
| `cmd/printherd` | Reads the flags, loads the settings, connects the parts, keeps the busy file, shuts down |
| `internal/marlin` | The printer's language: line numbers, checksums, reading replies. Does no input or output |
| `internal/printer` | One goroutine per printer: connect, watch status, stream jobs |
| `internal/discovery` | Finds MK3 printers on USB (Linux only) |
| `internal/library` | The G-code files, and the staging copies that prints run from |
| `internal/history` | The list of finished prints |
| `internal/config` | `config.json`: names, password hash, API key, linked Pis |
| `internal/web` | Dashboard, live updates, start flow, PrusaSlicer upload API, linked Pis |
| `internal/web/auth` | Login, sessions, the settings page |
| `internal/web/ui` | The shared page layout |
| `internal/web/route` | `http.ServeMux` that remembers its routes, so a test can check who may use each one |
| `internal/sim` | A simulated MK3 for tests and for `-sim` |

Outside the Go code, `deploy/` holds the installer (`install.sh`) and its tests, the scripts that make a release package and fill in the installer, the service file and the udev rule.

## Data flow

```mermaid
flowchart LR
  PS[PrusaSlicer] -->|upload| WEB[internal/web]
  BR[Browser] -->|upload, start, pause| WEB
  WEB -->|save| LIB[(Library folder)]
  LIB -->|copy at Start| STG[(Staging, in RAM)]
  STG -->|read line by line| ACT[Printer goroutine]
  WEB -->|requests| ACT
  ACT <-->|USB serial| PR[MK3 printer]
  ACT -->|status snapshots| WEB
  WEB -->|live events| BR
```

**A file going in.** An upload is written to a temporary file in the library and then given its final name, so nobody sees half a file. Start copies the file to staging and the printer reads that copy. The library can go away or change after that, and the print does not notice.

**A start from the dashboard.** It takes two requests. `POST /start/prepare` checks that the printers are idle, makes the staging copy and returns the bed-clear question with a one-time token. `POST /start` with that token starts exactly those printers. See `internal/web/start.go`.

**Every request.** `internal/web/secure.go` wraps the whole web server. It adds the security headers, refuses requests that a browser sends from another site, and limits the size and the slowness of request bodies. [SECURITY-MODEL.md](SECURITY-MODEL.md) says what this protects against.

**Status going out.** Each printer goroutine keeps a snapshot of its status. The web server subscribes to the changes and sends them to browsers as Server-Sent Events on `GET /events`. A subscriber holds only the newest snapshot, so a slow browser never slows a printer down.

## The setup page

`internal/web/setup.go` serves it, for the admin only:

| Route | Does |
|---|---|
| `GET /setup` | The page. It only reads the printers |
| `POST /setup/slicer` | Saves the model and nozzle of each printer of this Pi, and answers with the PrusaSlicer setup file |
| `POST /setup/finish` | Ends the first-run setup |

Both `POST` routes check a form token that belongs to the login. The page is complete without JavaScript. `static/setup.js` fetches it again every 3 seconds and replaces the parts that change, so printers appear by themselves. The first password of a new install sets `setup_pending` and goes on to `/setup`.

## The busy file

`cmd/printherd/busy.go` writes `busy` in the staging folder: one line, `name<TAB>state`, for each printer whose print a restart would end. An empty file means that none is busy. It subscribes to the printers' status like the web server does, so it never blocks one. It rewrites the file through a rename when the content changes. Every 5 seconds it compares the file with what it should hold, and writes it again if it differs, for example after a second printherd was started by hand with the same folder. If it cannot write, it removes the file, and the installer then asks the person. Writing stops before the ports close, so a shutdown does not empty the list.

## One goroutine per printer

Each printer has one goroutine that owns its port, its line numbers and its job. A second small goroutine only reads bytes from the port. The rest of the program never touches the port. It sends a request (`StartJob`, `Pause`, `Resume`, `Cancel`, `ClearError`, `SetSpeed`, `Restart`, `Announce`) and waits for the answer.

This gives three things:

- Only one place writes to the port, so commands from the dashboard cannot land in the middle of a line. They go after the line in flight and before the next line of the file.
- The job's state needs no locks.
- A printer that hangs or is unplugged does not hold up the others.

## The port is an interface

`internal/printer` does not know about serial ports. It gets a function that returns an `io.ReadWriteCloser`:

```go
func New(name string, open func() (io.ReadWriteCloser, error), opts ...Option) *Printer
```

`cmd/printherd` passes a function that opens a real port. Tests and `-sim` pass the `Open` method of a simulated printer.

`internal/sim` speaks the MK3's language over a pipe in memory. It can also break things when a test asks: wrong checksums, a lost `ok`, noise, a pulled cable, a frozen printer, a filament runout, a firmware safety stop, a reboot. It behaves the way [PROTOCOL.md](PROTOCOL.md) says a real MK3 does, and many of those facts are still unconfirmed. A passing test shows that the code follows the notes. It does not show that a real printer does.

## Linked Pis

One printherd can show the printers of another one. An admin enters the other Pi's address and API key in Settings.

- The main Pi asks each linked Pi for its cards every 2 seconds (`GET /link/v1/printers`).
- Buttons are forwarded to `/link/v1/printers/<id>/<action>`. The linked Pi runs its normal code for them, so its rules apply.
- A start asks the linked Pi for its own bed-clear token. The main Pi shows one question for all chosen printers, and uses all the tokens when the person says yes.
- A linked Pi prints from its own library. The main Pi sends the size and SHA-256 of the file it means. The linked Pi compares them with the copy it just made in staging, and answers with that copy's own size and SHA-256. The main Pi refuses the start if they are missing, because then the linked Pi runs an older version that did not check. See `remotePrepare` in `internal/web/link.go`.
- PrusaSlicer uploads to `/printer/<name>/` on the main Pi are passed on to the Pi that has that printer.
- The history page asks each linked Pi for its records.
- A linked Pi sends only its own printers, never those of Pis linked to it. Links cannot form a loop.

Pages only read cards that are already in memory, so a linked Pi that does not answer never slows a page down. The code is in `internal/web/link.go` (main side) and `internal/web/link_api.go` (linked side). What a linked Pi sends is checked and cleaned in `internal/web/linkclean.go` before it is shown or passed on.

## Where state is kept

| What | Where | After a restart |
|---|---|---|
| Names, password hash, API key, session secret, linked Pis | `config.json` in the settings folder | Kept |
| `setup_pending` (the first-run setup is not finished) and `slicer_profiles` (model and nozzle, by the same printer key as the names) | `config.json` in the settings folder | Kept |
| Busy file | Staging folder, in RAM | Written again |
| Print history, newest 5000 | `history.jsonl` in the settings folder | Kept |
| G-code files | Library folder | Kept |
| Copies that prints run from | Staging folder, in RAM | Deleted at start |
| Printer status, running jobs, alerts, "ready" files, bed-clear tokens | Memory | Gone |
| Login sessions | A signed cookie in the browser | Still valid until they expire |

Both settings files are replaced through a temporary file and a rename when they are rewritten. A new history record is added at the end of its file.

## Starting and stopping

At start the program loads the settings, empties staging (all but the busy file) and opens the web address. Then it writes an empty busy file. Only then does it open the printers' ports, because opening a port is expected to reset the printer.

When it stops, it closes the live streams, gives open requests 5 seconds to finish and closes the ports. Any running print ends there. See "Known limits" in [DESIGN.md](DESIGN.md#known-limits).
