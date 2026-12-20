# Storage lifecycle

Stop `tuktuk serve` before running any storage command. All four commands take the exclusive home lock and fail if another process holds it. They replay the run journals without starting workers, sending requests, loading live dispatch grants or repairing history.

## Check and compact a home

```sh
tuktuk storage verify
tuktuk storage compact 30
tuktuk storage verify
```

`compact DAYS` uses the journal's last filesystem modification time in UTC. It compacts only runs that replay to a terminal state and whose journals are strictly older than the cutoff. Pending runs stay live regardless of age. Copying a live journal without preserving its modification time changes when it qualifies. If verification reports a torn live tail, back up the home and let the normal server recovery repair it before retrying. Corrupt complete records and corrupt archives are never repaired automatically.

Compaction preserves the original event bytes, sequence, replay chain and command identities. Archived runs still appear in run history and still answer duplicate commands. Compaction skips journals larger than 1 GiB uncompressed and archives that would not save space once the downgrade guard is included. Each run is published atomically; if a later run fails, any earlier successful compactions remain in place. Use a filesystem supporting Linux `renameat2` atomic directory exchange and leave free disk space for staging.

## Export and restore a terminal run

Choose a backup directory outside `TUKTUK_HOME` that you own and that other users cannot write to. Keep the printed SHA-256 separately from the archive, for example in a trusted backup inventory.

```sh
# Store the printed digest independently from this file.
tuktuk storage export "$RUN_ID" /secure/backups/run.archive

# Select the stopped destination installation and use the saved digest.
TUKTUK_HOME=/secure/restored-home tuktuk storage restore /secure/backups/run.archive "$SAVED_SHA256"
TUKTUK_HOME=/secure/restored-home tuktuk storage verify
```

Export does not copy home settings, credentials, grants or other runs. It does retain any sensitive values recorded in the run itself, including private event payloads. The archive is private but not encrypted. Protect it as you would the original journal. Restore accepts only a private, single-link regular file owned by the current user and rejects symlinks. It verifies the exact archive against the saved digest, checks the replay against the destination's command identities, honors its journal byte limit, and never replaces an existing run. Export never replaces an existing output file.

Storage replay honors the configured service memory limit. The journal byte limit counts the compressed file and its guard, not their staging copies or the uncompressed event bytes.

## Back up before an upgrade

An archive is a portable copy of one run, not a backup of the whole installation. Before compaction or an upgrade, keep a matching copy of the whole home and the previous binary, and verify the copy independently. A compacted or restored run contains `events.archive` and an `events.jsonl` guard that the older binary must refuse to read. Do not remove the guard or try to serve this home using the older binary; restore the matching pre-compaction home instead.

An interrupted command can leave a private `.tuktuk-storage-*` staging directory at the home root or a `.tuktuk-export-*` file in the export directory. Neither is used for replay. After stopping the server and verifying the home and your backups, inspect the leftover staging data before deleting it: after an interrupted compaction, the staging directory can retain the original live journal.
