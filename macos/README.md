# SupraLink on Apple Silicon Macs

This package uses the existing Go installer and opens its existing interface in
your default browser. It targets `darwin/arm64`, including the M4 MacBook Pro,
with macOS 14 or newer. The head-unit dashboard remains QNX ARM software.

Mac support is experimental. Cross-compilation and host tests do not validate
Finder launch, macOS local-network permission, your Ethernet adapter or the car.
NBTevo_T23235J is a known reference profile with **untested** Supra validation.
SupraLink requires a 1280 × 480 display.

## Build

Use Python 3 and the Go version required by `installer/go.mod` or newer. Download
the pinned modules once with `go -C installer mod download`, then run:

```sh
python3 tools/package-macos.py --payload installer/payload/SupraLink
```

For a freshly built vehicle payload, use `--payload build/native/SupraLink`.
The same native build-stamp, ABI, resource and embedded-payload checks used by
the Windows packager apply. Do not change the build stamp to make stale binaries
pass. Native rebuilds still require the authorized QNX framework and runtime
inputs described in the main README; those inputs are not in this repository.

The output is `build/SupraLink-Installer-macOS-arm64.zip`, containing
`SupraLink Installer.app`, the dashboard payload, documentation and checksums.
The packager runs host Go tests and checks the archived arm64 Mach-O executable,
embedded payload, executable permissions, app metadata and checksum manifest.
It publishes a new ZIP only after those checks pass. An older ZIP, if present,
is not evidence that the current build succeeded.

This is a development package without Developer ID signing or notarization.
Distribution signing and notarization must be completed on a Mac with the
maintainer's own Apple credentials; the packager does not request credentials
or change Gatekeeper settings.

## Test on your M4 before connecting to the car

1. Extract the ZIP with Archive Utility and open `SupraLink Installer.app`.
2. Verify that the browser opens, releases can be listed and downloaded, a local
   dashboard can be imported, and the app closes with its Quit control.
3. From the checkout on the Mac, run `go -C installer test -count=1 ./...` with
   Apple's command-line tools installed for the C filesystem test helper.
4. Verify that the app is allowed to access the local network when macOS asks.
   Do not begin an installation as a network test.

## Enable SSH from macOS

The [Bavarian SSH Client](https://ssh.bavarian-aa.uk/) provides a native macOS
application, so a Windows PC is not required for this prerequisite.

1. Download [bavarian-ssh-client-macos.zip](https://ssh.bavarian-aa.uk/downloads/bavarian-ssh-client-macos.zip).
2. Verify its SHA-256 checksum:

   ```sh
   shasum -a 256 ~/Downloads/bavarian-ssh-client-macos.zip
   ```

   The expected value is
   `bbf622cd8a216f461c0a92d7bf9fb2edbe178dba9ae404c95cc8763de5e881f1`.
3. Unzip the download and open `bavarian-ssh-client.app`. If macOS blocks it,
   Control-click the app, choose **Open**, or run this from the extracted
   directory:

   ```sh
   xattr -dr com.apple.quarantine bavarian-ssh-client.app
   ```

4. Connect the Mac directly to the Supra with the ENET cable. Temporarily turn
   off Wi-Fi, VPNs and other network adapters if discovery fails.
5. Leave **SSH IP** blank, choose **Enable SSH**, and wait for confirmation.
6. Open SupraLink Installer and run **Check compatibility**. Verify the
   head-unit fingerprint and provide the authorized service password or SSH key
   when requested.

SSH is temporary and ends when iDrive reboots. Enable it again before another
compatibility check or update. SupraLink does not enable SSH itself.

## Mandatory backups

Before creating a head-unit staging folder, every installation reads the entire
writable `ID5/Plugins` tree into `Plugins.tar`, including other plugins, unknown
files, hidden settings, empty directories, permissions and links. No existing
Plugins directory is recorded as an empty archive and an explicit absence flag.

Backups are kept outside the download cache. On macOS they are under:

```text
~/Library/Application Support/SupraLink/Backups/
```

Each private backup directory contains:

- `Plugins.tar`: the pre-install writable plugin tree.
- `backup.json`: the timestamp, original root, transaction path, affected entries
  and SHA-256 of the archive.
- `restore-head-unit.sh`: recovery for that exact head-unit transaction.

The installer validates the archive, writes and flushes every backup file, then
reads each back byte for byte. A read error, invalid archive, unavailable `tar`,
archive over 256 MiB, or laptop write/verification failure blocks installation.
Partial local backup directories may remain after a failure; they must not be
treated as completed backups. After success, the installer shows both the laptop
backup location and the original head-unit backup path. Keep both.

The existing rename transaction remains in place. It keeps the complete previous
versions of every changed plugin in `old-*` folders, including a migrated legacy
SupraLink copy, and rolls back a failed publication. A completed installation is
marked `committed`. A running plugin can change settings after the laptop
snapshot; the on-unit rename copy retains the state at publication time.

These are plugin backups, not a firmware image, vehicle coding backup or recovery
from head-unit storage failure. Staging folders, locks and the transaction folder
are temporary installer state. The installer does not update head-unit firmware.

## Restore a completed installation

Restore is a separate, deliberate action while parked. First inspect the saved
`backup.json`, confirm that its transaction matches the installation you intend
to undo, and verify the archive digest:

```sh
shasum -a 256 "/absolute/path/to/backup/Plugins.tar"
```

With authorized SSH active again, use the **same verified head-unit host key**
and your authorized SSH account. Replace `ACCOUNT` and `HEAD_UNIT_IP` below:

```sh
ssh -o StrictHostKeyChecking=yes ACCOUNT@HEAD_UNIT_IP /bin/sh -s < "/absolute/path/to/backup/restore-head-unit.sh"
```

The script requires the exact committed transaction and its original file helper,
acquires the same install lock, restores the original plugin folders, and keeps
the replaced installation in `restore-current-*`. For a fresh installation it
restores the previous absence of SupraLink. It also restores a migrated legacy
copy. If a restore fails, it attempts to put the current installation back; an
incomplete rollback keeps the lock and all remaining copies for inspection.
Repeat restores and ambiguous prior restore state are rejected. Restart iDrive
only after inspecting the result.

An interrupted or unconfirmed installation must be inspected first; this script
requires a committed installation and does not force-clear locks. If the original
transaction has been removed, stop and recover from the laptop archive with a
reviewed plan. Do not extract the entire archive over live plugins: that could
overwrite unrelated changes made after the snapshot.
