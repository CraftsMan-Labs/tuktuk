# Restricted TukTuk on Linux

Install one of these system services to run TukTuk and its descendants as a dedicated, unprivileged account. Use `restricted` to permit approved receivers in an isolated loopback network. Use `air-gapped` for local, model-free operation; that unit also denies socket calls that initiate connections or send datagrams to a destination. Both let an authorized operator reach the TukTuk listener from inside its network namespace.

## Install and start

Use a Linux x86-64 host with systemd 255 or later, systemd seccomp support, Linux mount, IPC and network namespaces, and cgroup v2 with the CPU, memory and process controllers enabled. The qualified release target is Go `linux/amd64` at `GOAMD64=v1`, with static linking (`CGO_ENABLED=0`). The units do not fetch anything.

From the repository root, create a dedicated system account named `tuktuk` with group `tuktuk` and no interactive shell. For example, on a host with `shadow-utils`:

```sh
sudo groupadd --system tuktuk
sudo useradd --system --gid tuktuk --no-create-home --home-dir /nonexistent \
  --shell /usr/sbin/nologin tuktuk
```

Use the trusted installer and independently approved key and digest from the [offline release procedure](../../release/README.md). Install the chosen unit as root. Change `profile` to `restricted` if the site permits loopback receivers.

```sh
profile=air-gapped
sudo install -d -o root -g root -m 0755 /usr/local/libexec
sudo /trusted/bin/tuktuk-release install \
  "$(cat /trusted/release/signing-public.hex)" \
  "$(cat /trusted/release/tuktuk.sha256)" \
  /media/release/tuktuk /media/release/tuktuk.sig /usr/local/libexec/tuktuk
sudo install -o root -g root -m 0644 "deploy/linux/tuktuk-$profile.service" \
  "/etc/systemd/system/tuktuk-$profile.service"
sudo systemctl daemon-reload
sudo systemctl start "tuktuk-$profile.service"
```

The unit sets `TUKTUK_PROFILE` and creates its own mode-`0700` state directory, `/var/lib/tuktuk-$profile`. Put only that installation's approved configuration and plans there. Keep the unit, binary and their parent directories root-controlled; keep service state owned by `tuktuk:tuktuk` and configuration files mode `0600`. Stop the old unit before switching profiles. Do not copy secrets, receiver grants or retained data into the other profile by default.

Stop the service with `sudo systemctl stop "tuktuk-$profile.service"`. On `SIGTERM`, TukTuk stops admitting work, cancels service-owned I/O where possible, and drains admitted work before releasing the home lock. Closing a browser does not stop a run. Systemd allows up to 30 seconds before forcing the service cgroup to stop; that is a crash fallback, not a guarantee that storage I/O or a worker has finished. After a forced stop, start normally and reconcile any uncertain effects before retrying them.

### Use the CLI

The host's `127.0.0.1` and the service's `127.0.0.1` are different. Enter only the service's network namespace, then drop to `tuktuk` before running the CLI. This is an administrative operation. Run it from a directory the service account can access and use absolute paths for approved local inputs.

```sh
unit="tuktuk-$profile.service"
pid=$(systemctl show --property=MainPID --value "$unit")
test "$pid" -gt 1 && sudo nsenter --target "$pid" --net -- \
  runuser -u tuktuk -- env TUKTUK_HOME="/var/lib/tuktuk-$profile" \
  TUKTUK_PROFILE="$profile" /usr/local/libexec/tuktuk web
```

`web` prints the listener URL and login code. Instead, pass a CLI subcommand such as `run <plan-id> /absolute/path/input.json` to operate without a browser. The browser on the host cannot use the printed URL directly. This setup does not install a proxy or browser bridge; do not expose the listener on a host interface. The CLI is a trusted operator process outside the service's mount and syscall sandbox. Do not give untrusted users namespace access or run untrusted programs as `tuktuk`.

### Add a restricted receiver

Without further setup, neither unit can reach anything listening on the host loopback. The receiver must have its own filesystem, process and privilege controls. It must not forward traffic or data outside the approved boundary. Do not run the receiver under the TukTuk account.

For an approved restricted receiver, create a dedicated network namespace with no devices except `lo`, for example with `sudo ip netns add tuktuk-restricted` and `sudo ip -n tuktuk-restricted link set lo up`. Give **both** the restricted unit and the independently hardened receiver this systemd drop-in setting:

```ini
[Service]
NetworkNamespacePath=/run/netns/tuktuk-restricted
```

Have the site boot configuration create and validate this namespace before either service starts. Bind the receiver to its approved loopback address and port, and configure the matching TukTuk grants. Do not add a bridge, physical interface, proxy or route off loopback. Never join the air-gapped service to a receiver namespace. The application enforces receiver approval; the OS network boundary does not distinguish approved ports from other listeners inside the restricted namespace.

## Verify the boundary

On the target Linux host, build the standard-library probe as an ordinary user, then run it as an administrator. It starts disposable system units from the shipped service files, substitutes the probe for TukTuk and uses temporary state. It does not change running TukTuk units, read real TukTuk state or contact any external address.

```sh
probe_dir=$(mktemp -d)
CGO_ENABLED=0 go build -o "$probe_dir/probe" ./deploy/linux/probe
sudo sh deploy/linux/probe.sh "$probe_dir/probe"
rm -rf -- "$probe_dir"
```

The checks run inside an exec'd descendant. They verify private writable state, denial of writes outside it, hidden host scratch files, denial of other executables, absent privileges, denied namespace creation and Unix sockets, and the configured cgroup and file descriptor limits. The network checks verify a separate namespace with only `lo`, denial of a connection to a live host loopback listener, successful restricted loopback connection, denial of air-gapped TCP connect and UDP send, and a reply from each sandbox's listener to a client in that namespace. The probe also checks the effective stop timeout and cgroup kill policy. It does not fill resource limits, simulate a service crash, or send packets outside loopback.

Run `systemd-analyze verify` on the installed units for a syntax check. A clean syntax check does not show that the kernel or systemd enforces the controls; some directives can degrade on unsupported hosts. Before approval, record the probe output and check the **actual** installed units and any drop-ins, including `systemctl show -p TimeoutStopUSec -p KillMode "$unit"`. Test site receivers and run a synthetic workflow with the installed executable. Exercise shutdown during synthetic work and recovery after a forced stop; verify that uncertain effects are not automatically repeated. Run these checks again after changing the host, unit or receiver configuration. Only then enable the unit with `sudo systemctl enable "$unit"` if the site needs startup at boot.

## Scope and limits

Both units set a 384 MiB Go memory target below the 512 MiB cgroup ceiling. The Go target guides collection; it does not enforce a hard limit. Set [admission and journal limits](../../README.md#recovery-and-limits) separately and reserve space for audit records, maintenance and backup copies.

These units allow read access to parts of the host operating system, make most of the filesystem read-only, expose only the selected state directory under `/var`, mask common workspace paths, and prevent executing binaries other than the fixed service executable. Use private permissions for any other host data. Limits apply to the entire service cgroup, and stopping the unit terminates that cgroup. The limits do not cap on-disk state size. Set site policy for journal access and retention and disable persisted core dumps at the site level; `LimitCORE=0` alone does not disable all piped core handlers.

The network namespaces enforce local service isolation, not a physical air gap. They do not cover the host administrator, operator CLI or an independently launched receiver. Use an offline host and approved build inputs where the site requires them. Passing these checks does not approve a deployment for classified data.
