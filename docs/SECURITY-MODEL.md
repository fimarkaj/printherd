# Security model

What printherd protects, and what it does not. Read this before you put it on a network that other people use.

## In short

- **It is made for a local network that you trust.**
- **Never make it reachable from the internet.** Do not forward a port to it on your router, and do not put it on a public address. To use it from elsewhere, connect to your network with a VPN first.
- **It uses plain HTTP.** Others on the same network may be able to read the traffic, passwords and the API key included. Use a password that you use nowhere else.
- Printers get hot and move. Whoever can start a print can damage a printer. Treat access to the dashboard like access to the room.

## Who can do what

| | Without a login | Guest | Admin | API key |
|---|---|---|---|---|
| See the login page | yes | yes | yes | yes |
| See printers, files and history | no | yes | yes | yes, except the list of files |
| Upload files | no | yes | yes | yes |
| Start prints | no | yes | yes | yes |
| Pause, resume, cancel, change speed | no | yes | yes | yes |
| Clear error, Restart, Identify, rename | no | no | yes | yes |
| Delete files | no | no | yes | no |
| Change settings, see the API key | no | no | yes | no |

**Admin.** One shared password. There are no accounts for single people, and the log does not say who did something.

**Guest.** Everyone who can open the address, without a password, while an admin allows it. Guests on a main Pi can also use the printers of its linked Pis, whatever those Pis allow on their own dashboards.

**API key.** PrusaSlicer and a main Pi use it instead of a login. It is worth nearly as much as the admin password:

- The PrusaSlicer setup file contains it. Only an admin can download that file. Everyone who can use a computer where it was imported can probably read the key there.
- If it gets into the wrong hands, press **Generate new key** in Settings. Then import the new setup file on every computer, and enter the new key on a main Pi that links to this one.
- A main Pi stores the keys of its linked Pis. Settings shows only their last four characters.

## The setup code

A new install has no password yet. To set the first one you must type a one-time code from the program's log:

```
journalctl -u printherd
```

This shows that you have access to the Pi itself, and are not only the first one to open the page. The code changes at every start and stops working once the password is set. Take the newest one.

## Two settings

Both are in Settings, under "Who can print, and how". They are **off** on a new install. They are **on** after an upgrade from a version that did not have them, because that version always worked that way. Settings then says so.

- **Allow PrusaSlicer to start prints directly.** When it is on, "Upload and print" starts a free printer at once and nobody is asked if the bed is clear. **A print can start onto a part that is still lying on the bed.** When it is off, the file waits as "Ready to start" until someone starts it on the dashboard. With linked Pis, the setting of the Pi that has the printer counts.
- **Allow guests without a password.** When you switch it off, guests who are using the dashboard are stopped at once. Running prints go on.

## What the program does

- Another web site cannot press buttons for you. Requests that a browser sends from another site are refused.
- One address can try to log in five times a minute. This does not lock out other computers. Behind a reverse proxy, all visitors seem to come from the proxy's address, so they share one limit: five tries a minute for everyone together.
- Pages load nothing from other sites and run no script that is written into a page.
- Files larger than 500 MB are refused, and so are uploads that stall. An upload and a print copy must each leave some space free.
- Names of files and printers, and everything from a linked Pi, are shown as text only.
- A linked Pi's key is sent only to the address you entered.

## What it does not protect against

- **Someone who reads the network traffic.** They can see the password, the API key and the login cookie, and use them.
- **Someone with access to the Pi, its SD card or its backups.** `config.json` holds the API key, the keys of linked Pis and the secret that signs logins.
- **Someone who can write to the library folder or network share.** They can replace a file that someone prints later.
- **A harmful G-code file.** Files are not checked for what they make a printer do.
- **Someone who wants to disturb.** A guest can cancel every print, or fill the library or the memory for print copies.
- **A stolen login cookie.** Logging out removes the cookie from that browser only. A copy works until it expires, after at most 12 hours. Changing the password ends all logins.
- **Many open pages.** Each open dashboard uses some memory on the Pi, and there is no limit per person.
- **A linked Pi that you do not control.** It can show wrong names and states, and so make you answer the bed-clear question wrongly. A printer there with the same name as one of yours also blocks uploads from PrusaSlicer to yours, until one is renamed. Link only your own Pis.
- **Tricks with internet names (DNS rebinding).** A web site opened on your network could make a browser treat the Pi as part of that site. It would not have your login, but it could use the dashboard as a guest while guests are allowed.
- **Fire.** printherd is not a protection system. See "Known limits" in [DESIGN.md](DESIGN.md#known-limits).

## If you lost the admin password

You need access to the Pi. **Do this only when all printers are idle: stopping the service ends every running print.**

1. Stop the service: `sudo systemctl stop printherd`
2. Open the settings file: `sudo nano /var/lib/printherd/config.json`
3. Find the line that starts with `"password_hash":`. Remove what is between the second pair of quotes, so that it reads `"password_hash": "",`. Change nothing else, and save.
4. Start the service: `sudo systemctl start printherd`
5. Get the new setup code: `journalctl -u printherd`
6. Open the dashboard, type the code and choose a new password.

Printer names, the API key, linked Pis and the history stay as they are. Everyone who was logged in must log in again.
