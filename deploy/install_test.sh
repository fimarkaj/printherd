#!/usr/bin/env bash
# Tests for install.sh. They need neither root nor systemd: fake systemctl,
# id, curl and so on come first in PATH, and the script works in a temporary
# folder instead of "/" (PRINTHERD_INSTALL_TEST_ROOT).
#
#   bash deploy/install_test.sh [NAME-PATTERN]
#
# INSTALLER=path tests another copy of the script, to see a test fail.
#
# The tests are called by name, which older shellcheck versions take for
# code that never runs.
# shellcheck disable=SC2317
set -u

HERE=$(cd "$(dirname "$0")" && pwd)
INSTALLER=${INSTALLER:-$HERE/install.sh}
WORK=$(mktemp -d)
trap 'rm -rf "$WORK"' EXIT

REAL_DPKG=$(command -v dpkg) || {
  echo "these tests need dpkg, for --compare-versions"
  exit 1
}
REAL_DF=$(command -v df)
REAL_CP=$(command -v cp)
command -v flock >/dev/null || {
  echo "these tests need flock"
  exit 1
}
export REAL_DPKG REAL_DF REAL_CP

SECRET=APIKEY-THAT-MUST-NEVER-BE-PRINTED

# ---- fake commands ----

FAKES=$WORK/fakes
mkdir "$FAKES"

fake() { # fake NAME <<script
  {
    echo '#!/usr/bin/env bash'
    # Every call is recorded, so a test can say what was never run.
    echo "echo \"$1 \$*\" >>\"\$S/calls\""
    cat
  } >"$FAKES/$1"
  chmod +x "$FAKES/$1"
}

fake id <<'END'
case "$*" in
  -u) cat "$S/uid" ;;
  printherd) [ -e "$S/user" ] ;;
  *) exit 1 ;;
esac
END

fake dpkg <<'END'
case $1 in
  --print-architecture) cat "$S/arch" ;;
  *) exec "$REAL_DPKG" "$@" ;;
esac
END

fake systemctl <<'END'
R=$PRINTHERD_INSTALL_TEST_ROOT
unit=$R/etc/systemd/system/printherd.service
state() { cat "$S/state_$1" 2>/dev/null || echo inactive; }
exec_start() {
  [ -e "$unit" ] || return 0
  cat "$unit" "$unit.d"/*.conf 2>/dev/null | sed -n 's/^ExecStart=\(..*\)/\1/p' | tail -n 1
}
case $1 in
  show)
    case $3 in
      ActiveState) state "$5" ;;
      ExecStart)
        line=$(exec_start)
        [ -z "$line" ] || echo "{ path=${line%% *} ; argv[]=$line ; ignore_errors=no ; start_time=[n/a] ; pid=0 }"
        ;;
      InvocationID) echo 0123456789abcdef ;;
    esac
    ;;
  daemon-reload)
    if [ -e "$S/full_on_reload" ]; then cp "$S/full_on_reload" "$S/disk_full"; fi
    # Something that happens between the two looks at the printers.
    if [ -e "$S/busy_on_reload" ]; then cp "$S/busy_on_reload" "$R/run/printherd/busy"; fi
    if [ -e "$S/plug_on_reload" ]; then
      mkdir -p "$R/dev/serial/by-id"
      : >"$R/dev/serial/by-id/usb-Prusa_late"
    fi
    ;;
  enable)
    mkdir -p "$R/etc/systemd/system/multi-user.target.wants"
    ln -sf "$unit" "$R/etc/systemd/system/multi-user.target.wants/printherd.service"
    ;;
  disable) rm -f "$R/etc/systemd/system/multi-user.target.wants/printherd.service" ;;
  restart)
    if grep -q BROKEN "$R/usr/local/bin/printherd"; then
      echo failed >"$S/state_printherd"
      echo 'level=ERROR msg="exit" err="this version is broken"' >"$S/journal"
      exit 1
    fi
    echo active >"$S/state_printherd"
    mkdir -p "$R/run/printherd" "$R/var/lib/printherd"
    : >"$R/run/printherd/busy"
    conf=$R/var/lib/printherd/config.json
    [ -e "$conf" ] || printf '{"api_key":"%s","password_hash":""}\n' "$SECRET" >"$conf"
    echo 'level=INFO msg="printherd starting"' >"$S/journal"
    [ -e "$S/password_set" ] || echo 'level=WARN msg="no admin password yet" setup_code=ABCD-2345' >>"$S/journal"
    ;;
  stop)
    echo inactive >"$S/state_printherd"
    rm -f "$R/run/printherd/busy"
    ;;
esac
exit 0
END

fake journalctl <<'END'
cat "$S/journal" 2>/dev/null
exit 0
END

fake useradd <<'END'
touch "$S/user"
END
fake userdel <<'END'
rm -f "$S/user"
END
fake usermod <<'END'
exit 0
END
fake udevadm <<'END'
exit 0
END

fake ss <<'END'
args="$*"
want=${args##*:}
if [ -e "$S/port_owner" ]; then
  read -r port name <"$S/port_owner"
elif [ "$(cat "$S/state_printherd" 2>/dev/null)" = active ]; then
  port=$(cat "$S/our_port") name=printherd
else
  exit 0
fi
if [ "$port" = "$want" ]; then
  echo "LISTEN 0 4096 *:$port *:* users:((\"$name\",pid=42,fd=3))"
fi
END

fake curl <<'END'
out="" url=""
while [ $# -gt 0 ]; do
  case $1 in
    -o) out=$2; shift ;;
    http://* | https://*) url=$1 ;;
  esac
  shift
done
case $url in
  https://*)
    [ -e "$S/served_package" ] || { echo "curl: (22) 404" >&2; exit 22; }
    cp "$S/served_package" "$out"
    ;;
  *)
    [ "$(cat "$S/state_printherd" 2>/dev/null)" = active ] || exit 7
    if [ -e "$S/http_dead" ] && grep -q SILENT "$PRINTHERD_INSTALL_TEST_ROOT/usr/local/bin/printherd"; then exit 7; fi
    ;;
esac
END

fake hostname <<'END'
echo farmpi.lan
END
fake ip <<'END'
cat <<OUT
1: lo    inet 127.0.0.1/8 scope host lo
2: eth0    inet 192.0.2.20/24 brd 192.0.2.255 scope global eth0
3: wlan0    inet 192.0.2.21/24 scope global wlan0
4: docker0    inet 172.17.0.1/16 scope global docker0
5: veth12ab    inet 169.254.7.7/16 scope global veth12ab
OUT
END
fake df <<'END'
if [ -e "$S/df_free" ]; then
  printf 'Filesystem 1024-blocks Used Available Capacity Mounted\nx 1 1 %s 1%% /\n' "$(cat "$S/df_free")"
else
  exec "$REAL_DF" "$@"
fi
END
fake sleep <<'END'
exit 0
END
# cp as on a full disk: part of the file is written, then it fails. The file
# disk_full holds a pattern for the destinations that fail.
fake cp <<'END'
dest=${*: -1}
if [ -e "$S/disk_full" ] && [[ $dest == $(cat "$S/disk_full") ]]; then
  head -c 7 "$1" >"$dest"
  echo "cp: error writing '$dest': No space left on device" >&2
  exit 1
fi
exec "$REAL_CP" "$@"
END

# ---- packages ----

PKGS=$WORK/packages
mkdir "$PKGS"

# make_package VERSION ARCH [MARK]: a package whose "program" is a script. A
# MARK of BROKEN does not start; SILENT starts and does not answer.
make_package() {
  local name="printherd_${1}_linux_$2" dir
  dir=$(mktemp -d "$WORK/pkg.XXXXXX")
  mkdir -p "$dir/$name/deploy"
  printf '#!/bin/sh\n# %s %s\necho "printherd %s"\n' "$2" "${3:-}" "$1" >"$dir/$name/printherd"
  chmod +x "$dir/$name/printherd"
  local file
  for file in printherd.service 70-printherd.rules; do
    { cat "$HERE/$file"; echo "# from $1"; } >"$dir/$name/deploy/$file"
  done
  tar -C "$dir" -czf "$PKGS/${3:-}$name.tar.gz" "$name"
  rm -rf "$dir"
  echo "$PKGS/${3:-}$name.tar.gz"
}

V1=$(make_package v0.1.0 arm64)
V2=$(make_package v0.2.0 arm64)
make_package v0.2.0 amd64 >/dev/null
V2RC=$(make_package v0.2.0-rc.1 arm64)
BROKEN=$(make_package v0.3.0 arm64 BROKEN)
SILENT=$(make_package v0.3.0 arm64 SILENT)

FILLED=$WORK/filled.sh
bash "$HERE/fill-installer.sh" v0.2.0 "$PKGS" "$FILLED" || exit 1

# ---- the world of one test ----

new_world() {
  W=$(mktemp -d "$WORK/world.XXXXXX")
  R=$W/root
  S=$W/state
  mkdir -p "$R/run/systemd/system" "$R/etc" "$R/dev" "$R/var/lib" "$R/usr/local" "$S" "$W/tmp"
  echo 0 >"$S/uid"
  echo arm64 >"$S/arch"
  echo 80 >"$S/our_port"
  : >"$S/calls"
}

# run [-s SCRIPT] ARGS... runs the installer; OUT and STATUS hold the result.
run() {
  local script=$INSTALLER
  if [ "${1:-}" = -s ]; then
    script=$2
    shift 2
  fi
  : >"$S/calls"
  OUT=$(PATH="$FAKES:$PATH" PRINTHERD_INSTALL_TEST_ROOT="$R" S="$S" SECRET="$SECRET" TMPDIR="$W/tmp" \
    bash "$script" "$@" 2>&1 </dev/null)
  STATUS=$?
  case $OUT in
    *"$SECRET"*) bad "the API key was printed" ;;
  esac
  [ -n "${MAY_KEEP:-}" ] || [ -z "$(ls -A "$W/tmp")" ] || bad "temporary files left behind: $(ls -A "$W/tmp")"
}

# installed VERSION-PACKAGE: a finished earlier install, service running.
installed() {
  run --from "$1"
  [ "$STATUS" = 0 ] || bad "setting up: install failed: $OUT"
}

busy() { printf '%b' "$1" >"$R/run/printherd/busy"; }
tty_says() { printf '%s\n' "$1" >"$R/dev/tty"; }
printer_plugged_in() {
  mkdir -p "$R/dev/serial/by-id"
  : >"$R/dev/serial/by-id/usb-Prusa_Research__prusa3d.com__Original_Prusa_i3_MK3_CZPX0001-if00"
}

# tree is every file below the test root with its content, without what the
# tests themselves write.
tree() {
  (cd "$R" && find . ! -path './dev/*' ! -name printherd-install.lock | sort &&
    find . -type f ! -path './dev/*' ! -name printherd-install.lock -exec sha256sum {} + | sort)
}

FAILED=0
CURRENT=""
bad() {
  echo "  FAIL $CURRENT: $*"
  FAILED=1
}
ok_status() { [ "$STATUS" = 0 ] || bad "exit $STATUS, want 0: $OUT"; }
fails() { [ "$STATUS" != 0 ] || bad "exit 0, want a failure: $OUT"; }
says() { grep -qF -- "$1" <<<"$OUT" || bad "output does not say '$1': $OUT"; }
says_not() { ! grep -qF -- "$1" <<<"$OUT" || bad "output says '$1': $OUT"; }
called() { grep -q -- "$1" "$S/calls" || bad "never ran: $1"; }
not_called() { ! grep -q -- "$1" "$S/calls" || bad "ran: $(grep -- "$1" "$S/calls")"; }
same() { [ "$1" = "$2" ] || bad "$3"; }
untouched() { # untouched TREE-BEFORE
  same "$1" "$(tree)" "files changed"
  not_called '^systemctl \(restart\|stop\|start\|enable\|disable\)'
  not_called '^\(useradd\|usermod\|userdel\)'
}
program() { "$R/usr/local/bin/printherd" -version 2>/dev/null; }
# is_from VERSION FILE: an installed or kept unit or rule is that version's.
is_from() { [ "$(tail -n 1 "$2" 2>/dev/null)" = "# from $1" ] || bad "$2 is not from $1"; }
# previous_is VERSION: program, unit and rule kept are all that version's.
previous_is() {
  local dir=$R/usr/local/lib/printherd/previous
  same "$("$dir/printherd" -version 2>/dev/null)" "printherd $1" "previous program is not $1"
  is_from "$1" "$dir/printherd.service"
  is_from "$1" "$dir/70-printherd.rules"
}
link_is_there() { [ -L "$R/etc/systemd/system/multi-user.target.wants/printherd.service" ]; }

# ---- tests ----

test_32_bit() {
  new_world
  echo armhf >"$S/arch"
  local before
  before=$(tree)
  run --from "$V1"
  fails
  says "This is a 32-bit system. Write the card again with Raspberry Pi OS Lite (64-bit)."
  untouched "$before"
}

test_not_root() {
  new_world
  echo 1000 >"$S/uid"
  local before
  before=$(tree)
  run --from "$V1"
  fails
  says "Run this as root"
  untouched "$before"
  run --uninstall
  fails
  says "Run this as root"
}

test_no_systemd() {
  new_world
  rmdir "$R/run/systemd/system"
  run --from "$V1"
  fails
  says "systemd"
  not_called '^systemctl'
}

test_little_disk_space() {
  new_world
  echo 500 >"$S/df_free"
  local before
  before=$(tree)
  run --from "$V1"
  fails
  says "Not enough disk space"
  untouched "$before"
}

test_download_and_install() {
  new_world
  cp "$V2" "$S/served_package"
  run -s "$FILLED"
  ok_status
  called "^curl --proto =https --proto-redir =https --tlsv1.2 .*--retry 3 .*releases/download/v0.2.0/printherd_v0.2.0_linux_arm64.tar.gz"
  same "$(program)" "printherd v0.2.0" "wrong program installed"
}

test_wrong_checksum() {
  new_world
  cp "$V1" "$S/served_package"
  local before
  before=$(tree)
  run -s "$FILLED"
  fails
  says "checksum"
  untouched "$before"
  # --from with a filled-in script is checked the same way.
  run -s "$FILLED" --from "$V1"
  fails
  says "checksum"
  untouched "$before"
  run -s "$FILLED" --from "$V2"
  ok_status
}

test_download_fails() {
  new_world
  local before
  before=$(tree)
  run -s "$FILLED"
  fails
  says "The download failed"
  untouched "$before"
}

test_first_install() {
  new_world
  run --from "$V1"
  ok_status
  same "$(program)" "printherd v0.1.0" "program not installed"
  is_from v0.1.0 "$R/etc/systemd/system/printherd.service"
  is_from v0.1.0 "$R/etc/udev/rules.d/70-printherd.rules"
  link_is_there || bad "not enabled"
  called "^useradd --system --no-create-home --shell /usr/sbin/nologin --user-group printherd"
  called "^usermod -aG dialout printherd"
  called "^systemctl daemon-reload"
  called "^systemctl enable printherd"
  called "^systemctl restart printherd"
  called "^udevadm control --reload-rules"
  not_called "^udevadm trigger"
  says "printherd v0.1.0 is installed and running."
  says "No printer was found on USB"
  says "5 V line"
  says "http://farmpi.local"
  says "http://192.0.2.20"
  says "http://192.0.2.21"
  says_not "172.17.0.1"
  says_not "169.254.7.7"
  says_not "http://127."
  says "Windows"
  says "Setup code: ABCD-2345"
  same "$(tail -n 1 <<<"$OUT")" "Open the address in a browser. The setup page takes it from there." "wrong last line: $OUT"
}

test_second_run_keeps_settings() {
  new_world
  installed "$V1"
  touch "$S/password_set"
  printf '{"api_key":"%s",  "printers": {"x":"7"}}' "$SECRET" >"$R/var/lib/printherd/config.json"
  mkdir -p "$R/var/lib/printherd/library" "$R/etc/systemd/system/printherd.service.d"
  echo "G28" >"$R/var/lib/printherd/library/a.gcode"
  printf '[Service]\nNice=1\n' >"$R/etc/systemd/system/printherd.service.d/my.conf"
  local before
  before=$(cd "$R" && sha256sum var/lib/printherd/config.json var/lib/printherd/library/a.gcode etc/systemd/system/printherd.service.d/my.conf)
  run --from "$V2"
  ok_status
  same "$before" "$(cd "$R" && sha256sum var/lib/printherd/config.json var/lib/printherd/library/a.gcode etc/systemd/system/printherd.service.d/my.conf)" "settings, G-code or drop-in changed"
  same "$(program)" "printherd v0.2.0" "not updated"
  previous_is v0.1.0
  not_called "^useradd"
  says_not "Setup code"
  says_not "setup page"
  same "$(tail -n 1 <<<"$OUT")" "Open the address in a browser." "wrong last line: $OUT"
  # The same version again keeps the older one as previous.
  run --from "$V2"
  ok_status
  previous_is v0.1.0
}

test_busy_printer_refuses() {
  new_world
  installed "$V1"
  busy '7\tprinting\nP 2\tpaused\n'
  local before args
  before=$(tree)
  for args in "" "--yes"; do
    tty_says y
    # shellcheck disable=SC2086
    run --from "$V2" $args
    fails
    says "7: printing"
    says "P 2: paused"
    untouched "$before"
  done
}

test_busy_between_checks() {
  new_world
  installed "$V1"
  printf '7\tsd_printing\n' >"$S/busy_on_reload"
  local before
  before=$(tree)
  run --from "$V2"
  fails
  says "7: sd_printing"
  not_called "^systemctl restart"
  not_called "^systemctl enable"
  called "^systemctl daemon-reload"
  same "$(program)" "printherd v0.1.0" "the old program is not back"
  is_from v0.1.0 "$R/etc/systemd/system/printherd.service"
  [ ! -e "$R/usr/local/bin/printherd.new" ] || bad "left a .new file"
}

# A printer is plugged in while a first install is under way.
test_refused_first_install_leaves_no_link() {
  new_world
  touch "$S/plug_on_reload"
  run --from "$V1" # no terminal to ask on
  fails
  says "Prusa printers are connected"
  link_is_there && bad "the enable link is left"
  not_called "^systemctl \(enable\|restart\)"
  [ ! -e "$R/etc/systemd/system/printherd.service" ] || bad "unit left"
  [ ! -e "$R/usr/local/bin/printherd" ] || bad "program left"
}

test_no_dpkg() {
  new_world
  # A PATH with everything but dpkg, real or fake.
  local path=$W/nodpkg dir file
  mkdir "$path"
  for dir in "$FAKES" /usr/bin /bin /usr/sbin /sbin; do
    for file in "$dir"/*; do
      [ "${file##*/}" = dpkg ] || [ -e "$path/${file##*/}" ] || ln -s "$file" "$path/${file##*/}"
    done
  done
  local before
  before=$(tree)
  OUT=$(PATH="$path" PRINTHERD_INSTALL_TEST_ROOT="$R" S="$S" TMPDIR="$W/tmp" bash "$INSTALLER" --from "$V1" 2>&1 </dev/null)
  STATUS=$?
  fails
  says "Debian-based"
  says "no dpkg command"
  untouched "$before"
}

test_failed_update_keeps_previous() {
  new_world
  installed "$V1"
  run --from "$V2"
  ok_status
  run --from "$BROKEN"
  fails
  same "$(program)" "printherd v0.2.0" "not rolled back"
  previous_is v0.1.0
}

test_first_failed_update_makes_no_previous() {
  new_world
  installed "$V1"
  run --from "$BROKEN"
  fails
  [ ! -e "$R/usr/local/lib/printherd/previous" ] || bad "previous holds the installed version"
}

test_no_busy_file() {
  new_world
  installed "$V1"
  rm "$R/run/printherd/busy"
  local before
  before=$(tree)
  run --from "$V2" # no terminal
  fails
  says "no terminal"
  says "--yes"
  untouched "$before"
  tty_says ""
  run --from "$V2" # enter alone is No
  fails
  untouched "$before"
  tty_says n
  run --from "$V2"
  fails
  untouched "$before"
  tty_says y
  run --from "$V2"
  ok_status
  grep -q "Is every printer idle" "$R/dev/tty" || bad "did not ask on the terminal"
  rm "$R/run/printherd/busy" "$R/dev/tty"
  run --from "$V2" --yes
  ok_status
  called "^systemctl restart"
}

test_drop_in_staging_dir() {
  new_world
  installed "$V1"
  mkdir -p "$R/etc/systemd/system/printherd.service.d" "$R/run/other"
  printf '[Service]\nExecStart=\nExecStart=/usr/local/bin/printherd -staging-dir=/run/other -listen :80\n' \
    >"$R/etc/systemd/system/printherd.service.d/s.conf"
  rm "$R/run/printherd/busy"
  printf '9\tprinting\n' >"$R/run/other/busy"
  run --from "$V2" --yes
  fails
  says "9: printing"
}

test_stopped_or_new_with_printers() {
  new_world
  printer_plugged_in
  local before
  before=$(tree)
  run --from "$V1"
  fails
  says "Prusa printers are connected"
  untouched "$before"
  run --from "$V1" --yes
  ok_status
  says "Printers found on USB"
  says "MK3_CZPX0001"
  # Stopped service: starting it opens the ports again.
  echo inactive >"$S/state_printherd"
  run --from "$V2"
  fails
  not_called "^systemctl restart"
  # And with nothing plugged in there is nothing to ask.
  rm -r "$R/dev/serial"
  run --from "$V2"
  ok_status
}

test_port_taken() {
  new_world
  echo "80 nginx" >"$S/port_owner"
  local before
  before=$(tree)
  run --from "$V1"
  fails
  says "Port 80 is used by another program: nginx."
  untouched "$before"
  # printherd started by hand, outside the service, is also in the way.
  echo "80 printherd" >"$S/port_owner"
  run --from "$V1"
  fails
  untouched "$before"
}

test_drop_in_listen_port() {
  new_world
  echo "80 nginx" >"$S/port_owner"
  mkdir -p "$R/etc/systemd/system/printherd.service.d"
  printf '[Service]\nExecStart=\nExecStart=/usr/local/bin/printherd -listen 0.0.0.0:8088\n' \
    >"$R/etc/systemd/system/printherd.service.d/port.conf"
  run --from "$V1"
  ok_status
  called "^curl .*http://127.0.0.1:8088/login"
  says "http://farmpi.local:8088"
  says "http://192.0.2.20:8088"
}

test_old_program_running() {
  new_world
  echo active >"$S/state_printfarm"
  local before
  before=$(tree)
  run --from "$V1" --yes
  fails
  says "docs/UPGRADE.md"
  untouched "$before"
}

test_new_version_does_not_start() {
  new_world
  installed "$V1"
  run --from "$BROKEN"
  fails
  says "this version is broken"
  says "old version is back and running"
  called "^journalctl -u printherd -n 20"
  same "$(program)" "printherd v0.1.0" "old program not restored"
  same "$(cat "$S/state_printherd")" active "old version not started"
}

test_new_version_does_not_answer() {
  new_world
  installed "$V1"
  touch "$S/http_dead"
  run --from "$SILENT"
  fails
  says "old version is back and running"
  same "$(program)" "printherd v0.1.0" "old program not restored"
}

test_silent_but_busy_is_left_alone() {
  new_world
  installed "$V1"
  touch "$S/http_dead"
  # A print starts while the script waits for the web page.
  cat >"$FAKES/sleep" <<'END'
#!/usr/bin/env bash
printf '3\tprinting\n' >"$PRINTHERD_INSTALL_TEST_ROOT/run/printherd/busy"
END
  run --from "$SILENT"
  printf '#!/usr/bin/env bash\nexit 0\n' >"$FAKES/sleep"
  fails
  says "3: printing"
  previous_is v0.1.0
  same "$(grep -c '^systemctl restart' "$S/calls")" 1 "restarted over a busy printer"
}

test_first_install_does_not_start() {
  new_world
  run --from "$BROKEN"
  fails
  says "this version is broken"
  says "systemctl disable --now printherd"
  says_not "is installed and running"
}

test_newer_installed() {
  new_world
  installed "$V2"
  local before
  before=$(tree)
  run --from "$V1" --yes
  fails
  says "v0.2.0, is newer than v0.1.0"
  untouched "$before"
  run --from "$V2RC"
  fails
  says "is newer"
  untouched "$before"
}

test_release_after_candidate() {
  new_world
  installed "$V2RC"
  run --from "$V2"
  ok_status
}

test_build_from_source_is_newer_than_its_tag() {
  new_world
  installed "$V1"
  printf '#!/bin/sh\necho "printherd v0.2.0-3-gabc1234"\n' >"$R/usr/local/bin/printherd"
  run --from "$V2"
  fails
  says "is newer"
  printf '#!/bin/sh\necho "printherd d03ef88"\n' >"$R/usr/local/bin/printherd"
  run --from "$V2"
  ok_status
  says "cannot be compared"
}

test_connection_lost_advice() {
  new_world
  installed "$V1"
  busy '2\tconnection_lost\n'
  run --from "$V2"
  fails
  says "Do not press Clear error or Restart while it is still printing"
  says "Wait until the printer has finished, then press Clear error."
}

test_busy_list_is_not_a_normal_file() {
  new_world
  installed "$V1"
  local before kind args
  echo secret-of-another-file >"$W/elsewhere"
  for kind in link empty-link dangling fifo dir; do
    rm -rf "$R/run/printherd/busy"
    : >"$W/empty"
    case $kind in
      link) ln -s "$W/elsewhere" "$R/run/printherd/busy" ;;
      empty-link) ln -s "$W/empty" "$R/run/printherd/busy" ;;
      dangling) ln -s "$W/nothing" "$R/run/printherd/busy" ;;
      fifo) mkfifo "$R/run/printherd/busy" ;;
      dir) mkdir "$R/run/printherd/busy" ;;
    esac
    before=$(tree)
    for args in "--from $V2 --yes" "--uninstall --yes"; do
      # shellcheck disable=SC2086
      run $args
      fails
      says "is not a normal file"
      says_not "secret-of-another-file"
      untouched "$before"
    done
  done
}

test_long_busy_list_is_cut() {
  new_world
  installed "$V1"
  local i
  for ((i = 0; i < 2000; i++)); do printf 'p%d\tprinting\n' "$i"; done >"$R/run/printherd/busy"
  run --from "$V2"
  fails
  says "p0: printing"
  says_not "p50: printing"
  [ "${#OUT}" -lt 3000 ] || bad "printed ${#OUT} characters"
}

test_second_installer_at_the_same_time() {
  new_world
  installed "$V1"
  local before args
  before=$(tree)
  exec 8>"$R/run/printherd-install.lock"
  flock -n 8 || bad "could not take the lock"
  for args in "--from $V2" "--uninstall"; do
    # shellcheck disable=SC2086
    run $args
    fails
    says "Another run of this script is working"
    untouched "$before"
  done
  exec 8>&-
  run --from "$V2"
  ok_status
}

# The disk fills after the new files are in place, and a print has started:
# putting the old files back fails too.
test_disk_full_while_putting_back() {
  new_world
  installed "$V1"
  printf '7\tprinting\n' >"$S/busy_on_reload"
  echo '*.new' >"$S/full_on_reload"
  MAY_KEEP=1 run --from "$V2" # it keeps the old files
  fails
  says "7: printing"
  says "NOT everything could be put back"
  says "/usr/local/bin/printherd"
  says "df -h"
  says_not "are as they were before"
  # Whole files, never a part of one.
  same "$(program)" "printherd v0.2.0" "the program was cut off"
  is_from v0.2.0 "$R/etc/systemd/system/printherd.service"
  [ ! -e "$R/usr/local/bin/printherd.new" ] || bad "left a .new file"
  local kept
  kept=$(sed -n 's/^The files from before are in \(.*\) until .*/\1/p' <<<"$OUT")
  same "$("$kept/printherd" -version 2>/dev/null)" "printherd v0.1.0" "the old program is not kept: $kept"
  rm -rf "${W:?}/tmp"/*
  # With room again, the same command repairs it.
  rm "$S/disk_full" "$S/full_on_reload" "$S/busy_on_reload"
  : >"$R/run/printherd/busy"
  run --from "$V2"
  ok_status
}

# The disk is full from the start: nothing changed, and it says so truly.
test_disk_full_while_installing() {
  new_world
  installed "$V1"
  echo '*/usr/local/bin/printherd.new' >"$S/disk_full"
  local before
  before=$(tree)
  run --from "$V2"
  fails
  says "No space left"
  says "are as they were before"
  says_not "NOT everything"
  not_called "^systemctl restart"
  same "$(program)" "printherd v0.1.0" "program changed"
  [ ! -e "$R/usr/local/bin/printherd.new" ] || bad "left a .new file"
}

test_uninstall_keeps_data() {
  new_world
  installed "$V1"
  mkdir -p "$R/etc/systemd/system/printherd.service.d"
  echo "[Service]" >"$R/etc/systemd/system/printherd.service.d/my.conf"
  local before
  before=$(sha256sum <"$R/var/lib/printherd/config.json")
  run --uninstall
  ok_status
  called "^systemctl stop printherd"
  called "^systemctl disable printherd"
  [ ! -e "$R/usr/local/bin/printherd" ] || bad "program still there"
  [ ! -e "$R/etc/systemd/system/printherd.service" ] || bad "unit still there"
  [ ! -e "$R/etc/udev/rules.d/70-printherd.rules" ] || bad "udev rule still there"
  same "$before" "$(sha256sum <"$R/var/lib/printherd/config.json")" "settings changed"
  [ -e "$R/etc/systemd/system/printherd.service.d/my.conf" ] || bad "drop-in removed"
  not_called "^userdel"
}

test_uninstall_while_busy() {
  new_world
  installed "$V1"
  busy '7\tneeds_attention\n'
  local before args
  before=$(tree)
  for args in "" "--yes" "--purge" "--purge --yes"; do
    tty_says delete
    # shellcheck disable=SC2086
    run --uninstall $args
    fails
    says "7: needs_attention"
    untouched "$before"
  done
}

test_uninstall_without_busy_file() {
  new_world
  installed "$V1"
  rm "$R/run/printherd/busy"
  local before
  before=$(tree)
  run --uninstall
  fails
  untouched "$before"
}

test_purge_needs_confirmation() {
  new_world
  installed "$V1"
  local before
  before=$(tree)
  run --uninstall --purge # no terminal
  fails
  untouched "$before"
  run --uninstall --purge --yes # --yes does not confirm it
  fails
  untouched "$before"
  tty_says y
  run --uninstall --purge
  fails
  says "Not confirmed"
  untouched "$before"
  run --purge
  fails
  untouched "$before"
  tty_says delete
  run --uninstall --purge
  ok_status
  [ ! -e "$R/var/lib/printherd" ] || bad "data still there"
  [ -d "$R/var/lib" ] || bad "deleted too much"
  called "^userdel printherd"
}

test_unfilled_placeholders() {
  new_world
  local before
  before=$(tree)
  run
  fails
  says "has no version in it"
  untouched "$before"
}

test_filled_script() {
  grep -qx '  VERSION="v0.2.0"' "$FILLED" || bad "version not filled in"
  ! grep -qE '__(VERSION|SHA256_ARM64|SHA256_AMD64)__' "$FILLED" || bad "placeholder left"
  ! bash "$HERE/fill-installer.sh" 0.2 "$PKGS" "$WORK/x.sh" >/dev/null 2>&1 || bad "accepted a bad version"
  ! bash "$HERE/fill-installer.sh" v9.9.9 "$PKGS" "$WORK/x.sh" >/dev/null 2>&1 || bad "accepted missing packages"
}

test_cut_off_download_does_nothing() {
  new_world
  local lines n size before
  before=$(tree)
  lines=$(wc -l <"$FILLED")
  size=$(wc -c <"$FILLED")
  : >"$S/calls"
  cut_run() { # the way "curl | sudo bash" runs it
    PATH="$FAKES:$PATH" PRINTHERD_INSTALL_TEST_ROOT="$R" S="$S" SECRET="$SECRET" TMPDIR="$W/tmp" bash >/dev/null 2>&1
  }
  # After every line but the last, and in the middle of lines.
  for ((n = 1; n < lines; n++)); do head -n "$n" "$FILLED" | cut_run; done
  for ((n = 97; n < size - 300; n += 397)); do head -c "$n" "$FILLED" | cut_run; done
  # Every cut in the last lines. Without its final newline the file is whole,
  # so the last cut to try is the one that takes the closing brace.
  for ((n = size - 300; n <= size - 2; n++)); do head -c "$n" "$FILLED" | cut_run; done
  [ "$(tail -n 1 "$FILLED")" = '{ main "$@"; }' ] || bad "the last line changed: look at the cuts again"
  [ ! -s "$S/calls" ] || bad "a cut script ran: $(head -n 3 "$S/calls")"
  same "$before" "$(tree)" "a cut script changed files"
}

test_help() {
  new_world
  run --help
  ok_status
  says "--uninstall"
  says "--purge"
  [ ! -s "$S/calls" ] || bad "--help ran something"
  run --nonsense
  fails
}

tests=$(declare -F | awk '$3 ~ /^test_/ { print $3 }')
count=0
for t in $tests; do
  [[ $t == *${1:-}* ]] || continue
  CURRENT=$t
  count=$((count + 1))
  "$t"
done
if [ "$FAILED" = 0 ]; then
  echo "ok: $count tests"
else
  echo "FAILED"
  exit 1
fi
