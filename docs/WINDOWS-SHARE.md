# Keep the G-code on a Windows computer

This is optional. By default printherd keeps the files on the Pi, and that is the simpler way. Use a share if you want to see and manage the G-code files on a Windows computer.

**These steps have not been tested as a whole yet.** Install printherd first, as described in [INSTALL.md](INSTALL.md).

## What changes

- The library is a folder on the Windows computer. The Pi reaches it over the network at `/mnt/printherd-library`.
- The settings and the print history stay on the Pi.
- Uploads and new prints work only while the Windows computer is on.
- Running prints do not need it. Each print runs from a copy in the Pi's memory.

**Whoever can write to the shared folder can replace a file that someone prints later.** Give access only to the account made here.

On this page, replace:

- `<PC-ADDRESS>`: the address of the Windows computer, such as `192.0.2.10`
- `<PC-NAME>`: its name, from **Settings > System > About**

## 1. On the Windows computer

You need administrator rights. The names of the menus are from Windows 11, and can differ a little.

1. **Create a folder**, for example `D:\printherd`.
2. **Create a local account** that only the Pi uses. Open **Terminal (Admin)** and type:

   ```
   net user printherd * /add
   ```

   It asks for a password twice. Choose a long one and write it down. You should see `The command completed successfully.`

   Keep the password from expiring. This one needs PowerShell, which Terminal normally opens:

   ```
   Set-LocalUser -Name printherd -PasswordNeverExpires $true
   ```

   You should see nothing.
3. **Share the folder.** Right-click it and choose **Properties > Sharing > Advanced Sharing**. Tick **Share this folder**, with the share name `printherd`. Press **Permissions**, remove **Everyone**, add the account `printherd`, and allow **Change** and **Read**.
4. **Let the account write to the folder.** In the same window, open **Security > Edit > Add**, add `printherd` and allow **Modify**.
5. **Allow file sharing in your own network.** In **Settings > Network & internet**, set your network to **Private network**. Under **Advanced network settings > Advanced sharing settings > Private networks**, switch **File and printer sharing** on.
6. **Stop the computer from sleeping** while the farm is in use: **Settings > System > Power**.
7. **Give the computer a fixed address** in your router ("DHCP reservation"). `ipconfig` shows its address.

## 2. On the Pi: the password file

Install the tools for Windows shares:

```
sudo apt install -y cifs-utils
```

You should see `Setting up cifs-utils`, or that it is already the newest version.

Create an empty file that only root can read, and open it:

```
sudo install -m 0600 -o root -g root /dev/null /etc/printherd-share.cred
sudo nano /etc/printherd-share.cred
```

Type these three lines, with your password and the name of your computer:

```
username=printherd
password=<THE-PASSWORD-FROM-STEP-1>
domain=<PC-NAME>
```

Save with Ctrl+O and Enter, and close with Ctrl+X. Check the permissions:

```
sudo ls -l /etc/printherd-share.cred
```

You should see `-rw------- 1 root root`. This matters, because the password is in the file as plain text. If you see something else, run `sudo chmod 0600 /etc/printherd-share.cred`.

## 3. On the Pi: mount the share

Create the folder where the share will appear. It belongs to root on purpose. While the share is missing, nobody else can write into the empty folder.

```
sudo install -d -m 0755 -o root -g root /mnt/printherd-library
```

You should see nothing. Make a copy of the list of disks, then open it:

```
sudo cp -p /etc/fstab /etc/fstab.before-share
sudo nano /etc/fstab
```

Add this at the end. It is **one** line:

```
//<PC-ADDRESS>/printherd  /mnt/printherd-library  cifs  credentials=/etc/printherd-share.cred,vers=3.0,uid=printherd,gid=printherd,file_mode=0660,dir_mode=0770,soft,echo_interval=10,nofail,_netdev,x-systemd.automount,x-systemd.mount-timeout=15s  0  0
```

| Part | Why |
|---|---|
| `uid`, `gid`, `file_mode`, `dir_mode` | The files belong to the user `printherd` on the Pi. Others cannot read them |
| `soft`, `echo_interval=10` | When the computer is off, an access ends with an error instead of waiting for ever |
| `nofail`, `_netdev` | The Pi starts even without the share |
| `x-systemd.automount` | The share is connected on first use, also when the computer is started later |

Save and close. Then connect it:

```
sudo systemctl daemon-reload
sudo systemctl restart remote-fs.target
sudo ls /mnt/printherd-library
findmnt /mnt/printherd-library
```

`ls` shows the files in the folder, or nothing if it is empty. `findmnt` should show a line with `cifs` and `//<PC-ADDRESS>/printherd`. A line with `autofs` may be there too.

Check that printherd may write there:

```
sudo -u printherd touch /mnt/printherd-library/test.txt
sudo -u printherd rm /mnt/printherd-library/test.txt
```

You should see nothing. If there is an error, see [below](#if-it-does-not-work) before you go on.

## 4. On the Pi: tell printherd

**All printers must be idle.** This step restarts the service, and that ends every running print.

You need the file `printherd-share.conf`. If you used the installer, download it. Replace `v0.1.0` with your version, which is at the bottom of the **Settings** page:

```
curl -fLO https://raw.githubusercontent.com/fimarkaj/printherd/v0.1.0/deploy/printherd-share.conf
```

If you installed by hand, the file is in the folder `deploy` of the source or of the release package. Go into that folder.

Then, in the folder that has the file:

```
sudo install -D -m 0644 -o root -g root printherd-share.conf /etc/systemd/system/printherd.service.d/share.conf
sudo systemctl daemon-reload
sudo systemctl restart printherd
journalctl -u printherd -n 20 --no-pager -o cat | grep library
```

You should see `library is a network share` with `dir=/mnt/printherd-library`, and no line with `library offline`.

This file adds the flag `-library-share`. With it, printherd uses the folder only while the share is mounted. It never writes into the empty folder on the Pi.

**If you changed the start command before,** for example with `systemctl edit`, both changes count and the file whose name comes last wins. `systemctl cat printherd` shows all of them.

**Files from the old library** stay on the Pi. Copy them if you need them. This never replaces a file on the share:

```
sudo sh -c 'cp -n /var/lib/printherd/library/*.gcode /mnt/printherd-library/'
```

`cp` may warn that `-n` is non-portable. You can ignore that.

Upload a small file in the browser now. It should appear in the folder on the Windows computer.

## When the Windows computer is off

- The dashboard says **"Library offline: the shared folder is not reachable."**
- Uploads are refused, in the browser and from PrusaSlicer. New prints cannot start.
- **Running prints go on.** So do the status, pause, resume and cancel.
- printherd notices this when it uses the folder, or with its own check every 15 seconds. The first pages can be slow for a moment.
- When the computer is back, the library comes back by itself. You do not need to restart anything.

## If it does not work

`sudo journalctl -k -n 30 --no-pager` shows what the Pi says about the connection.

| You see | Check |
|---|---|
| `STATUS_LOGON_FAILURE` or `Permission denied` | The user name and password in `/etc/printherd-share.cred`, and the permissions in step 1 |
| `Host is down`, or it takes long and fails | Is the computer on and awake? Is its address still the same? Is file sharing on, and the network set to private? |
| `No such file or directory` | The share name in `/etc/fstab` must be the one from **Advanced Sharing** |
| The library shows files, but uploads are refused | The account needs **Change** on the share and **Modify** on the **Security** page |
| `library dir is not a mount point: is the share mounted?` in printherd's log | The share is not mounted. Do step 3 again |

## Go back to a folder on the Pi

All printers must be idle.

```
sudo rm /etc/systemd/system/printherd.service.d/share.conf
sudo systemctl daemon-reload
sudo systemctl restart printherd
journalctl -u printherd -n 20 --no-pager -o cat | grep library
```

You should see `library is a local folder` with `dir=/var/lib/printherd/library`.

Then you can remove the line from `/etc/fstab`, and delete `/etc/printherd-share.cred`.
