# Remove printherd

**Do this only when all printers are idle.** Stopping the service ends every running print, and the heaters can stay on. Check on each printer's own screen that it is cooling down.

These steps have not been tested as a whole on a real Pi.

## 1. Save what you want to keep

The G-code files are in `/var/lib/printherd/library`. This copies them to your home folder:

```
sudo cp -r /var/lib/printherd/library ~/printherd-library
sudo chown -R "$USER": ~/printherd-library
ls ~/printherd-library
```

You should see your files.

To install printherd again later with the same names, password and API key, keep these two files as well:

```
sudo install -d -m 0700 /root/printherd-backup
sudo sh -c 'cp -p /var/lib/printherd/config.json /var/lib/printherd/history.jsonl /root/printherd-backup/'
```

`config.json` contains the API key, so keep it private.

## 2. Stop the service

```
sudo systemctl disable --now printherd
systemctl is-active printherd
```

You should see `inactive`.

## 3. Remove the program and the service

```
sudo rm -f /usr/local/bin/printherd /etc/systemd/system/printherd.service
sudo rm -rf /etc/systemd/system/printherd.service.d
sudo systemctl daemon-reload
```

You should see nothing. If you installed the optional log setting, remove it too:

```
sudo rm -f /etc/systemd/journald.conf.d/printherd.conf
sudo systemctl restart systemd-journald
```

## 4. Only if you used a network share

Open the list of disks, and delete the line with `/mnt/printherd-library`:

```
sudo nano /etc/fstab
```

Then disconnect the share, and remove its password file and the empty folder:

```
sudo systemctl stop "$(systemd-escape -p --suffix=automount /mnt/printherd-library)"
sudo umount /mnt/printherd-library
sudo systemctl daemon-reload
sudo rm -f /etc/printherd-share.cred
sudo rmdir /mnt/printherd-library
```

The first two commands may say that there is nothing to stop or to unmount. Always use `rmdir` here, never `rm -r`. If the share is still connected, `rm -r` would delete the files on the other computer. `rmdir` only removes an empty folder.

The files on the Windows computer stay. There you can stop sharing the folder, and remove the account with `net user printherd /delete` as an administrator.

## 5. Delete the data

**This cannot be undone.** It deletes the settings, the history and all G-code files on the Pi.

```
sudo rm -rf /var/lib/printherd
sudo userdel printherd
```

You should see nothing. If the library was in another folder, delete that one yourself.

## 6. The rest

- The source and Go, if you built printherd on the Pi: `rm -rf ~/printherd` and `sudo rm -rf /usr/local/go`.
- In PrusaSlicer, delete the physical printers whose names start with "Farm".
- Delete the setup file `printherd-bundle.ini` on every computer. It contains the API key.
