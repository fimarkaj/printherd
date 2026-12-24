# Contributing

Help is welcome: bug reports, fixes, better docs, and above all **results from real printers**.

Everyone who takes part follows the [code of conduct](CODE_OF_CONDUCT.md). Report security problems privately, as [SECURITY.md](SECURITY.md) says.

## You have a printer

Most of what printherd knows about the MK3 comes from the firmware's source code or is unconfirmed. If you can run some checks from [docs/HARDWARE-TEST.md](docs/HARDWARE-TEST.md), send the result as a [printer test result](https://github.com/fimarkaj/printherd/issues/new?template=printer_test.yml). A single check is useful, and so is a failed one. Read the safety part of that page first, and stay beside the printer.

## Build, test, run

You need Go 1.27 or newer. No printer is needed, and Linux, Windows and macOS all work for development.

```
go vet ./...
go test ./...
go test -race ./...    # needs a C compiler
```

Some tests depend on timing and can fail on a busy computer. Run them again before you look for a bug. `TestStageUnreadableFileIsNotOffline` always fails on Windows. The result on GitHub, from Linux, is the one that counts.

Five simulated printers, with the dashboard on http://localhost:8080:

```
go run ./cmd/printherd -sim 5 -settings-dir ./devdata/settings -library-dir ./devdata/library -staging-dir ./devdata/staging
```

The program prints a setup code. Type it on the first page to set a password.

A program for the Raspberry Pi, in `dist/` (on Windows, use Git Bash for this command):

```
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w" -o dist/printherd ./cmd/printherd
```

## Before you change code

[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md) says how the code is arranged, [docs/DESIGN.md](docs/DESIGN.md) what it should do, and [docs/PROTOCOL.md](docs/PROTOCOL.md) how the printer talks. For a larger change, open an issue first, so that no work is wasted.

### Behaviour that may not change

These rules protect people and printers. A pull request that breaks one is not merged.

- **Every start from the dashboard asks if the bed is clear.** The server enforces it, not only the page. Only PrusaSlicer's "Upload and print" can start without the question, and only when an admin has allowed it.
- **No resuming by itself** after a lost connection, a reset or a restart.
- **No reconnecting during a job.** If the link is lost, the print is over and a person decides what comes next.
- **One line in flight.** The next line goes out only after the `ok` for the last one.
- **Heaters off after a failed job**, as long as the USB link works. Stopping the service during a job tries the same.
- **Never send `M999`.** When the firmware has stopped itself, a person must look at the printer.

### Rules for a change

- **Every change in behaviour has a test.** If a printer is involved, the test runs against `internal/sim`. The simulator can lose an `ok`, pull the cable, send noise and more. Changes to sending or reading lines must keep the tests for wrong checksums, a lost `ok`, a cable pulled during a print, and noise.
- **Stock Prusa MK3 firmware.** Do not assume that a command from Klipper or Marlin 2 exists. A new fact about the printer goes into [docs/PROTOCOL.md](docs/PROTOCOL.md) with its mark: seen on hardware, from firmware source, or unconfirmed.
- **No new dependency without asking first.** Open an issue. The program uses the Go standard library, `go.bug.st/serial` and `golang.org/x/crypto`.
- **No build step for the web pages.** They are plain HTML, CSS and JavaScript, built into the program. No npm and no framework.
- **One program, no database.**
- **Keep what others use:** the paths under `/printer/<name>/api/` and `/link/v1/`, the field names in `config.json`, and version text that starts with "OctoPrint" for PrusaSlicer.
- **Plain English** with short sentences, in the program and in the docs.
- Keep a pull request to one subject. Run `gofmt`.
- Work that you copied from somewhere else goes into [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md), with its licence.

Never put an API key, a setup code, a password or a `config.json` into an issue, a commit or a picture.

Contributions are under the project's [MIT License](LICENSE).
