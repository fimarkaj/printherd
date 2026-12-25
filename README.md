<p align="center">
  <img src="internal/web/static/logo.svg" alt="printherd logo: a printer nozzle with horns above a print bed" width="96" height="96">
</p>

<h1 align="center">printherd</h1>

<p align="center">One Raspberry Pi and one web page for several Prusa MK3 printers on USB.</p>

![The printherd dashboard with six simulated printers: three free, one printing, one paused and one finished](docs/images/dashboard.png)

*All pictures here show simulated printers.*

## Status: beta

The first version is **v0.1.0**, and it is a beta.

<!-- Remove this paragraph when v0.1.0 is released. -->
**v0.1.0 is not released yet, so the install command below does not work today.** There is a test version, for people who want to help with testing:

```
curl -fsSL https://github.com/fimarkaj/printherd/releases/download/v0.1.0-rc.1/install.sh | sudo bash
```

**No test on a real printer has a recorded result yet.** The automatic tests use a simulated printer. [What has been tested, and what has not](docs/TESTED.md) has the full list.

This project is built with the help of AI coding tools.

## Read this first

3D printers get hot, move by themselves and can start a fire.

- **Never leave a printer unattended because of this software.** It is not a protection system.
- It does not replace the protection in the printer's own firmware.
- **If the USB link is lost, the Pi cannot switch the heaters off.** No command can reach the printer. Go to the printer and switch it off there.
- There is **no warranty**. You use it at your own risk. See the [licence](LICENSE).

**Use it only on a local network that you trust.** It uses plain HTTP, so others on the network may be able to read the password. Never make it reachable from the internet. [SECURITY-MODEL.md](docs/SECURITY-MODEL.md) explains why.

printherd is not affiliated with or endorsed by Prusa Research, OctoPrint or Raspberry Pi.

## Install

![The Raspberry Pi connected to four printers with USB cables, to the router and to its power supply](docs/images/wiring.png)

The main setup is a Raspberry Pi and up to four printers, with one USB cable each and no hub. [PARTS.md](docs/PARTS.md) lists what to buy. More than four printers need a USB hub with its own power supply, and that is untried.

Write Raspberry Pi OS Lite (64-bit) to an SD card, connect to the Pi, and run:

```
curl -fsSL https://github.com/fimarkaj/printherd/releases/latest/download/install.sh | sudo bash
```

This runs a script as root. You can [download it and read it first](docs/INSTALL.md#3-run-the-installer). Then open the address that it shows. The setup page takes you to the first print.

[docs/INSTALL.md](docs/INSTALL.md) has every step, and also how to [install by hand](docs/INSTALL.md#install-by-hand).

- [Keep the files on a Windows computer](docs/WINDOWS-SHARE.md) (optional)
- [Upgrade](docs/UPGRADE.md)
- [Remove it](docs/UNINSTALL.md)
- [Fix a problem](docs/TROUBLESHOOTING.md)

## What it does today

These features are in the program and run with simulated printers.

- **One command** installs and updates it. It refuses to restart while a printer is busy.
- **A setup page** for the first run: find the printers, name them, connect PrusaSlicer for your model and nozzle, and make a first print.
- **One dashboard** with every printer: state, temperatures, progress and time left. It updates by itself.
- **Upload** G-code in the browser, or send it from PrusaSlicer.
- **Start** one file on one or more printers. The dashboard always asks "Is the bed clear?" first.
- **Pause, resume, cancel**, and change the print speed.
- **3D view** of a file, and of how far a print is.
- **Alerts** when a print finishes, fails, or needs a person.
- **Print history** and a file library with search.
- **Two roles:** an admin with a password and, if the admin allows it, guests without one.
- **Printer names** that you choose. A printer can show its name on its own screen, so you can find it.
- **Linked Pis:** one dashboard can show the printers of a second Pi.

It never continues a print by itself after an error or a lost connection.

![The question "Is the bed clear on: 4, 5?" with the buttons "No, not yet" and "Yes, start"](docs/images/start-dialog.png)

![A file preview: a 3D view of a vase, with print time, filament and temperatures next to it](docs/images/library-3d.png)

## Try it in one minute

You need no printer and no Pi. You need [Go](https://go.dev/dl/) 1.27 or newer, and [Git](https://git-scm.com/).

```
git clone https://github.com/fimarkaj/printherd.git
cd printherd
go run ./cmd/printherd -sim 5 -settings-dir ./devdata/settings -library-dir ./devdata/library -staging-dir ./devdata/staging
```

The first start takes longer, because Go downloads two libraries and builds the program. Then you see:

```
  No admin password yet. Open the dashboard and type this setup code:

      XXXX-XXXX
```

1. Open <http://localhost:8080> in a browser.
2. Type the setup code from your window, and choose a password. The setup page opens.
3. Five simulated printers are waiting. Press **Go to the dashboard**. Upload `examples/simulator-only.gcode` from the folder you just cloned, and start it. That file is only for the simulator. Never send it to a real printer.

A simulated printer takes real time to heat up, but it does not wait for moves. A print ends much sooner than a real one. Stop the program with Ctrl+C. Everything it saved is in the folder `devdata`.

## Supported printers

It is written for the **Original Prusa i3 MK3, MK3S and MK3S+** with the normal Prusa firmware, connected by USB. **None of them has a recorded test yet.**

Other printers and Klipper are not supported. An MMU has not been considered.

**Up to 10 printers on one Pi is a design target, not a tested fact.** Start with one.

## How it works

- printherd is one program, written in Go. It needs no database and no other service.
- Uploaded files go into the library, a normal folder on the Pi.
- When you start a print, the file is copied into the Pi's memory. The Pi then sends it to the printer line by line over USB.
- PrusaSlicer talks to printherd as if it were an OctoPrint server. The interface is described in [docs/API.md](docs/API.md).

More: [design](docs/DESIGN.md), [architecture](docs/ARCHITECTURE.md), [the printer's USB protocol](docs/PROTOCOL.md) and the [glossary](GLOSSARY.md).

## Known limits

- **Cancel can take minutes during a heat-up.** It waits until the heat-up command has finished, and the heaters stay on until then. To stop at once, use the printer's knob or its power switch.
- **Stopping or restarting the service during a print ends the print.** printherd tries to turn the heaters off first, but it cannot during a heat-up, after a crash or when the Pi loses power. The same is true for restarting the Pi. Do it only when all printers are idle.
- **A lost USB link ends the print.** An interrupted print cannot be continued.
- **Opening the USB port is expected to reset the printer.** So starting printherd also ends a print that runs from the printer's own SD card.
- The largest file is 500 MB. A print also needs that much free memory on the Pi.
- G-code files are not checked for harmful commands.
- The interface is in English only.

The full list is in [docs/DESIGN.md](docs/DESIGN.md#known-limits).

## Contributing

Reports from real printers help most right now. [docs/TESTED.md](docs/TESTED.md#report-a-result) says how to send one. For code, read [CONTRIBUTING.md](CONTRIBUTING.md) first. Report security problems as described in [SECURITY.md](SECURITY.md), not in a public issue.

## Licence

[MIT](LICENSE).

## Credits

- [go.bug.st/serial](https://github.com/bugst/go-serial) opens the USB ports.
- [golang.org/x/crypto](https://pkg.go.dev/golang.org/x/crypto) protects the password.
- [three.js](https://threejs.org/) draws the 3D view.
- [Prusa-Firmware](https://github.com/prusa3d/Prusa-Firmware) and [PrusaSlicer](https://github.com/prusa3d/PrusaSlicer) are open source. Reading them made this possible.
- [OctoPrint](https://octoprint.org/) defined the upload interface that PrusaSlicer uses here.

Licences of the included parts are in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
