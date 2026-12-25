# Changelog

Changes that matter to people who use printherd. Versions follow [Semantic Versioning](https://semver.org/). While the version starts with 0, any release can change how things work.

## Unreleased

This will be v0.1.0, the first public version. **It is a beta.** The automatic tests use a simulated printer. **No check on a real printer has a recorded result yet**: the list in [docs/HARDWARE-TEST.md](docs/HARDWARE-TEST.md) is open. Stay beside your printers.

### What it does

- Runs several Prusa MK3, MK3S and MK3S+ printers over USB from one Raspberry Pi, with stock Prusa firmware. Ten printers is the design target. It has not been tested.
- One dashboard with live status, temperatures, progress, time left and a 3D view of the print.
- Files come from PrusaSlicer, which sees each printer as an OctoPrint printer, or from the browser.
- Every start from the dashboard asks first if the bed is clear.
- Pause, resume, cancel and speed, on the dashboard. The printer's own knob is followed too.
- Alerts when a print finishes, fails, or needs someone.
- Print history, and logins for an admin and for guests.
- One command installs and updates it on the Pi. It refuses to stop or restart the program while a printer is busy, puts the old version back if a new one does not start, and can remove the program again.
- A print from the SD card is noticed also while a card shows an error. After a lost connection during such a print, the dashboard says not to clear the error until it has finished.
- A setup page takes a new admin from the first password to the first print.
- The PrusaSlicer setup file is made for the model (MK3, MK3S or MK3S+) and nozzle that you choose.
- A udev rule tells ModemManager to leave Prusa printers alone.
- One Pi can show and control the printers of other Pis.
- A simulator (`-sim`) to try it without a printer.

What it does not do is under "Known limits" in [docs/DESIGN.md](docs/DESIGN.md#known-limits).

### Different from the earlier private version

An earlier version was used privately and never published. If you have it, read [docs/UPGRADE.md](docs/UPGRADE.md) before you change anything.

- **New name.** The program, its service and its folders are now called printherd.
- **G-code is stored on the Pi by default**, in `/var/lib/printherd/library`. A network share still works, with the new flag `-library-share`. The flag `-allow-unmounted-library` is gone.
- **Two things must now be allowed by an admin:** that PrusaSlicer may start prints directly, and that guests may use the dashboard without a password. Both are off on a new install. They stay on when settings from the earlier version are kept.
- **A setup code** is needed to set the first admin password. The installer shows it, and it is in the program's log.
- **Fixed: the PrusaSlicer setup file named a printer profile that newer PrusaSlicer has renamed.** It now uses `Original Prusa i3 MK3S & MK3S+`, and the MK3 has its own profile.
- **Only an admin can download the PrusaSlicer setup file**, because it contains the API key.
- **Files larger than 500 MB are refused.**
- **Linked Pis compare files.** A print from the main Pi starts on a linked Pi only if both have the same file under that name. Update all linked Pis together: the main Pi refuses to start library files on a linked Pi that does not compare yet.
- **Cancel drops a waiting pause or resume.** Before, a resume pressed just before the cancel was still sent, and the nozzle could heat up and move back onto the part.
- **The card says "Cancelling…"** while the printer finishes its last command. The heaters can still be on then.
- **Stopping the service during a print tries to turn the heaters off.** Before, it only closed the USB port. It gives up after 8 seconds, so a printer in a heat-up can stay hot.
- **"Student" is now called "Guest".** The setting keeps its name in `config.json`, `allow_students`.
- **An old "bed is clear" answer is refused** when another print has started on that printer in between.
- Files with a command longer than 512 bytes are refused. Such a file could use up the memory of the Pi.
- Requests that a browser sends from another web site are refused, and pages have stricter security headers.
- Error messages say in plain words what is wrong and what to do.
- `printherd -version`, and the version in Settings.
