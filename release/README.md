# Offline TukTuk releases

Build the Linux amd64 executable twice from reviewed local inputs, then sign it on a separate signing host. On the installation host, use a trusted copy of `tuktuk-release` to check both the signature and the independently approved artifact digest before publishing the executable.

## Review and pin build inputs

Put these files in an input directory:

| File | Required contents |
| --- | --- |
| `source.tar` | A reviewed TukTuk source snapshot at the archive root, such as `git archive --format=tar <reviewed-commit>`. |
| `go.tar.gz` | The approved Linux amd64 Go SDK archive with `go/` at its root. Its version must satisfy `go.mod`. |
| `typescript-linux-x64.tgz` | The reviewed `@typescript/typescript-linux-x64` tarball matching the version and SHA-512 integrity in the snapshot's `package-lock.json`. It must include the native compiler and declaration files under `package/lib/`. |

Check each input's provenance and contents before approving its SHA-256. Review the full TypeScript lockfile, including optional platform packages; the offline builder executes only the selected Linux amd64 package. Keep the three approved SHA-256 values in a trusted location separate from the input files. Store each value as one lowercase, 64-digit hexadecimal string.

From a trusted copy of this directory, run the builder on Linux amd64 with util-linux `unshare`, GNU coreutils and GNU tar:

```sh
sh ./build-offline.sh /media/build-inputs ./tuktuk \
  "$(cat /trusted/build/source.sha256)" \
  "$(cat /trusted/build/go.sha256)" \
  "$(cat /trusted/build/typescript.sha256)"
```

The script requires permission to create a private user and network namespace. It fails if isolation is unavailable. It checks private copies of all three inputs before extracting them, runs the native compiler without Node.js or npm, and rejects third-party Go modules. Both builds use fresh source trees, SDK copies and caches with Go downloads and CGO disabled. The script creates the requested output only if both SHA-256 digests match and no file already occupies the output path. It prints the matching digest. Keep that digest and the input approvals with the release record.

## Sign the approved executable

Bootstrap `tuktuk-release` from approved source and an approved local Go SDK, independently of the release bundle. For example, run this from the root of the trusted source snapshot on the build or signing host with its network disabled:

```sh
GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off CGO_ENABLED=0 \
  /trusted/go/bin/go build -mod=readonly -trimpath -buildvcs=false \
  -o /trusted/bin/tuktuk-release ./release
```

Generate the signing seed once in a private directory on the signing host. The command creates the file with owner-only permissions and prints the public key:

```sh
/trusted/bin/tuktuk-release keygen /private/signing/tuktuk.seed > signing-public.hex
```

Check that the executable received by the signing host has the approved double-build SHA-256, then sign that copy:

```sh
/trusted/bin/tuktuk-release sign /private/signing/tuktuk.seed ./tuktuk > tuktuk.sig
```

The detached Ed25519 signature authenticates the binary SHA-256 with a TukTuk release format identifier. Keep the private seed on the signing host. The transferable bundle contains `tuktuk` (including the embedded web assets) and `tuktuk.sig`. Provision the public key and the approved binary SHA-256 through the installation site's trusted channel, not from the bundle. A signature from the pinned key is not approval to install any artifact that key has signed.

## Verify and install

Use a separately trusted `tuktuk-release` binary and a destination directory writable only by the site administrator or the authorized installer. The public key is 64 hexadecimal digits; the approved SHA-256 is also 64 hexadecimal digits. This command installs only the verified bytes:

```sh
/trusted/bin/tuktuk-release install \
  "$(cat /trusted/release/signing-public.hex)" \
  "$(cat /trusted/release/tuktuk.sha256)" \
  /media/release/tuktuk /media/release/tuktuk.sig /usr/local/bin/tuktuk
```

Use `verify` with the same arguments except the destination to check a bundle without installing it. Do not follow a standalone check with an unchecked copy: `install` hashes the bytes it stages and replaces the executable atomically only after they match the authenticated, approved digest. Missing or invalid signatures, absent pins, mismatched digests and artifacts larger than 256 MiB fail before replacement.

This procedure installs the executable only. Service configuration, signing-key rotation, release and rollback approval, and verification of the target site's operating controls remain the site administrator's responsibility. This procedure does not authorize classified deployment.
