# Inspector transform permissions

Version 1 inspector cards remain data-only. A version 2 card can apply a bounded text transform to the text in its own package. Import leaves both versions inactive. `tuktuk plugin enable` grants only version 1 display; it cannot activate a version 2 card. The `restricted` and `air-gapped` profiles disable extensions and the transform commands.

## Review and grant a transform

For an imported `.tuk` archive, review `manifest.json` and `ui.json` under `$TUKTUK_HOME/imports/<id>/` before granting. To create a local card, put the two files there yourself. For example, create `imports/handbook/manifest.json`:

```json
{"version":2,"id":"handbook","permissions":["ui:inspector","ui:inspector-transform"]}
```

Create `imports/handbook/ui.json`:

```json
{
  "slot": "app.inspector",
  "title": "Review policy",
  "text": "  Confirm the queue before approving.  ",
  "transform": [{"op":"trim"}, {"op":"prefix","text":"Reminder: "}]
}
```

Stop the server, then run the command with the same `TUKTUK_HOME` and deployment profile you use to serve:

```sh
tuktuk plugin grant-transform handbook
```

The command requires the exclusive home lock. It moves a staged package into `plugins/` and records the `ui:inspector-transform` grant for the exact bytes of both files in `plugins/transforms.json`. After restart the inspector shows `Reminder: Confirm the queue before approving.` The title is unchanged. There is no HTTP endpoint for granting transforms.

## Edit, revoke, or move a card

Changing either installed file, even its formatting, makes the transform disappear on reload. An invalid or revoked transform has no last-good display or export. Review the changed files, stop the server and run `grant-transform` again if you want to approve the new bytes. Restoring the exact approved files can make a card display again while its grant remains in effect.

To withdraw permission without deleting the package, stop the server and run `tuktuk plugin revoke-transform handbook`. Restart the server. The package stays installed but cannot display or be exported unless you grant it again. Keep `plugins/transforms.json` private (mode `0600`); it must be a regular file owned by the serving user, with one link and no symlinks. If the grant file itself becomes invalid, the service cannot use it. To withdraw all transform grants, move that file out of `plugins/` while the service is stopped.

Export and import use the existing `.tuk` commands. For a transform, both the archive descriptor and manifest must be version 2. The ZIP still contains only `package.json`, `manifest.json` and `ui.json`; it carries no grants. Review and grant again at the destination. An older binary rejects version 2 archives and has no transform grant support.

Version 1 still retains the last valid UI for a malformed card edit in memory, but only while its manifest and legacy display grant remain valid and compatible. A change in version or permission cannot inherit an earlier display.

## What the interpreter can see

The program can only trim Unicode whitespace (`trim`) and add literal text at the beginning (`prefix`) or end (`suffix`), in the order listed. `trim` takes no operand; the other operations require a string in `text`. Version 2 accepts 1–16 instructions, at most 256 decoded UTF-8 bytes per literal and 4,096 bytes each for title and body. The input body plus all literal bytes must fit the body limit before trimming. Package JSON files are limited to 64 KiB each.

A transform receives only the package's own body text and instructions. It cannot read run state, files, environment variables, time or the network, and has no callbacks, loops or I/O. Text is not interpolated, including shell syntax, paths and URLs. The inspector displays the result as plain text. No package code is loaded as native code, and no external process or service interprets the package.
