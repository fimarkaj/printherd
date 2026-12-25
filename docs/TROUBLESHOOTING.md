# Troubleshooting

Messages in **bold** are the exact words that the program uses. `<name>` and `<file>` stand for your own names. Search this page for a part of your message.

**If a printer does something dangerous, switch it off at its power switch first.** Do not look for the reason on the dashboard.

- [The installer](#the-installer)
- [First checks](#first-checks)
- [The page does not open](#the-page-does-not-open)
- [Login and password](#login-and-password)
- [The setup page](#the-setup-page)
- [A printer does not appear, or has an error](#a-printer-does-not-appear-or-has-an-error)
- [A print does not start](#a-print-does-not-start)
- [During a print](#during-a-print)
- [Uploads and the library](#uploads-and-the-library)
- [PrusaSlicer](#prusaslicer)
- [Settings are not kept](#settings-are-not-kept)
- [Linked Pis](#linked-pis)
- [Ask for help](#ask-for-help)

## The installer

The installer is `install.sh`. It shows one of these and stops. `<...>` stands for a word or a number that it fills in.

| Message | What to do |
|---|---|
| **Run this as root. Use: ... \| sudo bash** | Put `sudo` before `bash`, as in [INSTALL.md](INSTALL.md#3-run-the-installer) |
| **This needs Linux that was started with systemd, such as Raspberry Pi OS.** | Run it on the Pi, not on your own computer |
| **These commands are missing: <commands>** | Use Raspberry Pi OS Lite (64-bit), or install the programs that have these commands |
| **This is a 32-bit system. Write the card again with Raspberry Pi OS Lite (64-bit).** | See [step 1](INSTALL.md#1-write-the-sd-card) |
| **There is no printherd package for this kind of computer: <kind>** | Use a 64-bit Raspberry Pi |
| **Not enough disk space in <folder>. 100 MB must be free.** | Delete files. `df -h` shows the space |
| **The older program "printfarm" is running. Both would open the same printers.** | Follow [UPGRADE.md](UPGRADE.md#from-printfarm-to-printherd) |
| **Port <number> is used by another program: <name>.** | Stop or remove that program, then run the installer again |
| **These printers are busy. A restart of printherd would end their prints:** | Wait until the prints are done. No option changes this. For `connection_lost`, the printer may still be printing from its SD card. Do not press **Clear error** or **Restart** while it is printing: that ends the print. Wait until it has finished, then press **Clear error** |
| **... is not a normal file, so it is not known whether a printer is busy.** | The busy list was replaced by something else. The program does not do this. Find out what did, before you remove it |
| **Another run of this script is working now.** | Wait until the other run has ended |
| **NOT everything could be put back.** | Some files could not be written, often because the disk is full. Run `df -h`, make room, and run the install command again. Do not restart the computer before that |
| **Is every printer idle? [y/N]** | Walk to the printers and look. Type `y` only if none is printing or paused |
| **There is no terminal to ask on, so nothing was restarted.** | Look at every printer. If all are idle, run it with `--yes`: `curl ... \| sudo bash -s -- --yes` |
| **Stopped. printherd was not stopped or restarted.** | You did not answer `y`. Run it again when all printers are idle |
| **The download failed. Nothing was changed.** | Check the network of the Pi, and run it again |
| **The checksum of the package is wrong. Nothing was changed.** | Run it again. If it happens again, do not install. [Report it](../SECURITY.md) |
| **This is not a printherd package: <file> is missing.** | With `--from`, give the `.tar.gz` package of a release |
| **The program in the package does not run here. Nothing was changed.** | The package is for another kind of computer, or is damaged |
| **The package holds version <version>, not <version>. Nothing was changed.** | With `--from`, use the `install.sh` and the package of the same release |
| **The installed version, <version>, is newer than <version>. Nothing was changed.** | To go back, see [UPGRADE.md](UPGRADE.md#go-back-to-the-older-version) |
| **This copy of the script has no version in it.** | You took `install.sh` from the source. Take it from a release, or use `--from` |
| **printherd <version> was installed, but it did not start or does not answer.** | Read the log lines above the message, and see [First checks](#first-checks). The service may keep trying. To stop it: `sudo systemctl disable --now printherd` |
| **The update failed. The old version is back and running.** | The log lines above say why the new version did not start. [Report it](TESTED.md#report-a-result) |
| **The update failed. The old files are back, but printherd does not answer.** | See [First checks](#first-checks) |
| **systemctl did not answer.** | The system has a problem. Look at `systemctl status` |

## First checks

Connect to the Pi with `ssh`, as in [INSTALL.md](INSTALL.md#2-connect-to-the-pi).

Is the program running?

```
systemctl status printherd --no-pager
```

You should see `Active: active (running)`.

What does it say?

```
journalctl -u printherd -n 50 --no-pager -o cat
```

You should see its last 50 messages. Lines with `level=WARN` or `level=ERROR` are the interesting ones.

**Do not restart the service as a first try.** A restart ends every running print, and the heaters can stay on. Restart only when all printers are idle.

## The page does not open

| You see | Reason and what to do |
|---|---|
| The browser finds nothing at `http://printherd.local/` | Try the number instead: `http://<PI-ADDRESS>/`. Some networks and computers cannot use names that end in `.local` |
| `Active: failed` or `activating (auto-restart)` | The program stops at once. The log says why. See the next rows |
| `bind: address already in use` | Another program uses port 80. `sudo ss -ltnp` shows which one. Stop it, or use another port with `-listen` |
| `bind: permission denied` | Port 80 needs a right that the supplied service file gives. You started the program by hand, or with another service file. Use `-listen :8080` for a try |
| `flag provided but not defined: -allow-unmounted-library` | The service still uses a flag of the old program. See [UPGRADE.md](UPGRADE.md#from-printfarm-to-printherd) |
| `-library-share needs -library-dir: give the folder where the network share is mounted` | Add `-library-dir` with the folder of the share |
| `status=226/NAMESPACE` in the service status | A folder in a `ReadWritePaths=` line does not exist. Create it |

After a change to a service file, run `sudo systemctl daemon-reload` and restart the service while all printers are idle.

## Login and password

| Message | What to do |
|---|---|
| **That is not the setup code. It changes every time printherd starts: take the newest one from the log.** | Run `journalctl -u printherd --no-pager -o cat \| grep setup_code \| tail -n 1` and type the code from that line |
| **A password was already set. Log in with it.** | Someone else has set the password. If nobody you know did it, set a new one as described in [SECURITY-MODEL.md](SECURITY-MODEL.md#if-you-lost-the-admin-password) |
| **Too many login attempts. Wait a minute and try again.** | One address may try five times a minute. Correct passwords count too |
| **Wrong password.** | If it is lost, follow [SECURITY-MODEL.md](SECURITY-MODEL.md#if-you-lost-the-admin-password) |
| **Using the farm without a password is switched off. Log in with the admin password.** | An admin can switch this on: **Settings > Who can print, and how** |
| **Admin only.** | You use the farm as a guest. Log in as admin |
| **Settings storage missing: check the settings folder.** | See [Settings are not kept](#settings-are-not-kept) |

A login ends after 12 hours. That is normal.

## The setup page

| You see | What to do |
|---|---|
| The setup page does not come up after you set the password | It opens by itself only on a new install. Press **Open the setup page** at the bottom of **Settings**, or go to `http://<PI-ADDRESS>/setup`. It is for the admin only |
| The command for the setup code shows nothing | Put `sudo` before `journalctl`. If a password is already set, there is no code |
| **No printer yet. Plug one into the Pi with a USB cable and switch it on. It appears here within a few seconds.** | Check that the printer is on. Use a USB data cable. Do not use a cable or adapter that blocks the 5 V line. Plug in only a printer that is not printing |
| **No answer. Is the printer switched on?** | Switch it on, and wait a minute |
| **Not connected. Check that it is switched on and the cable is in.** | Check both |
| **Lost its USB connection. Open the dashboard to see what to do.** or **Error. Open the dashboard to see what to do.** | The card on the dashboard says more |
| **This page stopped updating. Reload it.** | Reload the page. You may have to log in again |
| **There is no printer to put in the file yet. Do step 1 first.** | Connect a printer |
| **This address only works on this computer. Open this page with the Pi's address before you download.** | Open the page as `http://<PI-ADDRESS>/setup` |
| **invalid form token, reload the page** | Reload the page, and try again |

## A printer does not appear, or has an error

| Message | What to do |
|---|---|
| **No printers found. Connect a printer to the Pi with a USB cable and switch it on. It appears here within a few seconds.** | Run `ls -l /dev/serial/by-id/`. If there is no line with `Prusa`, the Pi does not see the printer. Try another cable: many can only charge. Do not use a cable or adapter that blocks the 5 V line, because the USB chip of the MK3 gets its power from it. Then try another USB port, without a hub |
| **No answer. Is the printer switched on?** | The Pi sees the USB connection, but the printer sends nothing. Switch it on and wait a minute. The Pi tries again by itself |
| **No permission to use the printer's port ... The user that runs printherd must be in the dialout group.** | Run `sudo usermod -aG dialout printherd`. Restart the service when all printers are idle |
| **The printer's port ... is in use by another program. Close that program; printherd tries again by itself.** | OctoPrint, or the old printfarm service, uses the same printer. Stop it. Only one program can use a printer |
| **Switched off or unplugged.** | Check the power and the cable |
| **Connection lost** | The USB link broke during a print. The Pi can **not** switch the heaters off now. Go to the printer. Afterwards an admin presses **Clear error**. The print cannot be continued |
| **The connection was lost during an SD card print** | The printer may still be printing. Do **not** press **Clear error** or **Restart** while it prints: that ends the print. Wait until it has finished, then press **Clear error** |
| **printer restarted during print** | The printer lost power, or someone pressed its reset button. Take the part off the bed, then press **Clear error** |
| **printer stopped responding: no ok for line ...** | The printer was silent for too long. Look at its screen, and check the cable. Then press **Clear error** |
| **Heaters switched off. MINTEMP ...**, **MAXTEMP**, **Thermal Runaway**, **Printer stopped due to errors**, **kill() called** | The printer stopped itself for safety. This text is the printer's own. Look at the printer first, and find the reason. Often it is the cable or plug of the part that the text names. Then press the printer's reset button, and **Clear error** |

Only an admin sees **Clear error** and **Restart**. Restart closes and opens the USB port, and that is expected to reset the printer. After a lost connection, Clear error opens the port again too. After a lost connection during an SD card print, wait until that print has finished.

## A print does not start

| Message | What to do |
|---|---|
| **Not ready to start: <name> (...). Only idle printers can start.** | One of the chosen printers is busy or has an error. Nothing was started |
| **Start refused: the bed-clear question was not answered, was already used, or has expired. Press Start again.** | The question is valid for 2 minutes. Start again |
| **Start refused: <file> is still being copied, try again in a moment.** | Something still writes to the file. Wait, then try again |
| **Start refused: <file> is not G-code that a printer can read: one of its lines is far too long. Export it again from PrusaSlicer.** | The file is damaged, or is not G-code. Export it again |
| **Another print was started on <printer> after this question. Look at the bed, and press Start again.** | Someone else used the printer while the bed-clear question was open. Look at the bed first |
| **Start refused: <file> is still being copied or damaged (it contains a run of empty bytes). Wait for the copy to finish, or export it again.** | If waiting does not help, export the file again |
| **This file doesn't look like a complete PrusaSlicer file ...** | The file may be cut short, or it is from another slicer. Export it again, unless you know that it is complete |
| **Start refused: not enough free memory on the Pi for a copy of <file>.** | Each print needs a copy in memory, and copies stay for an hour. `df -h /run` shows the free space. Try later, or slice a smaller file |
| **Start refused: <file> is larger than printherd can print. The largest G-code file printherd accepts is 500 MB.** | Slice the part in pieces, or with less detail |
| The file is there, but the card says **Ready: <file>** and nothing moves | This is normal after "Upload and print". Click the card and answer the question |

## During a print

| You see | Reason |
|---|---|
| **Cancelling…** for minutes | The printer is heating up, or levels its bed. It must finish that command first, and the heaters stay on until then. To stop at once, use the knob or the power switch |
| **Pausing…** for a long time | The same reason |
| **Needs attention**, and **Filament runout: load new filament at the printer and confirm on its screen.** | Do what it says, at the printer. The print then goes on by itself |
| **The printer is waiting for someone at its screen** | The file or the printer wants something. Look at the printer's screen |
| **<name> is printing from its SD card. Stop it at the printer first.** | printherd can only watch such a print |
| The printer stutters on curves | It may get its lines too slowly. This has not been measured. Please [report it](TESTED.md#report-a-result) with the file |
| `no ok, resending` in the log, now and then | An answer from the printer was lost, and the line was sent again. If it happens often, try another cable |
| **Reconnecting…** at the bottom left | The browser lost the Pi. Prints go on if the Pi is running |

## Uploads and the library

| Message | What to do |
|---|---|
| **Library offline: the library folder is missing or cannot be opened.** | The folder on the Pi is gone, or has the wrong owner. `sudo ls -ld /var/lib/printherd/library` should show `printherd printherd` |
| **Library offline: the library folder is missing or not writable. Upload refused.** | The same check. If the library is in another folder, the service needs a `ReadWritePaths=` line. See [INSTALL.md](INSTALL.md#optional-another-folder-for-the-g-code) |
| **Library offline: the shared folder is not reachable.** | Is the other computer on and awake? See [WINDOWS-SHARE.md](WINDOWS-SHARE.md#if-it-does-not-work) |
| **Not enough disk space on the Pi: an upload must leave some space free for the system. Delete old files from the library, then upload again.** | An upload must leave 256 MiB free |
| **Disk is ...% full: delete old files.** | Shown from 90%. An admin can delete files in the library |
| **The largest G-code file printherd accepts is 500 MB.** | Slice the part in pieces, or with less detail |
| **"<file>" is not a .gcode file. Slice the model in PrusaSlicer and export normal G-code, not binary (.bgcode).** | Export normal G-code. Binary G-code (`.bgcode`) is not accepted. PrusaSlicer has a setting for this in the printer profile |
| My file is now called `<file> (2).gcode` | A file with that name was already there. printherd never replaces a file |
| **No preview: this file could not be read as G-code.** | The file can be damaged. Export it again |
| Log: **the library folder looks like the mount point of a share or another disk, but -library-share is not set** | If the folder should be a share, add `-library-share`. Otherwise files land on the Pi's own disk whenever the share is missing |

If the folders belong to another user, this corrects it:

```
sudo chown -R printherd:printherd /var/lib/printherd
```

You should see nothing.

## PrusaSlicer

PrusaSlicer shows the answer of printherd after `HTTP` and a number.

| Message | What to do |
|---|---|
| **403: Invalid or missing API key. Copy it from the printherd settings page into PrusaSlicer.** | The key was changed, or typed wrongly. An admin downloads the setup file again, or copies the key from **Settings > API key** |
| **404: Unknown printer ... Check the printer name in the PrusaSlicer host URL.** | The address must end with `/printer/<name>`. Upper and lower case count here |
| **409: Library offline ... Upload refused.** | See [Uploads and the library](#uploads-and-the-library) |
| "Mismatched type of print host" | Choose `OctoPrint` as host type, and check the address |
| The printer does not start after "Upload and print" | This is the normal setting of a new install. Start it on the dashboard. The log says why a printer did not start, after `ready to start on the dashboard:` |
| After importing the setup file, the printer has no profile or the wrong one | The file names PrusaSlicer's own profiles, such as `Original Prusa i3 MK3S & MK3S+` or `Original Prusa i3 MK3 0.6 nozzle`. Add your printer model and nozzle in PrusaSlicer's configuration wizard. An older PrusaSlicer may use other names: update it, or edit the physical printer and choose the profile yourself |
| The wrong model or nozzle in the file | Choose them on the setup page, under **Connect PrusaSlicer**, and download the file again |
| After changing the model, nozzle or address, importing the file again changes nothing | PrusaSlicer may skip printers that it already has. Delete the old "Farm" printers there first, then import again |
| After a new API key, importing the setup file again changes nothing | PrusaSlicer may skip printers that it already has. Delete the old "Farm" printers there first, then import again |

## Settings are not kept

**Settings storage missing: changes are kept in memory only and are lost on restart.**

The program cannot write its folder. Check it:

```
sudo ls -la /var/lib/printherd
```

You should see `config.json`. It and the folder itself (the line that ends with a dot) should belong to `printherd printherd`. If not, run the `chown` command [above](#uploads-and-the-library), and restart the service when all printers are idle.

If the log says `moved it to ... config.json.bad and started fresh`, the settings file was damaged. printherd has started with empty settings. Put your backup back, as described in [UPGRADE.md](UPGRADE.md#go-back-to-the-older-version).

## Linked Pis

| Message | What to do |
|---|---|
| **<Pi> offline** | That Pi does not answer. Check its power and network. Its printers go on printing |
| **<Pi>: API key rejected** | Its key was changed. Copy the key from its Settings page, remove the link on the main Pi, and add it again |
| **<Pi> runs an older printherd** | Update that Pi |
| **... runs an older printherd that cannot check that it has the same <file>. Nothing was started.** | Update that Pi. See [UPGRADE.md](UPGRADE.md#linked-pis) |
| **Start refused: the file called <file> in the linked Pi's own library is a different file.** | Each Pi has its own library. Send the file to that printer from PrusaSlicer, or let both Pis use the same share |
| **Two printers are called <name>, here and on <Pi>. Rename one of them, then send again.** | Names must be different on all linked Pis |

## Ask for help

[SUPPORT.md](../SUPPORT.md) says where. Add the version (`printherd -version`), what you did, what you expected and what happened, and the log of that time.

**Read the log before you share it.** Take out the setup code, API keys, and names and addresses that you want to keep private. Never share `config.json` or the PrusaSlicer setup file.
