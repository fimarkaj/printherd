# printherd

One Go program on a Raspberry Pi that runs several Prusa MK3-family printers over USB: uploads, one dashboard, start, pause, cancel and live status, on a local network.

Read before you change something:

- [docs/DESIGN.md](docs/DESIGN.md): what the program does, and what it does when something fails
- [docs/ARCHITECTURE.md](docs/ARCHITECTURE.md): packages, data flow, where state is kept
- [docs/PROTOCOL.md](docs/PROTOCOL.md): how the printer talks. Read it before you touch `internal/marlin`, `internal/printer` or `internal/sim`
- [docs/SECURITY-MODEL.md](docs/SECURITY-MODEL.md): read it before you touch `internal/web`
- [GLOSSARY.md](GLOSSARY.md): words with a fixed meaning. Use them in code, UI and docs

## Never change

- Every start from the dashboard asks the bed-clear question, and the server enforces it with a one-time token. The only start without it is PrusaSlicer's "Upload and print", when the admin setting allows it and the printer is idle.
- No automatic resume. No automatic reconnect during a job.
- One line in flight per `ok`.
- Heaters off after a failed or interrupted job while the link is up. Closing during a job tries it too, for a limited time.
- Never send `M999`. Never cancel a paused print with `M602`.
- Never close and reopen a port during a print: it is expected to reset the printer.
- The installer never stops or restarts the service while the busy file lists a printer. No option changes that.
- `echo:busy:` of any kind means wait, without a time limit. Temperature lines restart the `ok` timer only during a heat wait.

## Constraints

- Stock Prusa firmware. Do not assume Klipper or Marlin 2 behaviour.
- Go standard library, `go.bug.st/serial` and `golang.org/x/crypto` only. Ask before you add a dependency.
- One binary. No database, no npm, no frontend framework or build step.
- `internal/marlin` does no I/O. `internal/printer` uses an `io.ReadWriteCloser` and never imports a serial library.
- Only a printer's own goroutine writes to its port. Everything else sends it a request.
- A missing library or settings folder must not crash the program. Running prints go on. Never write to an unmounted share.
- Write only to the settings, library and staging folders. Logs go to stdout and never contain the API key or a password.
- Do not rename `/printer/<name>/api/` paths, `/link/v1/` paths or `config.json` fields. The version text for PrusaSlicer must start with "OctoPrint".
- It must build and pass its tests on a computer without a printer.

## Tests

Every behaviour change has a test, against `internal/sim` if a printer is involved. Keep the fault tests: checksum resend, lost `ok`, disconnect during a print, garbage lines. A new route must be added to the route table in `internal/web/routes_test.go`.

A change to `deploy/` also needs `bash deploy/install_test.sh` (it needs Linux with `dpkg`).

The simulator follows PROTOCOL.md, so a passing test says nothing about a real printer. Never write that something works on hardware unless a person tested it. Mark new printer facts as seen on hardware, from firmware source, or unconfirmed.

```
go vet ./...
go test ./...
go run ./cmd/printherd -sim 5 -settings-dir ./devdata/settings -library-dir ./devdata/library -staging-dir ./devdata/staging
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/printherd ./cmd/printherd
```

## Writing

English only, short sentences, plain words, in the UI and the docs. Do not call the software safe, guaranteed or production-ready.
