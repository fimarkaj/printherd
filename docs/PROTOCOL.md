# Talking to a Prusa MK3 over USB

These are notes for anyone writing a program that prints on a Prusa MK3, MK3S or MK3S+ with stock Prusa firmware. They describe what the printer sends, what it expects, and what printherd does about it.

## How to read the marks

Every fact about the printer starts with one of three marks:

| Mark | Meaning |
|---|---|
| **seen on hardware** | Someone saw a real MK3 do this. It may have been one printer, once. |
| **from firmware source** | Read in the Prusa-Firmware source code. Nobody has checked it on a printer. |
| **unconfirmed** | Believed to be true, from documentation, experience or a guess. Check it before you depend on it. |

The source reading covered firmware **3.13** and **3.14**. Where the two differ, the text says so. Other versions may behave differently.

Most facts here are not "seen on hardware". The checks that would settle them are in [HARDWARE-TEST.md](HARDWARE-TEST.md).

Paragraphs that start with "**printherd:**" describe this program, not the printer. They have no mark, because the code shows whether they are true. Tests run them against the simulator in `internal/sim`, which was written from the same facts. If a fact is wrong, the simulator is wrong in the same way.

## The port

- **unconfirmed**: The printer shows up on Linux as `/dev/ttyACM*` (USB CDC-ACM).
- **unconfirmed**: The speed is 115200 baud, 8 data bits, no parity, 1 stop bit.
- **unconfirmed**: The USB vendor ID is `2c99` (Prusa Research).
- **unconfirmed**: Every printer has its own USB serial number.
- **seen on hardware**: A printer that is switched off can still appear on USB. It sends nothing until it is switched on.
- **unconfirmed**: The reason is that the printer's USB chip takes its power from the USB cable. An adapter that blocks the 5 V line should make the device disappear instead.

**printherd:** `internal/discovery/discovery.go` scans Linux sysfs every 3 seconds for vendor `2c99`. It identifies a printer by its serial number. If the serial is empty, or two connected printers share it, it uses the physical USB port path. `openSerial` in `cmd/printherd/main.go` opens the port.

## Opening the port and booting

- **unconfirmed**: Opening the port resets the printer, because the DTR line toggles. This ends any print, including one from the printer's own SD card.
- **unconfirmed**: Closing the port does not reset it.
- **unconfirmed**: After a reset the firmware prints a line that says `start`. Anything sent before that line is lost.
- **unconfirmed**: `start` arrives within 10 seconds of opening the port.
- **unconfirmed**: More lines follow `start` (version, SD card state, settings). A command sent right after `start` is still accepted.
- **seen on hardware**: The `start` line can get lost. The printer reboots and the host never sees it.

**printherd:** It opens the port once and waits 10 seconds for `start`. If nothing comes, the card shows an error and it tries again, waiting longer each time, up to 60 seconds. After `start` it sends `M110 N0`, `M155 S2` and `M27`. The printer counts as connected when `M27` is acknowledged, so a print from the SD card never looks like an idle printer. It never closes and reopens a port during a job. See `connect` in `internal/printer/printer.go`.

## Sending a line

- **unconfirmed**: A line is sent as `N<n> <command>*<checksum>`. The checksum is the XOR of every byte before the `*`, written as a decimal number.
- **unconfirmed**: `M110 N0` sets the line counter to 0. The next line is number 1.
- **unconfirmed**: The firmware calculates the checksum only up to the first `*`. A command with a `*` inside it (in an `M117` message, for example) is rejected every time.
- **unconfirmed**: The printer answers `ok` when it has taken a line.

Example: `N1 M105*38`

**printherd:** One line is in flight at a time. The next line goes out only after the `ok` for the last one. Comments and blank lines are not sent and use no line number. A command is cut at the first `*`. See `internal/marlin/encode.go` and `link` in `internal/printer/printer.go`.

- **unconfirmed**: One line in flight is fast enough to keep the printer's move queue full, also on parts with many short curves. This has not been measured.

## Resends

- **unconfirmed**: A line with a wrong checksum or number draws three lines, in this order: `Error:<reason>, Last Line: <n>`, `Resend: <n+1>`, `ok`.
- **unconfirmed**: That `ok` belongs to the resend request. It does not acknowledge a new line.

**printherd:** It goes back to the requested line and sends again from there. It keeps the last 32 lines for this. If the printer asks for the line after the one in flight, that line had already run, so it counts as acknowledged. After 10 resend requests in a row with no progress it gives up and the job fails. See `rewind` and `replay` in `internal/printer/printer.go`.

## Busy, waiting and lost `ok`

- **unconfirmed**: While the firmware works on something long, it sends `echo:busy: <reason>` about every 2 seconds.
- **unconfirmed**: The reasons are `processing`, `paused for user` and `paused for input`. There may be others.
- **unconfirmed**: While the printer waits for a heater (`M109`, `M190`, `M116`) it sends a temperature line about once a second, and no `echo:busy:`.
- **from firmware source**: `M602` heats the nozzle in the same wait loop as `M109`.
- **unconfirmed**: The lines in that wait loop are short, like `T:150.2 E:0 W:?`, with no target temperature.
- **unconfirmed**: The automatic reports from `M155` never stop by themselves. Silence on the line is therefore not a usable sign of a lost `ok`.

**printherd:** If the line in flight shows no sign of progress for 10 seconds, it sends that line again. The line number stops the printer from running it twice. `ok`, `echo:busy:` and `Resend:` restart this timer. Temperature lines restart it only while `M109`, `M190`, `M116` or `M602` is in flight. If another 30 seconds pass with nothing, the job fails with "printer stopped responding". Any `echo:busy:` reason counts as busy, for as long as it lasts. See the timer loop in `connect` and `heatWait` in `internal/printer/printer.go`.

## Temperatures

- **unconfirmed**: `M105` is answered on the `ok` line itself: `ok T:210.0 /210.0 B:60.0 /60.0 ...`. There is no separate temperature line.
- **unconfirmed**: `M155 S2` makes the printer report temperatures every 2 seconds, without an `ok`.

**printherd:** It uses `M155 S2`. If no report arrives for 5 seconds it asks with `M105` every 2 seconds. See `internal/marlin/response.go` and `connect` in `internal/printer/printer.go`.

## Progress

- **unconfirmed**: `M27` answers `SD printing byte <done>/<total>` during a print from the printer's SD card, and `Not SD printing` otherwise.

**printherd:** For its own jobs, progress is the number of acknowledged bytes divided by the file size. PrusaSlicer writes `M73 P<percent> R<minutes>` lines into the file. When they are there, printherd uses them instead. It asks `M27` every 5 seconds while idle, to notice a print from the SD card. It also asks while a card shows an error, because a print can be started from the card then too. After a failed job this waits until the handshake of that boot was through. It does not ask after a safety stop. See `parseM73` in `internal/printer/job.go` and `sdProgress` in `internal/printer/printer.go`.

## Host actions

The firmware tells the host about things that happen at the printer with lines that start with `//`.

- **from firmware source**: Up to 3.13 the form is `// action:<name>`. From 3.14 it is `//action:<name>`, without the space.
- **from firmware source**: **Pause** on the knob during a USB print only sends `action:pause`. The host must do the pausing.
- **from firmware source**: On 3.14, **Resume** on the knob after an `M601` pause sends `action:resume`. The host must do the resuming.
- **from firmware source**: On 3.14, the knob offers Resume for a USB print only if the host sent `M79` in the last 30 seconds.
- **from firmware source**: On 3.13, Resume on the knob resumes by itself and sends `action:resumed`.
- **from firmware source**: `action:paused` and `action:resumed` mean the firmware did it itself: `M601`, `M600`, or a thermal error.
- **from firmware source**: **Stop** on the knob sends `action:cancel` after the firmware has emptied its queue and stopped its planned moves. It then parks and cools down by itself.
- **from firmware source**: Just before that line, it sends an `ok` for each command it dropped. A host that sends its next line on that `ok` sends a line from a print that no longer exists.

**printherd:** It understands both forms. It answers `pause` with `M601` and `resume` with `M602`. It sends `M79` every 10 seconds during a job. All lines that arrive together are handled before the next line goes out, so the `ok` before `action:cancel` lets nothing through if both arrive in the same read. After `action:cancel` it stops streaming, starts line numbers again with `M110 N0` and sends heaters off. See `hostAction` in `internal/printer/printer.go`.

## Pause: `M601`

- **from firmware source**: `M601` on a USB print waits until the planned moves are done, sending `echo:busy: processing`. Then it sends its `ok`.
- **from firmware source**: After the `ok` it parks the head, turns the nozzle heater off and prints `//action:paused`.
- **unconfirmed**: If an `M109` or `G80` is running, the pause can take minutes to happen.

**printherd:** The card says "Pausing…" until the `ok` for `M601` or `action:paused` arrives, and only then "Paused". An `M601` inside the file stops the streaming as soon as it is sent. See `pause` and `feed` in `internal/printer/printer.go`.

## Resume: `M602`

This is the part most likely to trip up a new host.

- **from firmware source**: `M602` first heats the nozzle again. There is no `ok` during this time.
- **from firmware source**: The firmware then sets its line counter back to the line after the `M601`. It sends `Resend: <n>`, `ok`, `//action:resumed`, and then the `ok` for the `M602` itself.
- **unconfirmed**: If an `Error:` line comes before the `Resend:`, the `M602` was rejected in the normal way.

**printherd:** It resends nothing after that `Resend:`. It takes `n` as the number for the next new line and goes on. See `resumeN` in `internal/printer/printer.go`.

## Cancel

- **from firmware source**: `M603` is Prusa's stop print. It sends `ok`, then `//action:cancel`. It lifts and parks the head, turns the heaters off and turns the motors off.
- **from firmware source**: `M603` clears a paused print without resuming it.
- **unconfirmed**: Which command cancels a print from the printer's SD card.

**printherd:** It lets the line in flight finish first. A running job then gets `M104 S0`, `M140 S0`, `M107`, `G91`, `G1 Z10 F600`, `G90`, `G28 X`, `M84`. A paused job gets `M603`, `M104 S0`, `M140 S0`, `M107`. It never sends `M602` to cancel, because that heats the nozzle and moves it back onto the part. It does not pause or cancel prints from the SD card. See `cancelSequence` and `pausedCancelSequence` in `internal/printer/job.go`.

Because the line in flight finishes first, a cancel during `M109` or `M190` takes effect only when that wait ends.

## Filament runout and waiting for a person

- **unconfirmed**: On 3.14, a runout starts with `//action:notification Filament runout detected!`, then `Resend: <n>` and `ok`. The firmware has dropped what it had received and goes back to the line after the last one it ran.
- **from firmware source**: The filament change `M600` sends `//action:paused`.
- **unconfirmed**: It then sends `echo:busy: paused for user` every 2 seconds while it waits, and `//action:resumed` when the person confirms.
- **unconfirmed**: `paused for user` also comes from `M0` and `M1`, and from a printer that stopped itself.
- **unconfirmed**: Commands sent during this wait run only after someone answers the printer's screen. A cancel has to wait too.

**printherd:** All of these put the card in "Needs attention". It waits without a time limit. It does not cancel the job. Pause and Resume are refused, and Cancel works. Cancel uses the normal sequence, not `M603`. See `needAttention` in `internal/printer/printer.go`.

## When the firmware stops itself

- **seen on hardware**: A printer reported `Heaters switched off. MINTEMP BED triggered!` and then `Printer stopped due to errors. Supervision required.`
- **unconfirmed**: The exact form of these lines, such as whether `Error:` comes first.
- **unconfirmed**: The texts for the other cases: `MAXTEMP`, thermal runaway, `Printer halted. kill() called!`.
- **unconfirmed**: Whether `action:cancel` is sent as well, and in which order.
- **unconfirmed**: After such a stop the firmware refuses commands until it is reset or gets `M999`.

**printherd:** It searches each line for these texts, with or without `Error:` in front. The job fails with the firmware's own message, the card shows an error and Start is refused. It never sends `M999`, and it stops asking `M27` until the next handshake or **Clear error**. A person must look at the printer first. The error ends when the printer resets, or when someone presses Restart or Clear error. See `isShutdownMessage` and `shutdown` in `internal/printer/printer.go`.

## Noticing a reboot without `start`

- **seen on hardware**: In a log of a reboot whose `start` was lost, the host could see it from other lines: `//action:dump_available`, an error ending in `Last Line: 0`, and `Resend: 1`.
- **unconfirmed**: Whether these lines always appear, and whether `dump_available` is sent only at boot.

**printherd:** It treats any of these as a reboot:

- `action:dump_available` after the handshake is complete;
- an error with `Last Line: 0` while its own line number is 3 or more, except during an `M602`;
- a `Resend:` for line 0 or 1 that is more than 32 lines behind.

A running job is then marked interrupted and the card shows an error. An idle printer gets a new handshake. See `missedReboot` in `internal/printer/printer.go`.

## Turning the heaters off after a failure

**printherd:** If a job fails or is interrupted and the USB link still works, it sends `M110 N0`, `M104 S0`, `M140 S0` and `M107`. If a reset drops these commands, it sends them again after the next `start` on the same connection. If the link is gone, it can send nothing. See `coolDown` in `internal/printer/printer.go`.

When the service stops during a job, it waits for the `ok` of the line in flight, sends `M104 S0`, `M140 S0` and `M107`, and closes the port once they are acknowledged. It gives up after 8 seconds. It never sends a second line while one is in flight. A print from the printer's own SD card gets nothing.

- **unconfirmed**: What the printer does when its host disappears: whether the heaters stay on, and for how long.

## Small commands

- **unconfirmed**: `M220 S<percent>` sets the print speed. The firmware keeps it after the print ends.
- **unconfirmed**: A speed change on the knob is not reported over USB.
- **unconfirmed**: `M117 <text>` shows a message on the screen. `M300 S<Hz> P<ms>` beeps.

**printherd:** Every job starts with `M220 S100`, so an old speed never carries over. The speed on the card is the one set from the dashboard. Identify uses `M117` and `M300`, and never beeps during a print. See `SetSpeed` and `Announce` in `internal/printer/job.go`.
