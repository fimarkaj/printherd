# printherd

One Raspberry Pi that runs several Prusa MK3 printers over USB, for people who slice on their own computers.

## Printers

**Printer name**:
The short label a person gives a printer (1, 2, ... the number on its sign), shown on its card and used in its PrusaSlicer URL. It can be changed at any time, and is unique across all printer names and old names, ignoring case.
_Avoid_: ID, slot

**Old name**:
A printer name that was replaced by a rename and still reaches the same printer from PrusaSlicer, until an admin removes it in Settings, "Name the printers".
_Avoid_: alias, redirect

**Identify**:
Showing a printer's name on its own LCD (`M117`) and beeping (`M300`), so a person can tell which physical printer a card is. A printing printer gets the message only.
_Avoid_: ping, locate, blink

**Naming wizard**:
The page (Settings, "Name the printers") that goes through the printers one at a time: the printer being named shows "Name me" and, while idle, beeps until its name is typed.

**Needs attention**:
The state of a print that the printer is holding until a person deals with it at the printer: a filament runout, a filament change, or a wait for the knob. It has no time limit. A failed print or a lost connection is not "needs attention".
_Avoid_: error, paused

**Busy printer**:
A printer with a print that would end if printherd restarted: printing, pausing, paused, needing attention, being cancelled, or printing from its own SD card, also if the connection was lost during that SD print.
_Avoid_: active, occupied

**Linked Pi**:
Another Pi running printherd, whose printers this one shows and controls. It keeps its own dashboard, library and settings.
_Avoid_: slave, node, cluster

## People

**Admin**:
Someone who logged in with the shared password. An admin can do everything.
_Avoid_: owner, root, superuser

**Guest**:
Someone using the dashboard without a password, if an admin allows it. A guest can upload, start, pause, resume and cancel, but cannot change settings, names or files already in the library.
_Avoid_: user

## Files

**Library**:
The G-code files that can be printed, browsed and searched from the dashboard. By default a folder on the Pi; it can be a mounted network share instead.
_Avoid_: file server, share, USB stick

**Staging**:
The folder in the Pi's RAM that holds the copies prints run from. Start copies a file there, so a print does not depend on the library.
_Avoid_: cache, temp folder

**Ready to start**:
A file sent from PrusaSlicer for one printer that is waiting for a person to start it from the dashboard.

**Bed-clear question**:
The "Is the bed clear?" confirmation every start from the dashboard goes through.

**PrusaSlicer setup file**:
The file an admin downloads once and imports into PrusaSlicer, so that every printer appears there. It contains the API key.
_Avoid_: bundle, profile, config

## Setting up

**Installer**:
The script `install.sh` that puts one version of printherd on a Pi and updates it later. It refuses to work while there is a **busy printer**.

**Setup code**:
The one-time code that proves that the person choosing the first admin password can read the Pi's log. It changes at every start.
_Avoid_: PIN, token, key

**Setup page**:
The page that takes a new admin from the first password to the first print: find the printers, name them, connect PrusaSlicer. It uses the **naming wizard** for the names.
_Avoid_: setup wizard, onboarding
