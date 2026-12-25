# What has been tested

**In short: nothing on real hardware has a recorded result yet.** All tests so far use a simulated printer.

## Real hardware

| Test | Result |
|---|---|
| Every item in [HARDWARE-TEST.md](HARDWARE-TEST.md) | Not done, or not recorded |

A few facts in [PROTOCOL.md](PROTOCOL.md) are marked "seen on hardware". They are single observations of how a printer behaves. They are not tests of printherd.

## What the automatic tests cover

The tests run with `go test ./...` and need no printer. They use the simulator in `internal/sim`. It plays an MK3 and can break things on purpose. They check these cases, among others:

- **Sending a file:** line numbers, checksums, resend requests, a lost `ok`, and noise on the line.
- **Lost connection:** the USB link drops during a print, or the printer restarts. The print is marked as interrupted and never goes on by itself.
- **A printer that stops answering,** and a firmware that stops itself (`MINTEMP` and similar).
- **Pause, resume and cancel,** also with the printer's own knob, and a filament runout.
- **Heaters off** after a print failed while the link still works, and when the service is stopped during a print.
- **The bed-clear question:** no start from the dashboard without it.
- **Files:** upload, names that are taken, full disk, a file that is too large, an unfinished copy, a share that is offline.
- **Login:** setup code, roles, and who may use which page.
- **The PrusaSlicer interface:** requests like the ones PrusaSlicer sends, but sent by the tests.
- **Linked Pis:** two copies of the program on one computer.
- **The setup page:** who may open it, its steps, and the profile names in the PrusaSlicer setup file.
- **The busy list** that the installer reads, with simulated printers.
- **The installer** (`deploy/install_test.sh`): refusals, updates, putting the old version back and removal, with stand-ins for `systemctl` and other commands.

CI also runs the installer on an arm64 Ubuntu machine with systemd and without printers.

**What this proves is limited.** The simulator was written from the notes in [PROTOCOL.md](PROTOCOL.md), and most of those are unconfirmed. If a note is wrong, the simulator is wrong in the same way, and the test still passes.

## What is untested

**Printers**

- Every model: MK3, MK3S and MK3S+.
- Every firmware version. The notes come from reading the source of 3.13 and 3.14.
- A complete print from start to finish, and its quality.
- Pause, resume and cancel, a filament runout, a pulled cable and a power cut.
- What the heaters do when the Pi goes away.
- Printers with an MMU, or with other changes.
- Whether the Pi sends lines fast enough for parts with many short curves.

**The Pi**

- Every Raspberry Pi model, and every version of Raspberry Pi OS.
- More than one printer at once. Ten is the design target.
- USB hubs, long cables, and cables without the 5 V line.
- Memory and CPU use with real printers.
- Running for days or weeks.
- The systemd service on a Pi. CI starts it on Ubuntu, without printers.
- The installer on a real Pi: a first install, an update, and the refusal during a real print.
- The udev rule.
- The steps in [INSTALL.md](INSTALL.md), [UPGRADE.md](UPGRADE.md), [UNINSTALL.md](UNINSTALL.md) and [WINDOWS-SHARE.md](WINDOWS-SHARE.md) as a whole.

**Around it**

- A real PrusaSlicer, both for uploads and for importing the setup file, for any model or nozzle.
- A real network share, and what happens when its computer is switched off.
- Two real Pis linked to each other.
- Phones, tablets, and browsers other than Chrome.

## Report a result

A failed test is as useful as a good one. **Stay beside the printer during every test.** Read "For your safety" in [HARDWARE-TEST.md](HARDWARE-TEST.md#for-your-safety) first.

1. Choose one or more items from [HARDWARE-TEST.md](HARDWARE-TEST.md).
2. Do what it says under "Do", and write down what it asks for under "Record".
3. Open an issue in the [project's issue list](https://github.com/fimarkaj/printherd/issues). [SUPPORT.md](../SUPPORT.md) says what belongs there.

Please include:

- the printherd version: run `printherd -version`, or look at the bottom of the Settings page
- the printer model and firmware version
- the Pi model, the Raspberry Pi OS version, and the USB hub if there is one
- the PrusaSlicer version, if you used it
- which item you tested, what you expected, and what happened
- the log from that time: `journalctl -u printherd --since "1 hour ago"`

**Read the log before you share it.** Remove any setup code, API key, address, and names that you want to keep private. The names of your printers and files, and the printers' serial numbers, are in the log too. Never share `config.json` or the PrusaSlicer setup file, because both contain the API key.
