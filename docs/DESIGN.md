# Design

What printherd does, and the choices behind it. The code is described in [ARCHITECTURE.md](ARCHITECTURE.md), and the printer's serial language in [PROTOCOL.md](PROTOCOL.md). Words with a special meaning are in the [glossary](../GLOSSARY.md).

## What it is for

One Raspberry Pi runs several Prusa MK3, MK3S or MK3S+ printers over USB. People send files from PrusaSlicer or a browser and watch every printer on one page.

- The printers run stock Prusa firmware. Klipper and other firmware are not supported.
- It is made for a local network that you trust. It uses plain HTTP and is not meant to be reachable from the internet.
- It is one program, with no database.
- The interface is in English only.

## Installing and updating

A release has one script, `install.sh`, that installs exactly that version. Running the script of a newer release updates. [ADR 0001](adr/0001-one-command-installer.md) says why.

- Stopping or restarting printherd is expected to reset the printers, so the installer looks first. It refuses while a printer on this Pi is busy, and no option changes that. It asks when it cannot know: the running program has no busy list, or Prusa printers are plugged in while printherd is not running.
- **The busy list** is the file `busy` in the staging folder, one line with name and state for each busy printer. The program keeps it up to date. It lists printing, pausing, paused, needs attention, a cancel that is not finished, printing from SD (also on a card that shows an error), and a lost connection during a print from SD.
- It does not install an older version over a newer one.
- Only one run of the script works at a time.
- If an update does not start or does not answer within 30 seconds, it puts the old files back. If the new version already lists a busy printer, it leaves it in place. If a file cannot be put back, for example on a full disk, it says which one.
- It also installs a udev rule that tells ModemManager to leave Prusa devices alone.

## The setup page

After the first admin password of a new install, the browser goes to `/setup`. It has four steps: find the printers, name them (with the naming wizard), connect PrusaSlicer, and a first print. Each step can be skipped. Which steps are done is read from what is true now, not from a saved step number.

- In the PrusaSlicer step, the admin chooses a model (MK3, or MK3S and MK3S+) and a nozzle (0.25, 0.4, 0.6 or 0.8 mm), for all printers or for each. The choice is saved.
- The dashboard shows an admin **Finish setting up** until someone presses **Finish** or dismisses it. Settings always has a link to the page.
- It is not offered by itself on an install that already had a password, or on one that already has a named printer, a saved choice or a linked Pi.

## The PrusaSlicer setup file

An admin downloads it from the setup page or Settings. It holds one physical printer `Farm <name>` for each printer, with its address, the API key and a printer profile. The profile is one of PrusaSlicer's own, by name: `Original Prusa i3 MK3S & MK3S+` or `Original Prusa i3 MK3`, with ` 0.25 nozzle`, ` 0.6 nozzle` or ` 0.8 nozzle` added when the nozzle is not 0.4 mm. A printer without a saved choice, and every printer of a linked Pi, gets `Original Prusa i3 MK3S & MK3S+`. The address in the file is the one the browser used to reach the Pi.

## Printers

A printer is recognised by its USB serial number. If two connected printers report the same serial, or one reports none, the physical USB port is used instead. The program looks for printers every 3 seconds.

A new printer appears as `unnamed-` and the start of its serial number. An admin gives it a name: 1 to 24 letters, digits, `-` or `_`. Names are unique, and upper and lower case count as the same.

A printer can be renamed at any time, also while it prints. The name it had becomes an old name. Old names keep working in PrusaSlicer until an admin removes them.

**Identify** shows "I am (name)" on the printer's screen and beeps three times. The **naming wizard** (Settings, "Name the printers") goes through the printers one by one: each shows "Name me" and beeps until it has its name. A printer that is printing shows the message but does not beep.

## Files

By default the library is a normal folder on the Pi, `/var/lib/printherd/library`. It is created if it is missing.

A network share can be used instead. You mount the share yourself, point `-library-dir` at the mount point and add the flag `-library-share`. In this mode an unmounted share counts as offline, and nothing is ever written to the empty folder under it.

- Only `.gcode` files are accepted and listed.
- Uploads go to the top folder of the library. Subfolders made by other means are shown and can be printed from. Hidden files and folders are skipped, and links are not followed.
- An upload never replaces a file. If the name is taken, the new file is saved as `name (2).gcode`, `name (3).gcode` and so on.
- With a local folder, an upload that would leave less than 256 MiB free on the disk is refused. A network share is refused only when it is really full.
- Files stay until an admin deletes them, or someone deletes them outside printherd. The dashboard warns when the disk is 90% full.

**Prints run from a copy.** Start copies the file to the staging folder, `/run/printherd`, which is in RAM. The printer reads that copy, so the library can go offline during a print. Each start makes a fresh copy, and all printers in that start share it. A copy is deleted one hour after the last job that used it ends. A copy for a question that nobody answered is deleted when the question expires.

Start is refused while a file is still changing, or when it contains a long run of empty bytes, which means the copying is not finished or the file is damaged. It is also refused when a command in the file is longer than 512 bytes: a printer cannot read that. Comments may be of any length. A file without PrusaSlicer's end marker gets a warning, and can still be started.

## Starting a print

**The bed-clear rule.** Every start from the dashboard first asks "Is the bed clear on: ...?" and names every printer that will start. Nothing on the dashboard skips it. An answer does not count any more once another print has started on that printer. The server enforces this: a start needs a token that is given out only with the question. The token works once and expires after 2 minutes.

Only idle printers can start. If one of the chosen printers is busy, the question is not asked and nothing starts. If a printer becomes busy after the question, the others still start and the dashboard names the one that did not.

**From PrusaSlicer.** Each printer has the address `http://<pi>/printer/<name>` and works in PrusaSlicer as a printer of host type OctoPrint, with the API key from Settings. **Upload** only stores the file. **Upload and print** depends on the setting "Allow PrusaSlicer to start prints directly":

- **Off** (new installs): the file is stored and marked as ready for that printer. A person starts it on the dashboard and answers the bed-clear question.
- **On** (installs upgraded from a version without this setting): an idle printer starts at once, **without the bed-clear question**. Whoever sends the file must know that the bed is clear.

With the setting on, the printer still does not start if it is not idle, if the file is incomplete or damaged, or if PrusaSlicer's end marker is missing. The file is then marked as ready instead.

The list of ready files is kept in memory. A restart forgets it, but the files stay in the library.

## During a print

A card shows the state, temperatures, file, progress and time left. The numbers come from the file's `M73` lines when it has them. A 3D view shows how far the print is.

- **Pause** shows "Pausing…" until the printer confirms. Behind a heat-up or bed levelling this can take minutes.
- **Cancel** lets the line in flight finish, and drops everything that was waiting behind it, such as a pause or a resume. Until then the card says "Cancelling…", and the heaters can still be on. A running print then gets heaters and fan off, a 10 mm lift, X homed and motors off. A paused print is stopped where it is and is never reheated.
- **Speed** goes from 50% to 200% in steps of 10. Every print starts at 100%. A change on the printer's own knob is not shown.
- **The printer's knob** works too. Pause, resume and stop on the knob are followed on the dashboard. After a stop the card says "Stopped".
- **An error** stays on the card until it is dealt with, and the panel gives advice that fits its cause. An error that the printer got over, such as a line that had to be sent again, is cleared when the next print starts.
- **Restart** and **Clear error** are for an admin. Restart closes and reopens the USB port, which is expected to reset the printer. It is refused while a print is running, and never happens by itself.
- **Alerts** appear when a print finishes, fails, is interrupted, is stopped at the printer, loses its connection or needs someone. The card changes, and the browser plays a sound while the page is open. Browsers allow notifications only on `localhost` or over HTTPS, so on the Pi's normal address there are none. Cancelling on the dashboard raises no alert.

Prints started from a printer's own SD card are shown with their progress. They can be paused and stopped only at the printer.

printherd asks each idle printer every 5 seconds whether it prints from its card. It also asks while a card shows an error, but not after the firmware stopped itself for safety. Such a card keeps its error, offers no **Restart**, and says that the printer is printing.

## Print history

Every print that ends is recorded: printer, file, start and end time, outcome, and where it came from (PrusaSlicer, browser or SD card). The outcome is finished, cancelled, failed or interrupted. The newest 5000 records are kept, and no names of people. For prints from an SD card the file name is unknown and the outcome is only a rough guess.

## Login

There are two roles.

| | Guest | Admin |
|---|---|---|
| See printers, library, history | yes | yes |
| Upload files and start prints | yes | yes |
| Pause, resume, cancel, change speed, dismiss an alert | yes | yes |
| Clear error, Restart, Identify, rename | no | yes |
| Delete files | no | yes |
| Change settings, API key, password, linked Pis | no | yes |

The admin logs in with one shared password. A guest has no password, and this login works only while the setting "Allow guests without a password" is on. It is off on new installs and on for upgraded ones.

- A session lasts 12 hours for both roles.
- Changing the password ends every other session, guest sessions included.
- One address may try to log in five times a minute. Correct passwords count too.

**First setup.** The first visitor sets the admin password, and must type a one-time code that the program writes to its log. The installer shows it too. On a new install the [setup page](#the-setup-page) follows. If the settings folder cannot be written, no password can be set.

**The API key.** One key is used by PrusaSlicer and by a linked main Pi. It can also restart and rename printers through the linked-Pi interface, so treat it like a password. The PrusaSlicer setup file contains the key, so only an admin can download it. More in [SECURITY-MODEL.md](SECURITY-MODEL.md).

## Linked Pis

One Pi can show and control the printers of others. An admin adds the other Pi in Settings under "Linked Pis", with a label, its address and its API key.

- Its printers appear as normal cards with the Pi's label. Pause, resume, cancel, speed, Clear error, Restart, Identify and rename are passed on.
- One bed-clear question covers all chosen printers on all Pis.
- PrusaSlicer can use the main Pi's address for every printer. The upload is passed on, and the Pi with the printer applies its own settings for "upload and print".
- History shows the prints of all Pis.
- If a linked Pi gives no answer for 6 seconds, its cards say it is offline and lose their buttons. Its printers keep printing.
- Names must be unique across the Pis. If two printers have the same name, both cards show a warning and uploads to that name are refused.

**Each Pi has its own library.** A start from the main Pi asks the linked Pi for a file with the same path in the linked Pi's own library. Nothing starts if the file is not there, or if a different file has the same name there: the linked Pi compares the size and SHA-256 of the main Pi's file with the copy it is going to print from. The message then says what to do: send the file to that printer from PrusaSlicer, or let both Pis use the same network share.

- Files sent from PrusaSlicer go straight to the right Pi. "Ready to start" and "Print again" on a linked printer's card use the linked Pi's own file, so they work without a copy on the main Pi.
- If the linked Pi runs an older version that does not compare, the main Pi refuses to start library files there, also with a shared folder. Update the linked Pi, or start the print on its own dashboard. An older main Pi still works with a newer linked Pi, but without this check.

## When something fails

| What happens | What printherd does |
|---|---|
| USB link lost during a print | The print is marked interrupted, the card says "Connection lost" and an alert appears. It does **not** reconnect or resume. The port stays closed until an admin presses Clear error or Restart |
| USB link lost during a print from the SD card | The card says "Connection lost" and that the printer may still be printing. Clear error would reopen the port, which is expected to end that print. Wait until it has finished |
| USB link lost while idle | It reconnects by itself |
| Printer is switched off, but on USB | The card asks "No answer. Is the printer switched on?" It tries again by itself, at least once a minute |
| The printer's port cannot be opened | The card says why: no permission (the user is not in the `dialout` group), or another program uses the port. It tries again by itself |
| No printer is connected | The dashboard and the log say so. A printer that is plugged in is found by itself |
| Printer resets during a print | The print is marked interrupted and nothing more is sent from the file. Heaters off is sent once the printer answers |
| Printer stops answering during a print | After 10 seconds the last line is sent again. After 30 more seconds the print fails and heaters off is sent |
| Firmware stops itself (`MINTEMP`, thermal runaway and so on) | The print fails with the firmware's message and Start is refused until the error is cleared. It never sends `M999` |
| Filament runout, filament change, `M0` | "Needs attention" with an alert. It waits as long as needed |
| Print stopped with the knob | It stops sending at once, sends heaters off and shows "Stopped" with an alert |
| Library not reachable | Uploads and Start are refused. Running prints, status, pause, resume and cancel go on. It recovers without a restart |
| A file is larger than 500 MB | The upload is refused. A file that got into the library another way cannot be started |
| Not enough memory for a print copy | Start is refused and says so. Running prints are not touched |
| Settings folder missing or not writable | Settings are kept in memory only, and the dashboard warns about it |
| The service is stopped or restarted during a print | The print is marked interrupted. printherd tries for up to 8 seconds to turn the heaters off, then closes the port |
| A new version does not start after an update with the installer | The old version is put back |
| The program crashes | systemd starts it again. Running prints are lost, and no "heaters off" is sent |

## Known limits

- **It is not a fire protection system.** Do not leave printers alone because this program is watching them.
- **If the USB link is lost, the Pi cannot switch the heaters off.** No command can reach the printer. What the printer then does is up to its firmware, and this has not been checked. Go to the printer and switch it off.
- **Cancel can take minutes during a heat-up.** The command that waits for the temperature must end first, and the heaters stay on until then. To stop at once, use the printer's knob or its power switch.
- **Restarting the service ends every running print.** So does restarting the Pi. Opening the ports again is expected to reset every printer, also one that prints from its own SD card. Restart only when all printers are idle.
- **Stopping the service during a print only tries to turn the heaters off.** Each printer first has to finish the command it is running. If that takes more than 8 seconds, as in a heat-up, bed levelling or a filament change, the port is closed and the heaters can stay on. The same happens after a crash or when the Pi loses power. Go and check every printer that was printing.
- **An interrupted print cannot be continued.**
- **The installer sees only what printherd sees.** It knows about printers on its own Pi, not on linked Pis, and about a print from an SD card only after printherd has noticed it.
- **Ten printers is a design target, not a tested fact.** So is staying under about 50 MB of memory.
- **One line in flight.** Whether this is fast enough for parts with many short curves at high speed has not been measured.
- **Staging uses RAM.** A file larger than the free space in `/run/printherd` cannot be started.
- **The network traffic is not encrypted.** Passwords and the API key can be read by others on the same network.
- **Much of the printer's behaviour is unconfirmed.** See the marks in [PROTOCOL.md](PROTOCOL.md) and the open checks in [HARDWARE-TEST.md](HARDWARE-TEST.md).

## Files and flags

The program writes only to its settings, library and staging folders, which includes the busy list. Logs go to standard output. The installer is a separate script and writes the program files.

| Flag | Default | Meaning |
|---|---|---|
| `-settings-dir` | `/var/lib/printherd` | `config.json` and `history.jsonl` |
| `-library-dir` | `/var/lib/printherd/library` | The G-code files |
| `-library-share` | off | The library folder is a mounted network share |
| `-staging-dir` | `/run/printherd` | Copies that prints run from, in RAM |
| `-listen` | `:8080` | Web address. The supplied systemd unit uses `:80` |
| `-port` | none | Run one printer, named P01, on this serial port, without searching USB |
| `-serial-log` | off | Log every line to and from the printers |
| `-sim` | 0 | Run this many simulated printers instead of real ones |
| `-sim-prefix` | `SIM` | First part of the simulated printers' names |
| `-version` | off | Print the version and exit. Settings shows it to an admin too |
