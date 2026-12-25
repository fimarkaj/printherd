# Hardware test checklist

The automatic tests use a simulated printer. This list is for checking printherd with real ones. Nothing on it is recorded as done here. Copy the list and fill in your copy.

Each item has three parts:

- **Do:** the steps.
- **Expect:** what should happen if the notes in [PROTOCOL.md](PROTOCOL.md) are right.
- **Record:** what to write down.

If something else happens, do not try to fix it on the spot. Write down exactly what you saw, keep the log, and go on.

## For your safety

- **Stay beside the printer for the whole test.** Keep one hand near its power switch.
- Switch the printer off at once if the nozzle pushes into the part or the bed, if you smell burning, or if a temperature keeps rising past its target.
- Do not trust the dashboard to tell you that the heaters are off. Read the printer's own screen, and treat the nozzle and bed as hot.
- Test one printer at a time. Use a print you can throw away.
- Have a fire extinguisher that suits electrical fires in the room. Keep paper and solvents away.
- Do not touch the wiring while the printer is plugged in, except for the one connector named in the safety shutdown test.

## Before you start

- [ ] Write down the printherd version, the printer model and the firmware version (on the printer's screen, under **Support**).
- [ ] Write down the Pi model, the USB hub, and whether the USB cable has a 5 V blocker.
- [ ] Slice two files in PrusaSlicer with the right printer profile: `short.gcode` (about 10 minutes) and `long.gcode` (45 minutes or more).
- [ ] Upload both on the **Upload** page. They are stored in `/var/lib/printherd/library`.
- [ ] Turn on the serial log, so every line to and from the printer is recorded. All printers must be idle, because this restarts the service. Run `systemctl cat printherd`, and copy the last `ExecStart=/usr/local/bin/printherd ...` line that it shows. Then open a new file with these two commands, and type the lines below. The last line is the copied one, with `-serial-log` at the end:

  ```
  sudo mkdir -p /etc/systemd/system/printherd.service.d
  sudo nano /etc/systemd/system/printherd.service.d/zz-serial-log.conf
  ```


  ```
  [Service]
  ExecStart=
  ExecStart=<the same line as before> -serial-log
  ```

  The name begins with `zz` because the last file wins. Then run:

  ```
  sudo systemctl daemon-reload
  sudo systemctl restart printherd
  journalctl -u printherd -f -o cat | tee ~/hwtest.log
  ```

  When all tests are done, and every printer is idle, delete that file, and run `sudo systemctl daemon-reload` and `sudo systemctl restart printherd`. Do not use `systemctl revert`: it would also delete the settings for a share or another library folder.

Remove your API key from any log before you share it.

## Must pass before release

### Normal print

- [ ] **A print from start to finish**
  - **Do:** Press a free printer's card, choose `short.gcode`, and answer the bed-clear question with "No, not yet". Do it again and answer "Yes, start". Let it finish.
  - **Expect:** Nothing starts after "No, not yet". After "Yes, start" the printer heats, levels the bed and prints. Percent and time left are close to the printer's own screen. At the end the card says "Finished", an alert appears, and History shows "Finished".
  - **Record:** Any `no ok, resending` or `firmware error` line in the log, and the print quality.

### Cancel

- [ ] **Cancel while heating**
  - **Do:** Start `long.gcode` on a cold printer. While the bed or nozzle is still heating, press **Cancel print** and confirm. Watch the temperatures on the printer's screen.
  - **Expect:** The heat-up that is running ends first, so the heaters stay on until it reaches its target. This can take minutes. Then both targets go to 0, the head lifts 10 mm, X homes and the motors turn off. Nothing is printed. The card says "Free" and History shows "Cancelled".
  - **Record:** The time from the click until both targets are 0, and the highest temperatures. If the targets do not go to 0 after the heat-up ends, switch the printer off.
- [ ] **Cancel while printing**
  - **Do:** Cancel `long.gcode` in the second layer.
  - **Expect:** Heaters and fan off, the head lifts 10 mm, X homes, motors off. The card says "Free".
  - **Record:** The time until the printer stops moving, and whether its screen still offers to resume.
- [ ] **Cancel while paused**
  - **Do:** Pause `long.gcode` in the second layer. When the head has parked, press **Cancel print**. Keep your hand on the power switch.
  - **Expect:** The nozzle does not heat up and does not move back to the part. The heaters go off. The printer's screen does not offer to resume. A new print starts normally afterwards.
  - **Record:** The lines after `M603` in the log, and every movement you saw.

### Pause and stop

- [ ] **Pause and resume from the dashboard**
  - **Do:** Press **Pause** in the second layer. Wait 5 minutes. Press **Resume**.
  - **Expect:** The card says "Pausing…" and then "Paused". The head parks and the nozzle heater goes off. After Resume the nozzle heats again, the print goes on in the right place, and no error appears.
  - **Record:** The lines around `M601` and `M602`, whether the nozzle cooled, and any shift or gap in the print.
- [ ] **Stop with the knob**
  - **Do:** During a print, choose the stop entry on the printer's own menu.
  - **Expect:** No more lines from the file are sent. The printer parks and cools down. The dashboard shows "Stopped" with the text "was stopped at the printer". A new print starts normally afterwards.
  - **Record:** The lines around `action:cancel`, and whether anything moved after the stop.

### Filament

- [ ] **Filament runout**
  - **Do:** On a printer with a filament sensor, cut the filament above the extruder during a print. Wait 2 minutes. Load new filament and confirm on the printer's screen.
  - **Expect:** The card says "Needs attention" with "Filament runout" and an alert. The print is not cancelled while it waits. After you confirm, the card says "Printing" again and the print goes on.
  - **Record:** All lines from the runout to the first new line of the file, and any gap in the print.

### Lost connection and lost power

- [ ] **USB cable pulled mid-print**
  - **Do:** During the third layer of `long.gcode`, pull the USB cable. Watch the printer's screen for up to 3 minutes, then switch the heaters off at the printer. Plug the cable in again. Wait one minute. Then press **Clear error** as an admin.
  - **Expect:** The card says "Connection lost", an alert appears and History shows "Interrupted". The Pi cannot turn the heaters off now, so they may stay hot. After plugging in, nothing reconnects or resumes by itself. After **Clear error** the printer resets and the card says "Free".
  - **Record:** The time until the card changed. What the printer did without the Pi: did it stop moving, did the heaters stay on, and for how long.
- [ ] **Printer power-cycled mid-print**
  - **Do:** During the third layer of `long.gcode`, switch the printer off, wait 5 seconds, and switch it on.
  - **Expect:** The print is marked "Interrupted" and never goes on. The card says "Connection lost" if the USB device disappeared, or "Error" with "printer restarted during print" if it did not. The heaters stay off after the restart. After **Clear error** a new print starts normally.
  - **Record:** Which of the two you saw, both targets after the restart, and anything that moved.
- [ ] **Reset button mid-print**
  - **Do:** During `long.gcode`, press the reset button beside the knob.
  - **Expect:** The card says "Error" with "printer restarted during print". History shows "Interrupted". No line from the file is sent after the reset. The heaters are off. After **Clear error** a new print starts normally.
  - **Record:** The first 20 lines after the reset, and whether `start` was among them.

### Firmware safety shutdown

- [ ] **The firmware stops itself**
  - **Do:** Only do this if you know the printer's electronics and can repair them. Leave it unticked otherwise. Switch the printer off, unplug it from the wall, and make the bed thermistor connector easy to reach. Plug in, start a print, and when the bed is warm pull out only that connector. Touch nothing else. Afterwards switch off, unplug from the wall, and connect it again.
  - **Expect:** The printer turns its heaters off and shows an error. The card says "Error" with "Firmware safety shutdown" and the printer's message. History shows "Failed". Start is refused. The log contains no `M999`. After the repair and power-on the error clears when the printer resets. If the card still says "Error", press **Restart**.
  - **Record:** Every line the firmware sent, in order, and what the screen said. If the heaters do not go off, switch the printer off at once.

### PrusaSlicer

- [ ] **"Upload and print" with direct start off**
  - **Do:** In Settings, make sure "Allow PrusaSlicer to start prints directly" is off. Send `short.gcode` from PrusaSlicer with **Upload and print** to a free printer.
  - **Expect:** The printer does **not** start. Its card says "Ready: short.gcode". Starting it on the dashboard asks the bed-clear question.
  - **Record:** What PrusaSlicer showed.
- [ ] **"Upload and print" with direct start on**
  - **Do:** Clear the bed. Turn the setting on. Send the file again with **Upload and print**. While it prints, send it once more to the same printer.
  - **Expect:** The free printer starts at once, without a question. The second file does not start and does not disturb the print. It is saved under a new name, such as `short (2).gcode`. Turn the setting off again when you are done, unless you want it.
  - **Record:** What PrusaSlicer showed both times.

### Storage

- [ ] **Library disk full**
  - **Do:** Start `long.gcode`. While it prints, fill the disk until about 200 MB are free. Check the free space first, and replace `<SIZE>` with it minus 200 MB, for example `20G`:

    ```
    df -h /var/lib/printherd/library
    sudo fallocate -l <SIZE> /var/lib/printherd/library/filler.bin
    ```

    Then upload a G-code file larger than 200 MB, in the browser and from PrusaSlicer. Delete the filler afterwards: `sudo rm /var/lib/printherd/library/filler.bin`
  - **Expect:** Both uploads are refused with a clear message, and no part of the file is left in the library. The dashboard warns that the disk is nearly full. The running print goes on. After deleting the filler, uploads work again.
  - **Record:** Both messages, and the output of `sudo ls -la /var/lib/printherd/library` before and after.

## Installer and setup page

Nothing here has been tried on a real Pi or with a real PrusaSlicer. Do the items with a print only with a part you can throw away.

- [ ] **First install on a real Pi**
  - **Do:** With no printer plugged in, follow [INSTALL.md](INSTALL.md) from an empty SD card up to the setup page. Then plug the printers in one at a time.
  - **Expect:** The installer asks nothing. It shows the addresses and a setup code. After the password the setup page opens, and each printer appears by itself.
  - **Record:** The Pi model, the Raspberry Pi OS version, the whole output of the installer, and whether `http://printherd.local/` worked.
- [ ] **Install with printers already plugged in**
  - **Do:** On a new card, plug in an idle printer before you run the installer. Answer `n` the first time, and `y` the second time.
  - **Expect:** It asks `Is every printer idle?`. After `n` it stops with `Stopped. printherd was not stopped or restarted.` After `y` it installs.
  - **Record:** The output, and whether the printer reset.
- [ ] **ModemManager rule**
  - **Do:** With a printer plugged in, run `udevadm info -q property -n /dev/ttyACM0 | grep ID_MM`.
  - **Expect:** `ID_MM_DEVICE_IGNORE=1`.
  - **Record:** The line, and whether ModemManager is installed (`systemctl is-active ModemManager`).
- [ ] **Update while idle**
  - **Do:** With all printers idle, run the install command again.
  - **Expect:** It restarts printherd and says `is installed and running`. Names, password and files are still there.
  - **Record:** The output, and what the printers did at the restart.
- [ ] **Update refused during a print** (use a print you can lose)
  - **Do:** Start `long.gcode`. While it prints, run the install command again. Do the same while it is paused.
  - **Expect:** `These printers are busy.` with the name and state of the printer. The print goes on without a pause.
  - **Record:** The output, and anything the printer did.
- [ ] **Update refused during an SD print** (use a print you can lose)
  - **Do:** Start a print from the printer's menu. When the card says "Printing from SD", run the install command.
  - **Expect:** It refuses and lists the printer as `sd_printing`.
  - **Record:** The output, and anything the printer did.
- [ ] **Uninstall**
  - **Do:** With all printers idle, run the uninstall command from [UNINSTALL.md](UNINSTALL.md), then install again.
  - **Expect:** Names, password, API key and files are still there.
  - **Record:** The output of both.
- [ ] **Import the PrusaSlicer setup file, for each model**
  - **Do:** On the setup page, choose `MK3` or `MK3S or MK3S+` and the nozzle of your printer, and download the file. Import it in a PrusaSlicer that has that printer and nozzle added. Repeat for each model and nozzle that you have.
  - **Expect:** A printer `Farm <name>` with the matching profile. **Test** says the connection works. An upload arrives.
  - **Record:** The PrusaSlicer version, the model and nozzle, the profile that was selected, and any message. Delete the file afterwards.

## Nice to know

These answer open questions in [PROTOCOL.md](PROTOCOL.md). None of them blocks a release.

- [ ] **USB identity**
  - **Do:** Run `ls -l /dev/serial/by-id/` and `udevadm info -q property -n /dev/ttyACM0`.
  - **Expect:** Vendor ID `2c99` and a different serial number for every printer.
  - **Record:** The vendor and product ID of each model, and whether any serial is missing or used twice.
- [ ] **Switched-off printer**
  - **Do:** Switch an idle printer off and on.
  - **Expect:** The card returns to "Free" by itself.
  - **Record:** Whether `/dev/ttyACM*` disappeared, and whether the cable has a 5 V blocker.
- [ ] **Boot lines**
  - **Do:** Restart an idle printer from the dashboard.
  - **Expect:** `start` within 10 seconds, then the card says "Free".
  - **Record:** All lines until the printer is quiet.
- [ ] **Reset while idle**
  - **Do:** Press the reset button on an idle printer several times, a minute apart.
  - **Expect:** The card returns to "Free" each time.
  - **Record:** How often `start` was missing, and which lines came instead.
- [ ] **Heat-up lines**
  - **Do:** Look at the log of a normal start.
  - **Expect:** About one temperature line a second during `M109` and `M190`, and no `echo:busy:`.
  - **Record:** The exact lines.
- [ ] **Pause during heat-up**
  - **Do:** Press **Pause** while the nozzle heats.
  - **Expect:** "Pausing…" until the heat-up ends, then "Paused".
  - **Record:** The time it took.
- [ ] **Pause and resume with the knob**
  - **Do:** Pause a print with the knob, then resume it with the knob.
  - **Expect:** The dashboard follows both. The knob offers to resume.
  - **Record:** The `action:` lines and the firmware version.
- [ ] **Filament change in the file**
  - **Do:** Print a file with a colour change (`M600`).
  - **Expect:** "Needs attention" at the change, and "Printing" after you confirm.
  - **Record:** The lines, and any "Needs attention" that had no reason.
- [ ] **Speed buttons**
  - **Do:** Press the faster button three times, then **100%**.
  - **Expect:** The printer's screen follows each press.
  - **Record:** Whether it did, and whether the next print started at 100%.
- [ ] **Does streaming keep up?**
  - **Do:** Print a large flat part with gyroid infill. Time a layer at 100% and one at 150%.
  - **Expect:** The layer is clearly faster at 150% and the head does not stutter.
  - **Record:** Both times, and how many `ok`s came within 5 ms of their line. Many fast `ok`s together with stuttering mean the printer is waiting for the Pi.
- [ ] **Print from the printer's SD card**
  - **Do:** Start a print from the printer's own menu.
  - **Expect:** The card says "Printing from SD" and shows the percent.
  - **Record:** The `M27` replies, and how long the card took to notice.
- [ ] **Paused print from the SD card**
  - **Do:** Start a print from the printer's own menu, then pause it with the knob. Wait two minutes.
  - **Expect:** `M27` still reports the print, and the card still says "Printing from SD". If `M27` says `Not SD printing`, the busy list misses a paused SD print, and an update would end it. Report this.
  - **Record:** The `M27` replies while paused, and what the card says.
- [ ] **Service restart during an SD print** (use a print you can lose)
  - **Do:** Run `sudo systemctl restart printherd` during a print from the SD card.
  - **Expect:** The printer resets and the print is lost.
  - **Record:** Whether that happened.
- [ ] **Service stopped during a print** (use a print you can lose)
  - **Do:** Run `sudo systemctl stop printherd` during a print. Watch the printer for 3 minutes, switch it off, then start the service again.
  - **Expect:** The print ends. printherd tries to turn the heaters off before it closes, for up to 8 seconds. Both targets go to 0. The log says "heaters off confirmed before closing". If the targets do not go to 0, switch the printer off at once.
  - **Record:** Both targets, that line of the log, and how long the stop took.
- [ ] **Service stopped during a heat-up**
  - **Do:** Start a print on a cold printer. During the heat-up, run `sudo systemctl stop printherd`. Watch the printer, and switch it off if it goes on heating.
  - **Expect:** The printer cannot take a new command during the heat-up, so the heaters stay on. After about 8 seconds the log says "closed without the printer confirming heaters off".
  - **Record:** What the heaters did, and for how long.
- [ ] **Several printers at once**
  - **Do:** Start one file on all your printers together. Pause one and cancel another.
  - **Expect:** One bed-clear question names all of them. Only the chosen printers react to pause and cancel.
  - **Record:** The number of printers, resends in the log, memory (`grep VmRSS /proc/$(pidof printherd)/status`) and CPU use.

### Only if the library is on a network share

These need the flag `-library-share`.

- [ ] **Share goes offline mid-print**
  - **Do:** During a print, disconnect the computer that holds the share. Connect it again after the print.
  - **Expect:** The print goes on to the end. The dashboard says the library is offline and refuses uploads and Start. It recovers without a restart.
  - **Record:** How long it took to notice and to recover.
- [ ] **Share not mounted**
  - **Do:** With every printer idle, stop the service, unmount the share and start the service. Try an upload.
  - **Expect:** The dashboard says the library is offline and the upload is refused. The empty mount folder stays empty.
  - **Record:** The output of `ls -la` for the mount folder.
- [ ] **File still being copied**
  - **Do:** Copy a very large G-code file to the share, and press Start on it before the copy is done.
  - **Expect:** Start is refused, with a message that the file is still being copied.
  - **Record:** The message.
