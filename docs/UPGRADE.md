# Upgrade printherd

**Upgrade only when all printers are idle.** An upgrade restarts the program. That ends every running print, also one from a printer's own SD card, and the heaters can stay on. Look at the dashboard first: no card may say Printing, Pausing, Paused, Needs attention or Printing from SD.

Which part do you need?

- You run **printherd** and want a newer version: [From one printherd version to the next](#from-one-printherd-version-to-the-next)
- You run the earlier program called **printfarm**: [From printfarm to printherd](#from-printfarm-to-printherd)

If you use linked Pis, read [Linked Pis](#linked-pis) first.

**These steps have not been tested as a whole on a real Pi.** What was tried: settings and history written by the old program were opened with the new one, on a computer with simulated printers. The password, the API key, the linked Pis and the history were still there, and the old program still worked with its own files afterwards.

## From one printherd version to the next

Updating is the same command as installing. Read the [changelog](../CHANGELOG.md) for the new version first.

1. **Check that all printers are idle.**
2. **Make a backup** of the settings and the history. The installer does not do this.

   ```
   sudo install -d -m 0700 /root/printherd-backup
   sudo sh -c 'cp -p /var/lib/printherd/config.json /var/lib/printherd/history.jsonl /root/printherd-backup/'
   sudo ls -l /root/printherd-backup
   ```

   `history.jsonl` is missing if nothing was ever printed. The `cp` command then says so. That is fine. The backup contains the API key, so keep it private.

3. **Run the installer:**

   ```
   curl -fsSL https://github.com/fimarkaj/printherd/releases/latest/download/install.sh | sudo bash
   ```

   To read the script first, see [INSTALL.md](INSTALL.md#3-run-the-installer). Near the end you should see `is installed and running`, with the new version.

4. **Check:** log in, and look at the printers, the library and the history. The version is at the bottom of the **Settings** page.

**The installer restarts printherd every time you run it,** also when you already have the newest version.

### What the installer checks

- **A busy printer.** The running printherd keeps a list of the printers whose print a restart would end. If the list is not empty, you see `These printers are busy. A restart of printherd would end their prints:` with their names, and `printherd was not stopped or restarted. No option changes this.` Wait until the prints are done. It looks once at the start, and again directly before the restart.
- **The list covers only printers on this Pi,** and only what printherd has seen. Linked Pis have their own lists. Look at the printers yourself too.
- **No list.** A build from source that is older than v0.1.0 does not write one. The installer then asks `Is every printer idle?`. Look before you answer.
- **A newer version is installed.** The installer does not replace it with an older one. A build that you made yourself from newer source counts as newer.

If you installed by hand before, the installer takes over. Your settings and files stay. A version that it cannot compare, such as `d03ef88`, is replaced, and it says so.

**Your changes to the service:** the installer replaces the file `/etc/systemd/system/printherd.service`. Changes made with `sudo systemctl edit printherd`, and `share.conf`, are in other files and stay.

### If the new version does not start

The installer waits up to 30 seconds for the new version to run and to answer. If it does not, it shows the last lines of the log, puts the old program, service file and udev rule back, and starts the old version. You see `The update failed. The old version is back and running.`

If you see `The old files are back, but printherd does not answer.`, look at the log: `journalctl -u printherd -n 50 --no-pager -o cat`. See [TROUBLESHOOTING.md](TROUBLESHOOTING.md#the-installer).

### Install one particular version

Each release has its own `install.sh`, which installs only that version. Replace `v0.1.0` with the version that you want:

```
curl -fsSL https://github.com/fimarkaj/printherd/releases/download/v0.1.0/install.sh | sudo bash
```

### Go back to the older version

The installer does not install an older version over a newer one. Remove the program first, which keeps your settings and G-code, and then install the older version. All printers must be idle. Replace `v0.1.0` with the version that you want:

```
curl -fsSL https://github.com/fimarkaj/printherd/releases/latest/download/install.sh | sudo bash -s -- --uninstall
curl -fsSL https://github.com/fimarkaj/printherd/releases/download/v0.1.0/install.sh | sudo bash
```

Or, without downloading anything: an update keeps a copy of the program that it replaced. To run that one again, with all printers idle:

```
sudo systemctl stop printherd
sudo install -m 0755 -o root -g root /usr/local/lib/printherd/previous/printherd /usr/local/bin/printherd
sudo systemctl start printherd
```

An older version may drop settings that it does not know, when it saves its settings. To bring back the settings from your backup:

```
sudo systemctl stop printherd
sudo install -m 0600 -o printherd -g printherd /root/printherd-backup/config.json /var/lib/printherd/config.json
sudo systemctl start printherd
```

Names and passwords changed after the backup are lost.

### Update by hand

If you [installed by hand](INSTALL.md#install-by-hand) and want to stay that way, do steps 1 and 2 above. Then:

1. Get the new version, as in [Get the program](INSTALL.md#get-the-program). If you build it yourself, do this while no printer is busy, because building needs much of the Pi's power:

   ```
   cd ~/printherd
   git pull
   /usr/local/go/bin/go build -trimpath -ldflags "-s -w -X main.version=$(git describe --tags --always --dirty)" -o dist/printherd ./cmd/printherd
   ```

2. **Check that all printers are idle.** Then, in the folder with the new version:

   ```
   sudo systemctl stop printherd
   sudo cp -p /usr/local/bin/printherd /etc/systemd/system/printherd.service /root/printherd-backup/
   sudo install -m 0755 -o root -g root dist/printherd /usr/local/bin/printherd
   sudo install -m 0644 -o root -g root deploy/printherd.service /etc/systemd/system/printherd.service
   sudo install -D -m 0644 -o root -g root deploy/70-printherd.rules /etc/udev/rules.d/70-printherd.rules
   sudo udevadm control --reload-rules
   sudo systemctl daemon-reload
   sudo systemctl start printherd
   journalctl -u printherd -n 30 --no-pager -o cat
   ```

   You should see `printherd starting` with the new version, and `dashboard listening`. To go back, install the two files from `/root/printherd-backup` again.

The installer does not install a new `share.conf`. If you use a network share and the changelog says that the file changed, install it again, as in [WINDOWS-SHARE.md](WINDOWS-SHARE.md#4-on-the-pi-tell-printherd).

## From printfarm to printherd

printherd is the same program under a new name. Before it became public it was called `printfarm`. The new one has its own user, folders and service. The old files are only read, never changed, so you can go back.

### What stays and what changes

| | |
|---|---|
| Printer names and old names | Stay |
| Admin password | Stays |
| API key and linked Pis | Stay |
| Print history | Stays |
| PrusaSlicer on every computer | Goes on working, if the Pi keeps its address and port |
| G-code files | Stay on the share. Files in a folder on the Pi are copied |
| Logins | Everyone must log in once more, because the login cookie has a new name |
| "Ready to start" marks | Are lost, as with every restart. The files stay |

| | printfarm | printherd |
|---|---|---|
| Program | `/usr/local/bin/printfarm` | `/usr/local/bin/printherd` |
| Service | `printfarm.service` | `printherd.service` |
| User | `printfarm` | `printherd` |
| Settings and history | `/var/lib/printfarm` | `/var/lib/printherd` |
| G-code, unless you set a flag | `/mnt/printfarm-library` | `/var/lib/printherd/library` |
| Copies in memory | `/run/printfarm` | `/run/printherd` |

What behaves differently:

- **The library is a normal folder on the Pi by default.** If yours is on a mounted share, printherd needs the new flag `-library-share`. Step 5 does this.
- **The flag `-allow-unmounted-library` does not exist any more.** With it, the program does not start. You do not need it: a normal folder is now the default.
- **There are two new settings,** "Allow PrusaSlicer to start prints directly" and "Allow guests without a password". Both are **on** after this upgrade, because the old program always worked that way. New installs have them off. Decide in step 8 if you want them.
- **Only an admin can download the PrusaSlicer setup file now,** because it contains the API key.
- **An upload must leave 256 MiB free** on the Pi's disk, and one file can have at most 500 MB.

### 1. Look at the old setup

```
systemctl cat printfarm
```

Find the line that begins with `ExecStart=`, and write down these three values:

- after `-settings-dir`: usually `/var/lib/printfarm`
- after `-library-dir`: usually `/mnt/printfarm-library`
- after `-listen`: usually `:80`

The commands below use the usual values. Replace them if yours are different.

Is the library on a share?

```
findmnt /mnt/printfarm-library
```

If you see a line with `cifs`, it is on a share. If you see nothing, it is a normal folder on the Pi.

### 2. Get the new program

Do [Get the program](INSTALL.md#get-the-program) and [Create a user for the program](INSTALL.md#create-a-user-for-the-program) in INSTALL.md. Do **not** start printherd yet. The old service goes on running until step 3.

**Do not use the installer yet.** While `printfarm` runs, it stops with `The older program "printfarm" is running. Both would open the same printers.` and changes nothing. Do not run it after you have stopped `printfarm` either: before steps 4 and 5 are done, it would start printherd without your settings, or without your files. Updates after this page can use the installer.

Then stay in the folder with the new program for all commands on this page.

### 3. Stop the old service and make a backup

**Check once more that all printers are idle.** Then:

```
sudo systemctl disable --now printfarm
systemctl is-active printfarm
```

You should see `inactive`. The two services must never run at the same time. Both would open the same printers.

```
sudo tar -C /var/lib -czpf /root/printfarm-backup.tar.gz printfarm
sudo tar -tzf /root/printfarm-backup.tar.gz
sudo cp -p /etc/fstab /etc/fstab.before-printherd
```

You should see `printfarm/config.json` in the list, and usually `printfarm/history.jsonl`. **The backup contains the API key.** Only root can read the folder `/root`. If you copy it somewhere else, keep it private.

### 4. Copy the settings and the history

Do this before the first start of printherd. Without a `config.json` it starts as a new install, with a new API key.

```
sudo install -d -m 0750 -o printherd -g printherd /var/lib/printherd
sudo install -m 0600 -o printherd -g printherd /var/lib/printfarm/config.json /var/lib/printherd/config.json
sudo install -m 0600 -o printherd -g printherd /var/lib/printfarm/history.jsonl /var/lib/printherd/history.jsonl
sudo ls -l /var/lib/printherd
```

You should see both files, and `printherd printherd` in both lines. If the old farm never recorded a print, there is no `history.jsonl`, and the third command says so. That is fine.

### 5. Bring the library along

Do **one** of these two.

**A. The library is on a share.** Three things in the mount must change: the folder, the user and the group. The password file can stay as it is. First disconnect the old mount:

```
sudo systemctl stop "$(systemd-escape -p --suffix=automount /mnt/printfarm-library)"
sudo umount /mnt/printfarm-library
findmnt /mnt/printfarm-library
```

The first or second command may say that the unit is not loaded, or that the folder is not mounted. That is fine if the last command shows nothing.

```
sudo install -d -m 0755 -o root -g root /mnt/printherd-library
sudo nano /etc/fstab
```

In the line with `/mnt/printfarm-library`, change:

- `/mnt/printfarm-library` to `/mnt/printherd-library`
- `uid=printfarm` to `uid=printherd`
- `gid=printfarm` to `gid=printherd`

Leave the rest of the line as it is. Without the new user, printherd could not read the files. Save, then:

```
sudo systemctl daemon-reload
sudo systemctl restart remote-fs.target
sudo ls /mnt/printherd-library
sudo -u printherd touch /mnt/printherd-library/test.txt
sudo -u printherd rm /mnt/printherd-library/test.txt
```

You should see your G-code files, and no error.

**B. The library is a folder on the Pi.** Copy the files. Replace `/path/to/old/library` with the folder from step 1. `df -h /var/lib` shows if there is enough space.

```
sudo install -d -m 0750 -o printherd -g printherd /var/lib/printherd/library
sudo cp -rn /path/to/old/library/. /var/lib/printherd/library/
sudo chown -R printherd:printherd /var/lib/printherd/library
sudo ls /var/lib/printherd/library
```

You should see your G-code files. `cp` may warn that `-n` is non-portable. You can ignore that.

### 6. Install the new program and service

```
sudo install -m 0755 -o root -g root dist/printherd /usr/local/bin/printherd
sudo install -m 0644 -o root -g root deploy/printherd.service /etc/systemd/system/printherd.service
sudo install -D -m 0644 -o root -g root deploy/70-printherd.rules /etc/udev/rules.d/70-printherd.rules
sudo udevadm control --reload-rules
```

**Only if the library is on a share** (A in step 5), install this too. It adds `-library-share`:

```
sudo install -D -m 0644 -o root -g root deploy/printherd-share.conf /etc/systemd/system/printherd.service.d/share.conf
```

If your old service had other flags, such as another `-listen` address, add them now. With a share, add them to the long `ExecStart=` line in `share.conf`: `sudo nano /etc/systemd/system/printherd.service.d/share.conf`. That file wins over `systemctl edit`. Without a share, use `sudo systemctl edit printherd`, as INSTALL.md [shows](INSTALL.md#optional-another-folder-for-the-g-code). Do not copy `-allow-unmounted-library`.

If you use the optional log setting, replace the old file:

```
sudo rm -f /etc/systemd/journald.conf.d/printfarm.conf
sudo install -D -m 0644 -o root -g root deploy/journald-printherd.conf /etc/systemd/journald.conf.d/printherd.conf
sudo systemctl restart systemd-journald
```

### 7. Start it

```
sudo systemctl daemon-reload
sudo systemctl enable --now printherd
journalctl -u printherd -n 40 --no-pager -o cat
```

You should see:

- `printherd starting`, with the version
- `library is a network share` or `library is a local folder`, whichever fits
- once, at this first start: `these new settings are on, because this version was installed over one that always worked that way`
- `usb printer found` for every printer that is connected

You should **not** see `setup_code`. If you do, the settings were not copied. Stop the service, do step 4 again, and start it again.

### 8. Check

1. Open the same address as before. Log in with **the same password**.
2. The printers have their names, and after a while they say **Free**.
3. **Library** and **History** show the old entries.
4. In PrusaSlicer, **upload** a small file to one printer, without printing. It should appear in the library. You do not need a new setup file.
5. In **Settings > Who can print, and how**, look at the two settings, and switch off what you do not want. With "Allow PrusaSlicer to start prints directly" on, nobody is asked if the bed is clear.
6. Print something small, and stay beside the printer.

Keep the old files until several prints have gone well.

### Go back to printfarm

All printers must be idle.

```
sudo systemctl disable --now printherd
```

If you changed the share in step 5, connect the old one again:

```
sudo systemctl stop "$(systemd-escape -p --suffix=automount /mnt/printherd-library)"
sudo umount /mnt/printherd-library
sudo cp -p /etc/fstab.before-printherd /etc/fstab
sudo systemctl daemon-reload
sudo systemctl restart remote-fs.target
```

`umount` may say that the folder is not mounted. That is fine. Then:

```
sudo systemctl enable --now printfarm
systemctl is-active printfarm
```

You should see `active`. The old program uses its old files. Prints, names, passwords and settings from the time with printherd are only in `/var/lib/printherd`.

If you changed other lines in `/etc/fstab` after step 3, do not copy the old file back. Change the one line by hand instead.

### Remove the old program

Do this only after some weeks without problems. The third command deletes the old settings.

```
sudo rm /etc/systemd/system/printfarm.service /usr/local/bin/printfarm
sudo systemctl daemon-reload
sudo rm -r /var/lib/printfarm
sudo userdel printfarm
```

Also delete `/root/printfarm-backup.tar.gz` when you do not need it any more, and the empty folder with `sudo rmdir /mnt/printfarm-library`.

## Linked Pis

**Update all linked Pis on the same day.** The Pis compare files before a start. If a linked Pi still runs an older version, the main Pi refuses to start library files there. It says that the other Pi "runs an older printherd that cannot check that it has the same" file.

1. Wait until the printers on **all** Pis are idle.
2. Update the linked Pis first, then the main Pi. A linked Pi that is newer than the main Pi still works.
3. On the main Pi, check that the cards of the linked printers are back. This takes a few seconds.

The links stay as they are, because the API keys and the addresses do not change.
