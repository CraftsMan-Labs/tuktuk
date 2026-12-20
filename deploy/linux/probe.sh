#!/bin/sh
# Run the sandbox checks in throwaway system services, never in the live service.
set -eu

if [ "$#" -ne 1 ] || [ ! -f "$1" ] || [ "$(id -u)" != 0 ]; then
    echo 'usage: sudo sh deploy/linux/probe.sh /path/to/statically-built-probe' >&2
    exit 2
fi
if [ "$(id -u tuktuk)" = 0 ]; then
    echo 'the tuktuk account must not be root' >&2
    exit 2
fi
sources=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
fixture=
work=
host_temp=
host_pid=
unit=
state=

cleanup() {
    if [ -n "$host_pid" ]; then
        kill "$host_pid" 2>/dev/null || :
        wait "$host_pid" 2>/dev/null || :
        host_pid=
    fi
    if [ -n "$unit" ]; then
        systemctl stop "$unit" >/dev/null 2>&1 || :
        systemctl reset-failed "$unit" >/dev/null 2>&1 || :
        rm -rf -- "/run/systemd/system/$unit" "/run/systemd/system/$unit.d" "/var/lib/$state"
        systemctl daemon-reload
        unit=
    fi
}
finish() {
    cleanup
    for dir in "$work" "$fixture" "$host_temp"; do
        [ -z "$dir" ] || rm -rf -- "$dir"
    done
}
trap finish EXIT
trap 'exit 1' HUP INT TERM

work=$(mktemp -d /run/tuktuk-probe.XXXXXXXX)
fixture=$(mktemp -d /usr/local/share/tuktuk-probe.XXXXXXXX)
host_temp=$(mktemp -d /tmp/tuktuk-probe.XXXXXXXX)
chmod 0755 "$fixture" "$host_temp"
mkdir -m 0777 "$fixture/write-target"
printf 'synthetic fixture\n' >"$host_temp/fixture"
chmod 0644 "$host_temp/fixture"
install -m 0755 -- "$1" "$fixture/probe"
# Read PID 1's namespace, not the caller's potentially private namespace.
host_ns=$(readlink /proc/1/ns/net)
if [ "$host_ns" != "$(readlink /proc/self/ns/net)" ]; then
    echo 'run the probes from the system manager network namespace' >&2
    exit 2
fi

wait_for_file() {
    n=0
    while [ ! -s "$1" ] && [ "$n" -lt 50 ]; do
        sleep 0.1
        n=$((n+1))
    done
    [ -s "$1" ]
}

for profile in restricted air-gapped; do
    rm -f -- "$work/host-address"
    "$fixture/probe" serve "$work/host-address" &
    host_pid=$!
    wait_for_file "$work/host-address"
    read -r host_addr <"$work/host-address"

    # Reserve a unique unit name and state directory; do not alter live units.
    name=tuktuk-probe-${work##*.}-$profile
    if [ -e "/run/systemd/system/$name.service" ] || [ -e "/var/lib/$name" ]; then
        echo 'probe name collision' >&2
        exit 1
    fi
    unit=$name.service
    state=$name
    install -m 0644 -- "$sources/tuktuk-$profile.service" "/run/systemd/system/$unit"
    mkdir -- "/run/systemd/system/$unit.d"
    cat >"/run/systemd/system/$unit.d/probe.conf" <<EOF
[Service]
Environment=TUKTUK_HOME=/var/lib/$state
StateDirectory=
StateDirectory=$state
BindPaths=
BindPaths=/var/lib/$state
ExecPaths=
ExecPaths=$fixture/probe
ExecStart=
ExecStart=$fixture/probe check $host_ns $host_addr $fixture/write-target $host_temp/fixture
RuntimeMaxSec=20s
EOF
    if ! systemctl start "$unit" || ! wait_for_file "/var/lib/$state/probe-address"; then
        journalctl -q --no-pager -n 20 -u "$unit" >&2
        exit 1
    fi
    if [ "$(systemctl show -p TimeoutStopUSec --value "$unit")" != 30s ] ||
       [ "$(systemctl show -p KillMode --value "$unit")" != control-group ]; then
        printf 'unexpected stop policy for %s\n' "$unit" >&2
        exit 1
    fi
    pid=$(systemctl show -p MainPID --value "$unit")
    read -r address <"/var/lib/$state/probe-address"
    nsenter --target "$pid" --net -- runuser -u tuktuk -- "$fixture/probe" client "$address"
    printf 'PASS %s: descendant checks and local listener reply\n' "$profile"
    cleanup
done
