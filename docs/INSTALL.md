# Install printherd

This page goes from an empty SD card to the first print. You do not need to know Linux. You type a few commands, and after each one you can compare what you see.

**These steps have not been tested as a whole on a real Pi yet.** If something looks different, please [report it](TESTED.md#report-a-result).

Read "Read this first" in the [README](../README.md#read-this-first) before you begin. Stay beside the printer whenever it prints.

The steps below use the installer. If you want to see and type every step yourself, or to build the program from source, go to [Install by hand](#install-by-hand).

## What you need

- A **Raspberry Pi 5 or 4** with its power supply. Other 64-bit models may work. No Pi model has a recorded test yet.
- A **microSD card** with 16 GB or more. Everything on it will be erased.
- One to four printers: **Prusa MK3, MK3S or MK3S+** with the normal Prusa firmware.
- One **USB data cable** for each printer. Many cables can only charge.
- A **computer** on the same network, with a card reader and, for slicing, PrusaSlicer.
- A network cable for the Pi, or your Wi-Fi name and password.

[PARTS.md](PARTS.md) lists the parts with prices, and shows how they connect. Four printers fit on the Pi without a hub. More than four need a USB hub with its own power supply, and that has not been tried.

**Leave the printers unplugged from the Pi** until the [setup page](#4-open-the-setup-page) asks for them. Then the installer has nothing to ask you.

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

## 3. Run the installer

```
curl -fsSL https://github.com/fimarkaj/printherd/releases/latest/download/install.sh | sudo bash
```

This downloads a script and runs it as root, which means with full rights on the Pi. `sudo` may ask for your password.

**If you want to read the script first,** download it, read it, and then run it:

```
curl -fsSLO https://github.com/fimarkaj/printherd/releases/latest/download/install.sh
less install.sh
sudo bash install.sh
```

In `less`, move with the arrow keys and leave with `q`.

The installer checks the Pi, downloads the program, creates a user called `printherd` for it, and starts it. The program also starts by itself after every restart of the Pi. [SECURITY-MODEL.md](SECURITY-MODEL.md#the-installer) lists everything it does as root.

When no printer is plugged in, the end looks like this. The version and the addresses are examples:

```
printherd v0.1.0 is installed and running.

No printer was found on USB. Check:
  - Is the printer switched on?
  - Is it a data cable? Some cables can only charge.
  - Do not use a cable or adapter that blocks the 5 V line. The MK3's
    USB chip is powered from the cable.

Address of the dashboard:
  http://printherd.local
  http://192.0.2.20
The .local address does not work on every Windows computer.

Setup code: XXXX-XXXX
It changes each time printherd starts.

Open the address in a browser. The setup page takes it from there.
```

"No printer was found" is what you want to see here. Write down the address with numbers. It is your `<PI-ADDRESS>`. Keep this window open, because you need the setup code.

### Questions it can ask

On a new Pi with no printer plugged in, it asks nothing. If Prusa printers are already connected, you see:

```
Prusa printers are connected to this computer.
Starting or stopping printherd is expected to reset the printers. That ends a
print, also one from a printer's own SD card.
Is every printer idle? [y/N]
```

Walk to the printers and look. Type `y` only if none of them is printing or paused. Any other answer stops the installer.

When you run it again later, it can also ask because `The running printherd does not say which printers are busy.` Answer it in the same way.

### Reasons it can refuse

The installer stops, and says why, when:

- it was not run with `sudo`, or the system was not started with systemd
- the system is 32-bit, or the computer is of another kind than it has a package for
- a command that it needs is missing
- less than 100 MB of disk space is free
- the older program `printfarm` is running ([UPGRADE.md](UPGRADE.md#from-printfarm-to-printherd))
- another program uses the web port, which is 80 on a new install
- a printer is busy
- the download fails, the checksum is wrong, or the program does not run on this computer
- the installed version is newer than the one you are installing

[TROUBLESHOOTING.md](TROUBLESHOOTING.md#the-installer) has the exact messages and what to do.

## 4. Open the setup page

1. Open `http://<PI-ADDRESS>/` in a browser on your computer.
2. Type the **setup code** that the installer showed. It has eight letters and digits.
3. Choose a password with at least 8 characters, type it twice and press **Set password**. Use a password that you use nowhere else, because the connection is not encrypted.

On a new install you now see the page **Set up your print farm**, with four steps: **Find your printers**, **Name them**, **Connect PrusaSlicer** and **First print**. You can skip any step.

The code changes at every start of the program. To see the newest one, run this on the Pi:

```
journalctl -u printherd -o cat | grep setup_code | tail -n 1
```

To come back to the setup page later, press **Finish setting up** at the top of the dashboard, or **Open the setup page** at the bottom of **Settings**.

**If you lose the password,** see [SECURITY-MODEL.md](SECURITY-MODEL.md#if-you-lost-the-admin-password).

Ask your router to always give the Pi the same address ("DHCP reservation"). Otherwise PrusaSlicer may lose the Pi one day.

## 5. Find and name your printers

### Find them

1. Make sure that the printer is **not printing**, also not from its SD card. printherd opens the USB port when you plug it in, and that is expected to reset the printer.
2. Switch the printer on, and connect it to the Pi with its USB cable.

Within a few seconds it appears under **Find your printers**, with a name like `unnamed-CZPX00`. After a while it says **Connected and free**. Do the same with the next printer, then press **Continue**.

If a printer does not appear, check that it is switched on and try another cable. Do not use a cable or adapter that blocks the 5 V line. See [TROUBLESHOOTING.md](TROUBLESHOOTING.md#a-printer-does-not-appear-or-has-an-error).

### Name them

1. Under **Name them**, press **Name the printers**.
2. One printer shows "Name me" on its screen, and beeps while it is idle.
3. Walk to it, type its name and press **Save and next**. A name has 1 to 24 letters, digits, `-` or `_`. Spaces are not allowed. A number that you also put on the printer works well.

After the last one you see "That was the last printer". Press **Back to setup**.

You can change a name later. The old one keeps working in PrusaSlicer.

## 6. Set up PrusaSlicer

**This step has not been tested with a real PrusaSlicer yet.**

In PrusaSlicer, first add your printer model and nozzle size in its configuration wizard, if they are not there yet. The setup file refers to PrusaSlicer's own printer profiles by name.

Then, on the setup page, under **Connect PrusaSlicer**:

1. Choose the **Model** (`MK3` or `MK3S or MK3S+`) and the **Nozzle** (0.25, 0.4, 0.6 or 0.8 mm). With more than one printer, untick **Same model and nozzle for all printers** if they differ.
2. Look at the line **The file will use the address**. PrusaSlicer will connect to exactly that address. A name that ends in `.local` does not work on every Windows computer. To use numbers, click the address with numbers on the page, log in again, and go on there.
3. Press **Download setup file**. You get the file `printherd-bundle.ini`.
4. In PrusaSlicer, choose **File > Import > Import Config Bundle** and choose this file.
5. In the list of printers, choose **Farm** and the name of your printer. Check that its printer profile is right.
6. Delete the file.

**The file contains the API key.** Whoever has it can control your printers. Do not send it to anyone.

You can also get the file later in **Settings**, with **Download setup**. It uses the model and nozzle that you saved here. A printer without a saved choice counts as an MK3S or MK3S+ with a 0.4 mm nozzle.

![The Settings page with the PrusaSlicer setup and the two settings under "Who can print, and how"](images/settings.png)

**To do it by hand instead,** add a physical printer in PrusaSlicer:

- Host type: `OctoPrint`
- Hostname, IP or URL: `http://<PI-ADDRESS>/printer/<name of the printer>`
- API key: from **Settings > API key** in printherd

Then press **Test**. PrusaSlicer should say that the connection works.

**What "Upload and print" does.** On a new install it does *not* start the printer. It stores the file, and the card says "Ready" with the file name. Click the card, and the bed-clear question opens for this file. An admin can change this in **Settings > Who can print, and how**. Leave it off unless you have read what it means: with it on, a print can start onto a part that is still on the bed.

## 7. First print

The setup page has a short checklist for this under **First print**. When you are done there, press **Finish**. That also removes the reminder on the dashboard.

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

**Updating** is the same command as installing. See [UPGRADE.md](UPGRADE.md#from-one-printherd-version-to-the-next).

**Limits for files:**

- One file can have at most 500 MB.
- An upload must leave 256 MiB free on the Pi's disk. Otherwise it is refused, so the system keeps some space.
- Each print runs from a copy in the Pi's memory, in `/run/printherd`. The copy stays for one hour after the print. `df -h /run` shows how much fits there. A Pi with little memory cannot print very large files.

**More than one printer:** connect it, and it appears by itself. Name it on the setup page or in **Settings**, and test each one before you add the next. Then download the PrusaSlicer setup file again.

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

**Optional: keep the log in memory.** The installer does not do this. To do it, follow the note with the same name under [Install the program and the service](#install-the-program-and-the-service). It needs a file from the release package.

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

## Install by hand

This way does the same as the installer, one step at a time. Use it if you want to see each step, or if you want to build the program yourself. Do steps [1](#1-write-the-sd-card) and [2](#2-connect-to-the-pi) above first.

What the installer does, and you now do yourself:

| The installer | By hand |
|---|---|
| Checks that the system has 64 bits, that the web port is free and that the old `printfarm` is not running | [Check the Pi](#check-the-pi) |
| Downloads the package of its version and checks its SHA-256 | [Get the program](#get-the-program) |
| Creates the user `printherd` and adds it to the group `dialout` | [Create a user for the program](#create-a-user-for-the-program) |
| Installs the program, the service file and the udev rule, and enables the service | [Install the program and the service](#install-the-program-and-the-service) and [Start it](#start-it) |
| Checks that no printer is busy before it starts or restarts the service | **You look at the printers and the dashboard** |
| Checks that the web page answers, and puts the old version back if an update does not start | You look at the log |

### Check the Pi

```
dpkg --print-architecture
```

You should see `arm64`. If you see `armhf`, write the SD card again with the 64-bit version.

```
sudo ss -ltnp 'sport = :80'
systemctl is-active printfarm
```

The first command should show only a line of column names, and no program. The second should say `inactive`. If it says `active`, follow [UPGRADE.md](UPGRADE.md#from-printfarm-to-printherd) instead.

### Get the program

Do **one** of these two.

#### Download a release

Replace `v0.1.0` in all five lines with the version that you want. The [releases page](https://github.com/fimarkaj/printherd/releases) lists them.

```
curl -fLO https://github.com/fimarkaj/printherd/releases/download/v0.1.0/printherd_v0.1.0_linux_arm64.tar.gz
curl -fLO https://github.com/fimarkaj/printherd/releases/download/v0.1.0/SHA256SUMS
sha256sum -c --ignore-missing SHA256SUMS
tar -xzf printherd_v0.1.0_linux_arm64.tar.gz
cd printherd_v0.1.0_linux_arm64
```

The third command should say `printherd_v0.1.0_linux_arm64.tar.gz: OK`. If it does not, delete the file and download it again.

The folder holds the program `printherd` and the folder `deploy`. Put the program where the next steps expect it:

```
mkdir -p dist && cp printherd dist/
./dist/printherd -version
```

You should see `printherd v0.1.0`. Stay in this folder for the next steps.

#### Build it yourself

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

You should see `printherd` and a version, such as `printherd v0.1.0`. Stay in the folder `~/printherd` for the next steps.

### Create a user for the program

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

### Install the program and the service

Stay in the folder from [Get the program](#get-the-program).

```
sudo install -m 0755 -o root -g root dist/printherd /usr/local/bin/printherd
sudo install -m 0644 -o root -g root deploy/printherd.service /etc/systemd/system/printherd.service
sudo install -D -m 0644 -o root -g root deploy/70-printherd.rules /etc/udev/rules.d/70-printherd.rules
sudo udevadm control --reload-rules
/usr/local/bin/printherd -version
```

You should see the same version as before. The second file tells the Pi to start printherd by itself after every start. The third file is a udev rule. It tells ModemManager, a program for modems that some Linux systems have, to leave Prusa printers alone. Do this before you plug in a printer.

**Optional: keep the log in memory.** This writes less to the SD card. The price is that the log is gone after every restart of the Pi, and this counts for all programs on it.

```
sudo install -D -m 0644 -o root -g root deploy/journald-printherd.conf /etc/systemd/journald.conf.d/printherd.conf
sudo systemctl restart systemd-journald
```

You should see nothing.

### Start it

Leave the printers unplugged.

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
```

If something is missing, look at [TROUBLESHOOTING.md](TROUBLESHOOTING.md).

Find the Pi's address:

```
hostname -I
```

You should see one or more addresses. The first one, such as `192.0.2.20`, is your `<PI-ADDRESS>`.

Now go on at [Open the setup page](#4-open-the-setup-page). The setup code is at the end of the log line with `setup_code=`.

When you plug in a printer, you can check that the Pi sees it:

```
ls -l /dev/serial/by-id/
```

You should see a line that has `Prusa` in it. `No such file or directory` means that the Pi sees no printer. Try another cable first.

## Next

- [Fix a problem](TROUBLESHOOTING.md)
- [Update to a newer version](UPGRADE.md#from-one-printherd-version-to-the-next)
- [Remove it](UNINSTALL.md)
- [Who can do what, and what is not protected](SECURITY-MODEL.md)
