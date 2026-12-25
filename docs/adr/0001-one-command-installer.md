# One pasted command installs printherd

People who own a printer often do not know Linux, and the manual install takes about 25 commands. So each release has an `install.sh` that installs exactly that version and carries the checksums of its packages. People start it with one pasted line, `curl ... | sudo bash`.

## Considered options

- **A ready-made SD card image.** The easiest to use, but it must be rebuilt and tested for every Raspberry Pi OS update. Too much work for one maintainer today.
- **A Debian package from our own package server.** Updates would come with `apt upgrade`. That also means the service could restart in the middle of a print, which ends it.
- **Only the manual steps.** They stay in [INSTALL.md](../INSTALL.md) for people who want to see every step.

## Consequences

- The script runs as root, so it must stay easy to read from top to bottom. It can be downloaded and read first.
- The checksums protect against a damaged download. They do not protect against someone who takes over the GitHub account.
- An update never happens by itself. The installer refuses to restart the program while a printer is busy, and no option changes that.
