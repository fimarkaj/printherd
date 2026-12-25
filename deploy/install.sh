#!/usr/bin/env bash
# Installs, updates or removes printherd on a Debian-based Linux with systemd:
# Raspberry Pi OS, Debian or Ubuntu. Read it before you run it: it runs as
# root.
#
#   curl -fsSL https://github.com/fimarkaj/printherd/releases/latest/download/install.sh | sudo bash
#
# One rule shapes much of it: starting, stopping or restarting printherd is
# expected to reset the printers on USB, and that ends a print, also one from
# a printer's own SD card. The heaters may be on at that moment. So the script
# looks before it does any of the three, and asks when it cannot know.
#
# Everything is in functions and the last line calls main inside braces, so
# that a download that was cut off part way does nothing: with only a part of
# that line, bash sees an unfinished group and runs none of it.
set -euo pipefail

setup() {
  # The release workflow fills in these three (deploy/fill-installer.sh).
  VERSION="__VERSION__"
  SHA256_ARM64="__SHA256_ARM64__"
  SHA256_AMD64="__SHA256_AMD64__"

  REPO_URL="https://github.com/fimarkaj/printherd"

  # For deploy/install_test.sh only: a folder used in place of "/".
  ROOT="${PRINTHERD_INSTALL_TEST_ROOT:-}"

  BIN="$ROOT/usr/local/bin/printherd"
  UNIT="$ROOT/etc/systemd/system/printherd.service"
  DROPINS="$ROOT/etc/systemd/system/printherd.service.d"
  RULE="$ROOT/etc/udev/rules.d/70-printherd.rules"
  PREVIOUS="$ROOT/usr/local/lib/printherd/previous"
  DATA="$ROOT/var/lib/printherd"
  TTY="$ROOT/dev/tty"

  FROM=""
  UNINSTALL=0
  PURGE=0
  YES=0

  TMP=""
  KEEP_TMP=0 # 1 when TMP holds the only copy of files that were not put back
  NOT_RESTORED=""
  CHANGED=0 # 1 while new files are in place and the service is not restarted
  UNVERIFIED=0 # 1 from the restart until the new version is seen to be up
  IDLE_CONFIRMED=0
  TTY_OPEN=0
}

usage() {
  cat <<'END'
Install or update printherd:
  curl -fsSL https://github.com/fimarkaj/printherd/releases/latest/download/install.sh | sudo bash

With options, put them after "bash -s --":
  curl -fsSL .../install.sh | sudo bash -s -- --uninstall

Options:
  --help        show this text
  --from FILE   install a package (.tar.gz) from this computer
  --uninstall   remove the program. Settings and G-code are kept.
  --purge       with --uninstall: also delete /var/lib/printherd
  --yes         answer "yes" to "Is every printer idle?". It answers
                nothing else, and it does not override a busy printer.
END
}

say() { printf '%s\n' "$*" || true; }
warn() { printf '%s\n' "$*" >&2 || true; }
die() {
  warn ""
  warn "$*"
  exit 1
}

parse_args() {
  while [ $# -gt 0 ]; do
    case $1 in
      --help | -h)
        usage
        exit 0
        ;;
      --from)
        [ $# -ge 2 ] || die "--from needs a file."
        FROM=$2
        shift
        ;;
      --uninstall) UNINSTALL=1 ;;
      --purge) PURGE=1 ;;
      --yes) YES=1 ;;
      *) die "Unknown option: $1. See --help." ;;
    esac
    shift
  done
  if [ "$PURGE" = 1 ] && [ "$UNINSTALL" = 0 ]; then
    die "--purge works only together with --uninstall."
  fi
  if [ -n "$FROM" ] && [ "$UNINSTALL" = 1 ]; then
    die "--from and --uninstall cannot be used together."
  fi
}

# filled says whether the release workflow has filled in this copy.
filled() {
  case "$VERSION$SHA256_ARM64$SHA256_AMD64" in
    *__*) return 1 ;;
  esac
}

# ---- checks. None of them changes anything. ----

check_system() {
  [ "$(id -u)" = 0 ] || die "Run this as root. Use: ... | sudo bash"
  if [ "$(uname -s)" != Linux ] || [ ! -d "$ROOT/run/systemd/system" ]; then
    die "This needs Linux that was started with systemd, such as Raspberry Pi OS."
  fi
}

check_commands() {
  local c missing=""
  for c in "$@"; do
    command -v "$c" >/dev/null 2>&1 || missing="$missing $c"
  done
  [ -z "$missing" ] || die "These commands are missing:$missing"
}

check_debian() {
  command -v dpkg >/dev/null 2>&1 || die "This script works on Debian-based systems only: Raspberry Pi OS, Debian
or Ubuntu. This one does not look like one: it has no dpkg command.
Nothing was changed."
}

check_arch() {
  ARCH=$(dpkg --print-architecture)
  case $ARCH in
    arm64 | amd64) ;;
    armhf) die "This is a 32-bit system. Write the card again with Raspberry Pi OS Lite (64-bit)." ;;
    *) die "There is no printherd package for this kind of computer: $ARCH" ;;
  esac
}

check_disk() {
  local dir free
  for dir in "${TMPDIR:-/tmp}" "$ROOT/usr/local" "$ROOT/var/lib"; do
    # The folder may not exist yet: ask about the one above it.
    while [ ! -d "$dir" ]; do dir=$(dirname "$dir"); done
    free=$(df -Pk "$dir" | awk 'NR == 2 { print $4 }')
    [ "$free" -ge 102400 ] || die "Not enough disk space in $dir. 100 MB must be free."
  done
}

# is_running says whether the service runs, or is about to. Any state that
# is not clearly "stopped" counts as running.
is_running() {
  local state
  state=$(systemctl show -p ActiveState --value "$1") || die "systemctl did not answer."
  case $state in
    inactive | failed) return 1 ;;
  esac
}

check_old_program() {
  if is_running printfarm; then
    die "The older program \"printfarm\" is running. Both would open the same printers.
Nothing was changed. Follow the upgrade steps first:
$REPO_URL/blob/main/docs/UPGRADE.md#from-printfarm-to-printherd"
  fi
}

# exec_line prints the command the service runs, with drop-ins applied.
exec_line() {
  local line f
  line=$(systemctl show -p ExecStart --value printherd 2>/dev/null) || line=""
  case $line in
    *'argv[]='*)
      line=${line#*'argv[]='}
      printf '%s\n' "${line%% ; ignore_errors=*}"
      return
      ;;
  esac
  # No unit is loaded. A drop-in that was kept by an uninstall still counts.
  for f in "$DROPINS"/*.conf; do
    if [ -f "$f" ]; then sed -n 's/^ExecStart=\(..*\)/\1/p' "$f"; fi
  done | tail -n 1
}

# flag_value NAME LINE prints the value of the program's flag -NAME in LINE.
flag_value() {
  local -a words
  local i value=""
  read -r -a words <<<"$2" || true
  for ((i = 0; i < ${#words[@]}; i++)); do
    case ${words[i]} in
      "-$1" | "--$1") value=${words[i + 1]:-} ;;
      "-$1="* | "--$1="*) value=${words[i]#*=} ;;
    esac
  done
  printf '%s' "$value"
}

# listen_address sets HOST and PORT to where the program can be reached from
# this computer. It fails when that cannot be worked out.
listen_address() {
  local line listen
  line=$(exec_line)
  if [ -z "$line" ]; then
    listen=":80" # what the unit file in the package says
  else
    case ${line%% *} in
      */printherd) ;;
      *) return 1 ;; # a wrapper script: its flags are not to be seen
    esac
    listen=$(flag_value listen "$line")
    listen=${listen:-:8080} # the program's own default
  fi
  HOST=${listen%:*}
  PORT=${listen##*:}
  [[ $PORT =~ ^[1-9][0-9]*$ ]] || return 1
  case $HOST in
    "" | 0.0.0.0 | "[::]") HOST=127.0.0.1 ;;
    *'$'*) return 1 ;;
  esac
}

check_port() {
  local out names
  listen_address || return 0
  out=$(ss -Hltnp "sport = :$PORT") || die "Cannot check which program uses port $PORT."
  [ -n "$out" ] || return 0
  names=$(printf '%s\n' "$out" | grep -o '"[^"]*",pid=' | cut -d'"' -f2 | sort -u | tr '\n' ' ') || names=""
  names=${names% }
  # Our own running service is expected to have the port.
  if [ "$names" = printherd ] && is_running printherd; then
    return 0
  fi
  die "Port $PORT is used by another program: ${names:-its name is not known}.
Nothing was changed. Stop or remove that program, then run this again."
}

# take_lock stops a second run of this script while one is working. The lock
# ends with the process. /run is writable by root only.
take_lock() {
  exec 9>"$ROOT/run/printherd-install.lock" || die "Cannot make the lock file in /run."
  flock -n 9 || die "Another run of this script is working now. Nothing was changed.
Wait until it has ended, then try again."
}

# ---- are the printers idle? ----

# busy_path is the file in which the running program lists the printers that
# a restart would interrupt.
busy_path() {
  local dir
  dir=$(flag_value staging-dir "$(exec_line)")
  printf '%s\n' "$ROOT${dir:-/run/printherd}/busy"
}

prusa_devices() {
  local d
  for d in "$ROOT"/dev/serial/by-id/*Prusa*; do
    if [ -e "$d" ] || [ -L "$d" ]; then printf '%s\n' "${d##*/}"; fi
  done
}

# list_unknown says that the busy list is there but is not a normal file. The
# folder belongs to the printherd user, so root does not follow a link in it.
list_unknown() {
  [ -L "$1" ] || { [ -e "$1" ] && [ ! -f "$1" ]; }
}

refuse_if_listed() {
  local name state
  if list_unknown "$1"; then
    die "printherd was not stopped or restarted.
$1 is not a normal file, so it is not known whether a
printer is busy. Nothing should make such a file. Look into it first."
  fi
  [ -s "$1" ] || return 0
  warn ""
  warn "These printers are busy. A restart of printherd would end their prints:"
  while IFS=$'\t' read -r name state || [ -n "$name" ]; do
    warn "  $name: $state"
  done < <(head -c 4096 "$1" | tr -d '\000-\010\013-\037\177' | head -n 40)
  die "printherd was not stopped or restarted. No option changes this.
Wait until the prints are done, then run this again.
A printer listed as connection_lost may still be printing from its SD card.
Do not press Clear error or Restart while it is still printing: that ends the
print. Wait until the printer has finished, then press Clear error."
}

open_tty() {
  [ "$TTY_OPEN" = 0 ] || return 0
  # "curl | sudo bash" has the script on standard input, so ask the terminal.
  (: <"$TTY") 2>/dev/null || return 1
  exec 3<"$TTY"
  TTY_OPEN=1
}

# ask QUESTION sets ANSWER to the line typed.
ask() {
  printf '%s ' "$1" >>"$TTY"
  ANSWER=""
  read -r ANSWER <&3 || true
}

ask_idle() {
  [ "$IDLE_CONFIRMED" = 0 ] || return 0
  if [ "$YES" = 1 ]; then
    say "--yes was given: taking it that every printer is idle."
    IDLE_CONFIRMED=1
    return 0
  fi
  open_tty || die "$1
There is no terminal to ask on, so nothing was restarted.
Check every printer. If all are idle, run this again with --yes."
  ask "$1
Starting or stopping printherd is expected to reset the printers. That ends a
print, also one from a printer's own SD card.
Is every printer idle? [y/N]"
  case $ANSWER in
    y | Y | yes | Yes | YES) IDLE_CONFIRMED=1 ;;
    *) die "Stopped. printherd was not stopped or restarted." ;;
  esac
}

# check_printers returns only when it is all right to stop or restart the
# service. Called with "starting" it also covers a service that is not
# running, because starting it opens the USB ports.
check_printers() {
  local busy
  if is_running printherd; then
    busy=$(busy_path)
    refuse_if_listed "$busy"
    # A drop-in may name another folder than the running program still uses.
    refuse_if_listed "$ROOT/run/printherd/busy"
    [ -e "$busy" ] || ask_idle "The running printherd does not say which printers are busy."
  elif [ "${1:-}" = starting ] && [ -n "$(prusa_devices)" ]; then
    ask_idle "Prusa printers are connected to this computer."
  fi
}

# ---- the package ----

# version_of PROGRAM prints what "PROGRAM -version" reports.
version_of() {
  local out
  out=$("$1" -version 2>/dev/null) || return 1
  printf '%s\n' "$out" | awk '$1 == "printherd" { print $2 }'
}

# get_package leaves the unpacked package in PKG and its version in NEW.
get_package() {
  local file="$TMP/package.tar.gz" sum want url dir
  if [ -n "$FROM" ]; then
    [ -f "$FROM" ] || die "No such file: $FROM"
    cp "$FROM" "$file" # check and unpack the same bytes
  else
    url="$REPO_URL/releases/download/$VERSION/printherd_${VERSION}_linux_${ARCH}.tar.gz"
    say "Downloading printherd $VERSION ($ARCH)."
    curl --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL \
      --retry 3 --retry-delay 2 --connect-timeout 20 -o "$file" "$url" ||
      die "The download failed. Nothing was changed. Address: $url"
  fi
  if filled; then
    want=$SHA256_ARM64
    [ "$ARCH" = arm64 ] || want=$SHA256_AMD64
    sum=$(sha256sum "$file" | awk '{ print $1 }')
    [ "$sum" = "$want" ] || die "The checksum of the package is wrong. Nothing was changed.
This script installs only the $ARCH package of printherd $VERSION."
  else
    say "This copy of the script has no checksums, so $FROM is not checked."
  fi

  mkdir "$TMP/unpacked"
  tar -xzf "$file" -C "$TMP/unpacked" --no-same-owner || die "Cannot unpack the package."
  PKG=""
  for dir in "$TMP"/unpacked/*/; do PKG=${dir%/}; done
  for dir in printherd deploy/printherd.service deploy/70-printherd.rules; do
    if [ ! -f "$PKG/$dir" ] || [ -L "$PKG/$dir" ]; then
      die "This is not a printherd package: $dir is missing."
    fi
  done
  chmod 755 "$PKG/printherd"
  NEW=$(version_of "$PKG/printherd") || NEW=""
  [ -n "$NEW" ] || die "The program in the package does not run here. Nothing was changed."
  if filled && [ "$NEW" != "$VERSION" ]; then
    die "The package holds version $NEW, not $VERSION. Nothing was changed."
  fi
}

# version_key turns a version into the form "dpkg --compare-versions" orders
# correctly: 1.0.0-rc.1 comes before 1.0.0. A build from source, such as
# v0.1.0-3-gabc1234, comes after its tag. It fails for anything else.
version_key() {
  local v=${1%-dirty} extra=""
  if [[ $v =~ ^(.+)-([0-9]+)-g[0-9a-f]+$ ]]; then
    v=${BASH_REMATCH[1]}
    extra="+${BASH_REMATCH[2]}"
  fi
  [[ $v =~ ^v?[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$ ]] || return 1
  v=${v#v}
  printf '%s%s' "${v/-/\~}" "$extra"
}

check_not_older() {
  local old old_key new_key
  [ -e "$BIN" ] || return 0
  old=$(version_of "$BIN") || old=""
  if old_key=$(version_key "$old") && new_key=$(version_key "$NEW"); then
    if dpkg --compare-versions "$old_key" gt "$new_key"; then
      die "The installed version, $old, is newer than $NEW. Nothing was changed."
    fi
  else
    say "Installed version: ${old:-not known}. It cannot be compared with $NEW."
    say "It will be replaced by $NEW."
  fi
}

# ---- changes ----

# put_file FROM TO MODE replaces TO in one step.
# It is one chain, so that it also stops at the first failure where "set -e"
# is off: a file that was copied only in part must never be moved into place.
put_file() {
  if mkdir -p "$(dirname "$2")" && cp "$1" "$2.new" && chmod "$3" "$2.new" &&
    { [ -n "$ROOT" ] || chown root:root "$2.new"; } && mv -f "$2.new" "$2"; then
    return 0
  fi
  rm -f "$2.new"
  return 1
}

# keep_old saves what is about to be replaced, to undo this run.
keep_old() {
  local file
  mkdir "$TMP/old"
  for file in "$BIN" "$UNIT" "$RULE"; do
    if [ -e "$file" ]; then cp "$file" "$TMP/old/${file##*/}"; fi
  done
}

# save_previous keeps the version that was replaced on the disk: its program,
# unit and rule together. It does nothing when the program did not change, so
# that running the same version again keeps the older one. The set is built
# beside the old one first, so that the two are never mixed.
save_previous() {
  local file mode
  if [ ! -f "$TMP/old/${BIN##*/}" ] || cmp -s "$TMP/old/${BIN##*/}" "$PKG/printherd"; then
    return 0
  fi
  rm -rf "$PREVIOUS.new"
  for file in "$BIN" "$UNIT" "$RULE"; do
    [ -e "$TMP/old/${file##*/}" ] || continue
    mode=644
    [ "$file" != "$BIN" ] || mode=755
    if ! put_file "$TMP/old/${file##*/}" "$PREVIOUS.new/${file##*/}" "$mode"; then
      rm -rf "$PREVIOUS.new"
      warn "Could not keep a copy of the version from before."
      return 0
    fi
  done
  if ! { rm -rf "$PREVIOUS" && mv "$PREVIOUS.new" "$PREVIOUS"; }; then
    warn "Could not keep a copy of the version from before."
  fi
}

reload() {
  systemctl daemon-reload
  # Only reload the rules. "udevadm trigger" would replay the devices.
  udevadm control --reload-rules || warn "Could not reload the udev rules. They apply after a restart of the computer."
}

# restore_old puts every file back that it can. NOT_RESTORED names the others.
restore_old() {
  local to mode
  NOT_RESTORED=""
  while read -r to mode; do
    if cmp -s "$TMP/old/${to##*/}" "$to"; then
      continue # not replaced yet, or the same in both versions
    elif [ -e "$TMP/old/${to##*/}" ]; then
      put_file "$TMP/old/${to##*/}" "$to" "$mode" || NOT_RESTORED="$NOT_RESTORED $to"
    else
      rm -f "$to" "$to.new" || NOT_RESTORED="$NOT_RESTORED $to"
    fi
  done <<END
$BIN 755
$UNIT 644
$RULE 644
END
  reload || warn "systemd could not be told about the files."
  [ -z "$NOT_RESTORED" ]
}

# put_back undoes this run, and says so only if that worked.
put_back() {
  if restore_old; then
    warn "The program files are as they were before this run."
    return 0
  fi
  KEEP_TMP=1
  warn ""
  warn "NOT everything could be put back. These files are not as before:"
  warn " $NOT_RESTORED"
  warn "Each is complete: it is the old file or the new one, not a part of one."
  warn "The files from before are in $TMP/old until the computer restarts."
  warn "To repair: see why files cannot be written (a full disk? run: df -h),"
  warn "make room, and run the install command again. Do not restart the computer"
  warn "before that."
  return 1
}

# shellcheck disable=SC2317 # called by the trap
on_exit() {
  local status=$?
  set +e
  if [ "$CHANGED" = 1 ]; then put_back; fi
  # The new version stays but was not seen to be up: keep the old one.
  if [ "$UNVERIFIED" = 1 ]; then save_previous; fi
  if [ -n "$TMP" ] && [ "$KEEP_TMP" = 0 ]; then rm -rf "$TMP"; fi
  exit "$status"
}

ensure_user() {
  if ! id printherd >/dev/null 2>&1; then
    useradd --system --no-create-home --shell /usr/sbin/nologin --user-group printherd
  fi
  usermod -aG dialout printherd # the group that may use USB serial ports
}

# wait_until_up gives the service 30 seconds to run and to answer.
wait_until_up() {
  local tries=0 steady=0 end=$((SECONDS + 30)) http=1
  listen_address || http=0
  if [ "$http" = 0 ]; then
    say "Cannot work out the web address from the service's command,"
    say "so only the service itself is checked, not the web page."
  fi
  while [ "$tries" -lt 30 ] && [ "$SECONDS" -le "$end" ]; do
    if [ "$(systemctl show -p ActiveState --value printherd)" = active ]; then
      steady=$((steady + 1))
      if [ "$http" = 1 ]; then
        # Any HTTP answer will do.
        if curl -s -o /dev/null --noproxy '*' --max-time 3 "http://$HOST:$PORT/login"; then
          return 0
        fi
      elif [ "$steady" -ge 10 ]; then
        # A program that crashes is restarted after 3 s: 10 s in a row is up.
        return 0
      fi
    else
      steady=0
    fi
    tries=$((tries + 1))
    sleep 1
  done
  return 1
}

show_log() {
  warn ""
  warn "The last lines of the log:"
  journalctl -u printherd -n 20 --no-pager -o cat >&2 || true
}

failed_start() {
  local busy
  show_log
  if [ "$UPDATE" = 0 ]; then
    die "printherd $NEW was installed, but it did not start or does not answer.
It may keep trying to start. To stop it: sudo systemctl disable --now printherd"
  fi
  # It may be running all the same, and a print may have been started.
  busy=$(busy_path)
  if [ -s "$busy" ] || list_unknown "$busy"; then
    warn "printherd $NEW is installed and printers may be busy, so the old version"
    warn "is not put back now."
    refuse_if_listed "$busy"
  fi
  warn ""
  warn "printherd $NEW did not start or does not answer. Putting the old version back."
  if ! put_back; then
    UNVERIFIED=0
    die "The update failed, and the old version is not back."
  fi
  UNVERIFIED=0 # the old version is in its place again
  systemctl reset-failed printherd 2>/dev/null || true
  systemctl restart printherd || true
  if wait_until_up; then
    die "The update failed. The old version is back and running."
  fi
  show_log
  die "The update failed. The old files are back, but printherd does not answer."
}

# ---- what to tell the person ----

report() {
  local devices name address invocation code="" suffix=""
  say ""
  say "printherd $NEW is installed and running."
  say ""
  devices=$(prusa_devices)
  if [ -n "$devices" ]; then
    say "Printers found on USB:"
    while read -r name; do say "  $name"; done <<<"$devices"
  else
    say "No printer was found on USB. Check:"
    say "  - Is the printer switched on?"
    say "  - Is it a data cable? Some cables can only charge."
    say "  - Do not use a cable or adapter that blocks the 5 V line. The MK3's"
    say "    USB chip is powered from the cable."
  fi

  if listen_address && [ "$PORT" != 80 ]; then suffix=":$PORT"; fi
  say ""
  say "Address of the dashboard:"
  name=$(hostname)
  say "  http://${name%%.*}.local$suffix"
  # Not loopback, and not the networks that Docker makes.
  ip -o -4 addr show 2>/dev/null |
    awk '$2 !~ /^(lo|docker|veth|br-)/ && $3 == "inet" { split($4, a, "/"); print a[1] }' |
    while read -r address; do say "  http://$address$suffix"; done || true
  say "The .local address does not work on every Windows computer."

  # The program writes a setup code to its log while there is no password.
  invocation=$(systemctl show -p InvocationID --value printherd) || invocation=""
  if [ -n "$invocation" ]; then
    code=$(journalctl "_SYSTEMD_INVOCATION_ID=$invocation" --no-pager -o cat 2>/dev/null |
      grep -o 'setup_code=[A-Z0-9-]*' | tail -n 1) || code=""
  fi
  if [ -n "$code" ]; then
    say ""
    say "Setup code: ${code#setup_code=}"
    say "It changes each time printherd starts."
  fi
  say ""
  # There is a setup code only while no password is set.
  if [ -n "$code" ]; then
    say "Open the address in a browser. The setup page takes it from there."
  else
    say "Open the address in a browser."
  fi
}

# ---- install and uninstall ----

install_printherd() {
  if [ -z "$FROM" ] && ! filled; then
    die "This copy of the script has no version in it. Get install.sh from
$REPO_URL/releases, or use --from FILE."
  fi
  check_system
  check_debian
  check_commands flock systemctl journalctl useradd usermod udevadm ss curl tar sha256sum awk sed grep cmp df mktemp hostname
  take_lock
  check_arch
  check_disk
  check_old_program
  check_port
  check_printers starting # ask early, before the download

  TMP=$(mktemp -d)
  get_package
  check_not_older
  UPDATE=0
  if [ -e "$BIN" ] && [ -e "$UNIT" ]; then UPDATE=1; fi

  # From here on, a lost SSH connection must not stop the script half way.
  trap '' HUP
  say "Installing printherd $NEW."
  ensure_user
  keep_old
  CHANGED=1
  put_file "$PKG/printherd" "$BIN" 755
  put_file "$PKG/deploy/printherd.service" "$UNIT" 644
  put_file "$PKG/deploy/70-printherd.rules" "$RULE" 644
  reload

  # Again, before the restart: a print may have started since.
  check_printers starting
  # Only now: a refusal above must not leave the service enabled.
  systemctl enable printherd
  # An old list must not outlive the program that wrote it.
  rm -f "$(busy_path)"
  CHANGED=0
  UNVERIFIED=1
  systemctl reset-failed printherd 2>/dev/null || true
  systemctl restart printherd || true
  if ! wait_until_up; then failed_start; fi
  UNVERIFIED=0
  save_previous
  report
}

uninstall_printherd() {
  check_system
  check_commands flock systemctl udevadm
  take_lock
  check_printers
  if [ "$PURGE" = 1 ]; then
    open_tty || die "--purge asks you to confirm, and there is no terminal. Nothing was changed."
    ask "--purge deletes /var/lib/printherd: the settings, the history and the G-code
files in it. This cannot be undone. Type delete to confirm:"
    [ "$ANSWER" = delete ] || die "Not confirmed. Nothing was changed."
  fi
  check_printers # again, directly before the service stops

  trap '' HUP
  if is_running printherd; then systemctl stop printherd; fi
  if [ -e "$UNIT" ]; then systemctl disable printherd; fi
  rm -f "$BIN" "$UNIT" "$RULE"
  rm -rf "$PREVIOUS"
  rmdir "${PREVIOUS%/*}" 2>/dev/null || true
  reload

  say ""
  say "printherd is removed."
  if [ "$PURGE" = 1 ]; then
    # --one-file-system: never delete what a share or another disk holds.
    rm -rf --one-file-system "$DATA"
    if id printherd >/dev/null 2>&1; then userdel printherd || warn "Could not remove the user printherd."; fi
    say "/var/lib/printherd is deleted."
  else
    say "Kept: the settings and G-code in /var/lib/printherd, and the user printherd."
  fi
  if [ -d "$DROPINS" ]; then
    say "Kept: your changes to the service in /etc/systemd/system/printherd.service.d"
  fi
}

main() {
  export LC_ALL=C
  umask 022
  setup
  parse_args "$@"
  trap on_exit EXIT
  if [ "$UNINSTALL" = 1 ]; then
    uninstall_printherd
  else
    install_printherd
  fi
}

{ main "$@"; }
