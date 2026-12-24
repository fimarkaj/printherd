# Install printherd

This page goes from an empty SD card to the first print, with one printer. Plan about an hour. You do not need to know Linux. You type commands, and after each one you can compare what you see.

**These steps have not been tested as a whole on a real Pi yet.** If something looks different, please [report it](TESTED.md#report-a-result).

Read "Read this first" in the [README](../README.md#read-this-first) before you begin. Stay beside the printer whenever it prints.

## What you need

- A **Raspberry Pi 5 or 4** with its power supply. Other 64-bit models may work. No Pi model has a recorded test yet.
- A **microSD card** with 16 GB or more. Everything on it will be erased.
- A **Prusa MK3, MK3S or MK3S+** with the normal Prusa firmware.
- A **USB cable** from the printer to the Pi. It must be a data cable, not a charging cable.
- A **computer** on the same network, with a card reader.
- A network cable for the Pi, or your Wi-Fi name and password.

Two names are used on this page. Replace them with your own:

- `<PI-ADDRESS>`: the address of your Pi, such as `192.0.2.20` or `printherd.local`
- `<USER>`: the user name you choose for the Pi in step 1

Write them without the `<` and `>`. Type everything else exactly as it is here, and press Enter. Nothing is shown while you type a password. That is normal.

## 1. Write the SD card

1. Install **Raspberry Pi Imager** from [raspberrypi.com/software](https://www.raspberrypi.com/software/) on your computer, and start it.
2. **Device:** choose your Pi model.
3. **OS:** choose **Raspberry Pi OS (other)**, then **Raspberry Pi OS Lite (64-bit)**. Lite has no desktop, and printherd does not need one. It must be the 64-bit version.
4. **Storage:** choose your SD card. Check twice that it is the right one.
5. **Customisation:**
   - Hostname: `printherd`
   - User name and password: your own choice. Write them down.
   - Wi-Fi: your network name and password. Skip this if you use a network cable.
   - Remote access: switch **SSH** on, with password login.
6. Write the card. The Imager says when it is finished.
7. Put the card into the Pi and connect the power. The first start takes a few minutes.

The words in the Imager can differ a little between versions.

## 2. Connect to the Pi

Open a terminal on your computer. On Windows, open the Start menu and type `PowerShell`.

```
ssh <USER>@printherd.local
```

You should see a question that ends in `(yes/no/[fingerprint])?`. Type `yes`, then your password. After that the line begins with:

```
<USER>@printherd:~ $
```

**If the name is not found,** wait two more minutes and try again. If it still fails, look for the Pi in your router's list of devices and use its address: `ssh <USER>@<PI-ADDRESS>`.

Now bring the Pi up to date:

```
sudo apt update && sudo apt full-upgrade -y
```

You should see a long list, and at the end the `$` line again without a line that starts with `E:`. This can take several minutes.

Check that the system has 64 bits:

```
dpkg --print-architecture
```

You should see `arm64`. If you see `armhf`, go back to step 1 and choose the 64-bit version.

Find the Pi's address:

```
hostname -I
```

You should see one or more addresses. The first one, such as `192.0.2.20`, is your `<PI-ADDRESS>`. Ask your router to always give the Pi the same address ("DHCP reservation"). Otherwise PrusaSlicer may lose the Pi one day.

## 3. Get the program

There is no release to download yet. You build the program on the Pi.

### Build it yourself

Install Git:

```
sudo apt install -y git
```

You should see `Setting up git`, or `git is already the newest version`.

Install Go, the language printherd is written in. The version in the package list of Raspberry Pi OS can be too old, so take it from the Go project. You need 1.27.0 or newer. [go.dev/dl](https://go.dev/dl/) shows the newest one.

```
curl -fLO https://go.dev/dl/go1.27.5.linux-arm64.tar.gz
sha256sum go1.27.5.linux-arm64.tar.gz
```

You should see a long number and the file name. Compare the number with the one on [go.dev/dl](https://go.dev/dl/) for the same file. If they differ, delete the file and download it again.

```
sudo rm -rf /usr/local/go
sudo tar -C /usr/local -xzf go1.27.5.linux-arm64.tar.gz
/usr/local/go/bin/go version
```

You should see `go version go1.27.5 linux/arm64`. The first line removes an older Go from that folder, if there is one.

Get printherd and build it:

```
cd ~
git clone https://github.com/fimarkaj/printherd.git
cd printherd
/usr/local/go/bin/go build -trimpath -ldflags "-s -w -X main.version=$(git describe --tags --always --dirty)" -o dist/printherd ./cmd/printherd
```

The last command takes a few minutes the first time. It may show lines that start with `go: downloading`. No other message means that it worked. Check it:

```
./dist/printherd -version
```

You should see `printherd` and a version, such as `printherd d03ef88`.

### Once there are releases

Then you will not need Go. You will download two files from the [releases page](https://github.com/fimarkaj/printherd/releases): `printherd_<version>_linux_arm64.tar.gz` and `SHA256SUMS`. `sha256sum -c --ignore-missing SHA256SUMS` should then say `OK`. Unpack the first file with `tar -xzf`. The folder holds the program and the folder `deploy`. In step 5, work in that folder, and write `printherd` instead of `dist/printherd`.

## 4. Create a user for the program

printherd runs as its own user, called `printherd`. It is not your login, and nobody can log in with it.

```
sudo useradd --system --no-create-home --shell /usr/sbin/nologin --user-group printherd
```

You should see nothing. If it says that the user already exists, that is fine too.

The group `dialout` may use USB ports. Add the user to it, and check:

```
sudo usermod -aG dialout printherd
id printherd
```

You should see a line like this. The numbers can be different, but `dialout` must be there:

```
uid=999(printherd) gid=996(printherd) groups=996(printherd),20(dialout)
```

## 5. Install the program and the service

Stay in the folder `~/printherd` for these commands.

```
sudo install -m 0755 -o root -g root dist/printherd /usr/local/bin/printherd
sudo install -m 0644 -o root -g root deploy/printherd.service /etc/systemd/system/printherd.service
/usr/local/bin/printherd -version
```

You should see the same version as before. The second file tells the Pi to start printherd by itself after every start.

**Optional: keep the log in memory.** This writes less to the SD card. The price is that the log is gone after every restart of the Pi, and this counts for all programs on it.

```
sudo install -D -m 0644 -o root -g root deploy/journald-printherd.conf /etc/systemd/journald.conf.d/printherd.conf
sudo systemctl restart systemd-journald
```

You should see nothing.

## 6. Connect the printer

1. Make sure that the printer is **not printing**. printherd opens the USB port, and that is expected to reset the printer.
2. Switch the printer on, and connect it to the Pi with the USB cable.
3. Check that the Pi sees it:

```
ls -l /dev/serial/by-id/
```

You should see a line that has `Prusa` in it and ends like this:

```
... -> ../../ttyACM0
```

`No such file or directory` means that the Pi sees no printer. Try another cable first. Many cables can only charge.

## 7. Start it for the first time

```
sudo systemctl daemon-reload
sudo systemctl enable --now printherd
```

You should see a line that begins with `Created symlink`. Then:

```
systemctl status printherd --no-pager
```

You should see `Active: active (running)`. Now read the log:

```
journalctl -u printherd -n 30 --no-pager -o cat
```

You should see lines like these, each with a time in front:

```
level=INFO msg="printherd starting" version=...
level=INFO msg="library is a local folder" dir=/var/lib/printherd/library
level=INFO msg="dashboard listening" addr=[::]:80
level=WARN msg="no admin password yet: open the dashboard and type this setup code ..." setup_code=XXXX-XXXX
level=INFO msg="usb printer found" key=CZPX0000X000XK00001 dev=/dev/serial/by-id/...
```

If something is missing, look at [TROUBLESHOOTING.md](TROUBLESHOOTING.md).

## 8. Set the admin password

1. Find the **setup code** in the log, at the end of the line with `setup_code=`. It has eight letters and digits. This command shows only that line:

   ```
   journalctl -u printherd --no-pager -o cat | grep setup_code | tail -n 1
   ```

   The code changes at every start of the program. The command shows the newest one.
2. Open `http://<PI-ADDRESS>/` in a browser on your computer.
3. Type the setup code. Choose a password with at least 8 characters, and type it twice. Use one that you use nowhere else, because the connection is not encrypted.

You should see the dashboard, with one card for your printer. After a few seconds the card says **Free**.

**If you lose the password,** see [SECURITY-MODEL.md](SECURITY-MODEL.md#if-you-lost-the-admin-password).

## 9. Name the printer

The card shows a name like `unnamed-CZPX00`. Give it a short name, such as the number on its sign.

1. Open **Settings**, then press **Name the printers**.
2. The printer shows "Name me" on its screen, and beeps.
3. Type the name and press **Save and next**. A name has 1 to 24 letters, digits, `-` or `_`. Spaces are not allowed.

You should see "That was the last printer". The dashboard shows the new name.

You can change a name later. The old one keeps working in PrusaSlicer.

## 10. Set up PrusaSlicer

**This step has not been tested with a real PrusaSlicer yet.** Use the same address in the browser that PrusaSlicer will use later, because printherd writes that address into the file.

![The Settings page with the PrusaSlicer setup and the two settings under "Who can print, and how"](images/settings.png)

1. On the computer with PrusaSlicer, open `http://<PI-ADDRESS>/` and log in as admin.
2. Open **Settings** and press **Download setup**. You get the file `printherd-bundle.ini`.
3. In PrusaSlicer, choose **File > Import > Import Config Bundle** and choose this file.
4. In the list of printers you should see **Farm** and the name of your printer. Choose it.
5. **Check the printer profile.** The file uses the profile `Original Prusa i3 MK3S`. Newer versions of PrusaSlicer call it `Original Prusa i3 MK3S & MK3S+`, and the MK3 has a profile of its own. If PrusaSlicer does not find the profile, or it is not the right one for your printer or nozzle, edit the physical printer and choose the right one.

**The file contains the API key.** Whoever has it can control your printers. Delete it after the import, and do not send it to anyone.

**To do it by hand instead,** add a physical printer in PrusaSlicer:

- Host type: `OctoPrint`
- Hostname, IP or URL: `http://<PI-ADDRESS>/printer/<name of the printer>`
- API key: from **Settings > API key** in printherd

Then press **Test**. PrusaSlicer should say that the connection works.

**What "Upload and print" does.** On a new install it does *not* start the printer. It stores the file, and the card says "Ready" with the file name. Click the card, and the bed-clear question opens for this file. An admin can change this in **Settings > Who can print, and how**. Leave it off unless you have read what it means: with it on, a print can start onto a part that is still on the bed.

## 11. First print

Choose something small, such as a 10-minute part. **Stay beside the printer for the whole print.** Keep one hand free for its power switch.

1. Load filament at the printer, and clean the bed.
2. Slice the part in PrusaSlicer with the right printer profile.
3. Send the file. Either press the button that sends it to the printer in PrusaSlicer and choose **Upload**, or export the G-code and drop it on the **Upload** page:

   ![The Upload page with a field to drop G-code files on, and the free space below it](images/upload.png)

4. On the dashboard, click the card of your printer. Choose the file and press **Next**.
5. printherd asks: **"Is the bed clear on: ...?"** Walk to the printer and look. Only then press **Yes, start**. With **No, not yet** nothing happens.

   ![The bed-clear question with the buttons "No, not yet" and "Yes, start"](images/start-dialog.png)

6. The card says **Printing**. The printer heats up, and then it starts to move.

   ![The panel of a printing printer: a 3D view with the printed part in solid colour, progress, time left, temperatures, and buttons for speed, pause and cancel](images/printer-panel.png)

7. Try **Pause** and **Resume** once. The printer can take a while to react.

At the end the card says **Finished**. Let the bed cool down and take the part off. Then open the card and press **Part removed**.

**To stop in an emergency, use the printer's power switch.** Cancel on the dashboard can take minutes while the printer heats up.

Do more tests before you trust it with long prints. [HARDWARE-TEST.md](HARDWARE-TEST.md) has a list.

## Good to know

**Restart only when all printers are idle.** Stopping or restarting the service, or the Pi, ends every running print. printherd then tries to turn the heaters off, but this does not work during a heat-up, for example. Check every printer that was printing.

**Limits for files:**

- One file can have at most 500 MB.
- An upload must leave 256 MiB free on the Pi's disk. Otherwise it is refused, so the system keeps some space.
- Each print runs from a copy in the Pi's memory, in `/run/printherd`. The copy stays for one hour after the print. `df -h /run` shows how much fits there. A Pi with little memory cannot print very large files.

**More than one printer:** connect it, and it appears by itself. Test each one before you add the next.

**Where things are:**

| What | Where |
|---|---|
| The program | `/usr/local/bin/printherd` |
| The service | `/etc/systemd/system/printherd.service` |
| Settings and API key | `/var/lib/printherd/config.json` |
| Print history | `/var/lib/printherd/history.jsonl` |
| G-code files | `/var/lib/printherd/library` |
| Copies for running prints | `/run/printherd` (in memory) |

**Make a backup** of the settings after you have named the printers:

```
sudo install -m 0600 -o root -g root /var/lib/printherd/config.json /root/printherd-config-backup.json
sudo ls -l /root/printherd-config-backup.json
```

You should see a line that begins with `-rw------- 1 root root`. The file contains the API key, so keep it private.

## Optional: another folder for the G-code

The service may write only to its own folders. If the library is somewhere else, such as on a second disk, the service needs an extra line, `ReadWritePaths=`. Without it every upload is refused.

This example uses `/srv/gcode`. The folder must not be under `/home`, because the service cannot see that. For a share on another computer, use [WINDOWS-SHARE.md](WINDOWS-SHARE.md) instead.

All printers must be idle. Create the folder first, because the service does not start if it is missing:

```
sudo install -d -m 0750 -o printherd -g printherd /srv/gcode
sudo systemctl edit printherd
```

An editor opens. Type these lines in the free space at the top, where the editor tells you to:

```
[Service]
ExecStart=
ExecStart=/usr/local/bin/printherd -settings-dir /var/lib/printherd -library-dir /srv/gcode -staging-dir /run/printherd -listen :80
ReadWritePaths=/srv/gcode
```

The empty `ExecStart=` is needed. It removes the old command. Save with Ctrl+O and Enter, and close with Ctrl+X. Then:

```
sudo systemctl restart printherd
journalctl -u printherd -n 20 --no-pager -o cat | grep library
```

You should see `library is a local folder` with `dir=/srv/gcode`.

If the folder is on a disk that is not always connected, add `-library-share` to the command as well. printherd then checks that the disk is mounted, and never writes into the empty folder under it. In that case `-library-dir` must be the place where the disk is mounted, not a folder below it.

Files that were in the old library stay there. Copy them if you need them:

```
sudo sh -c 'cp -n /var/lib/printherd/library/*.gcode /srv/gcode/'
sudo chown -R printherd:printherd /srv/gcode
```

`cp` may warn that `-n` is non-portable. You can ignore that.

## Next

- [Fix a problem](TROUBLESHOOTING.md)
- [Upgrade to a newer version](UPGRADE.md#from-one-printherd-version-to-the-next)
- [Who can do what, and what is not protected](SECURITY-MODEL.md)
