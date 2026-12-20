# Local deployment evidence

This offline gate checks that the candidate executable matches a supplied SHA-256 pin and that **both** Linux base units match the exact reviewed bytes. It emits deterministic JSON containing the candidate digest and size, each unit's digest, and the unit settings as ordered source lines. The report is evidence, not a signed attestation or an authorization to deploy or handle classified data.

## Check a candidate

On a trusted offline Linux x86-64 review host, build `evidence` (`./release/evidence`), `qualify` (`./release/qualify`), and `tuktuk-release` (`./release`) from reviewed source with an approved Go SDK. Use independent trusted channels for the signing public key and approved binary digest; do not take those pins from the candidate bundle. Stage the candidate, signature and both unit files under a private directory with trusted parent paths, and keep those files unchanged throughout all three checks. Run as an ordinary user:

```sh
set -eu
/trusted/bin/tuktuk-release verify "$signing_public_key" "$approved_sha256" \
  "$stage/tuktuk" "$stage/tuktuk.sig"
/trusted/bin/qualify artifact "$stage/tuktuk"
/trusted/bin/evidence "$approved_sha256" "$stage/tuktuk" \
  "$stage/tuktuk-restricted.service" "$stage/tuktuk-air-gapped.service" \
  > "$stage/local-evidence.json"
```

The existing verifier authenticates the pinned artifact, and `qualify` checks its static ELF and Go target metadata. The collector does not repeat those checks, execute the candidate, consult systemd, inspect TukTuk state or discover other files. It refuses missing inputs, non-regular files, final-component symlinks, mismatched digests and any unit drift, including comments, duplicated settings or line-ending changes. It emits no report on an input failure; check the exit status rather than the presence of an output file. Do not install based on a saved report: the [offline release procedure](../README.md#verify-and-install) verifies the bytes it installs.

The unit lines document the dedicated account, private state and process isolation, filesystem, network and syscall restrictions, and CPU, memory, swap, task, file-descriptor, core and shutdown limits. They are not the effective settings of a running service. An intentional base-unit change requires fresh review and corresponding updates to the SHA-256 pins in this collector. Site-specific drop-ins are separate evidence, not input substitutions.

## Synthetic local verification

Run from the TukTuk root with Go 1.27 already installed. This uses a throwaway signing key and a synthetic Linux executable with matching Go target metadata, not a deployable TukTuk artifact. It never executes that fixture or starts a service.

```sh
(
  set -eu
  work=$(mktemp -d)
  trap 'rm -rf -- "$work"' EXIT
  offline() {
    env -i PATH="$PATH" HOME="$HOME" XDG_CONFIG_HOME="$work/config" LC_ALL=C TZ=UTC \
      GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOVCS='*:off' \
      GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=0 "$@"
  }
  offline go telemetry off
  mkdir -p "$work/fixture/cmd/tuktuk"
  printf 'module tuktuk\n\ngo 1.27\n' > "$work/fixture/go.mod"
  printf 'package main\nfunc main() { panic("synthetic executable must not run") }\n' \
    > "$work/fixture/cmd/tuktuk/main.go"
  offline go -C "$work/fixture" build -mod=readonly -trimpath -buildvcs=false \
    -ldflags=-buildid= -o "$work/candidate" ./cmd/tuktuk
  pin=$(sha256sum "$work/candidate")
  pin=${pin%% *}
  public=$(offline go run -mod=readonly ./release keygen "$work/synthetic.seed")
  offline go run -mod=readonly ./release sign "$work/synthetic.seed" "$work/candidate" \
    > "$work/candidate.sig"
  offline go run -mod=readonly ./release verify "$public" "$pin" \
    "$work/candidate" "$work/candidate.sig"
  offline go run -mod=readonly ./release/qualify artifact "$work/candidate"
  offline go run -mod=readonly ./release/evidence "$pin" "$work/candidate" \
    deploy/linux/tuktuk-restricted.service deploy/linux/tuktuk-air-gapped.service
  offline go test -mod=readonly ./release/evidence
)
```

## Evidence still required at the site

- **Target host:** Record output from the [Linux boundary probe](../../deploy/linux/README.md#verify-the-boundary) (`deploy/linux/probe.sh`) on the actual host. The administrator runs it in disposable services with synthetic state. Review the host's systemd, kernel, seccomp, namespaces and cgroup support; verify the installed binary, unit, drop-ins and effective settings independently. Test a restricted receiver's actual isolation and grants, or verify the site's air-gap controls. A service namespace is not a physical air gap.
- **Operations:** Exercise an installed synthetic workload, stop/drain, forced-stop recovery and uncertain-effect handling. Verify access controls and operator procedures, admission and storage limits, audit/retention, independently verified backups and restore, rollback compatibility, and incident procedures. Repeat applicable checks after relevant changes.
- **Authorization:** Submit the build and provenance records, local report, host results, operational evidence and any exceptions to the site's independent security authority. Obtain explicit approval for the actual host, data and operating scope before any classified use. No successful tool exit, signature or probe grants that approval.
