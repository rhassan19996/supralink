package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Backups belong in persistent application data, never in the release cache.
var backupConfigDir = os.UserConfigDir

const maxPluginBackup = 256 << 20

type backupRecord struct {
	Schema      int      `json:"schema"`
	Created     string   `json:"created"`
	Transaction string   `json:"transaction"`
	Root        string   `json:"root"`
	Entries     []string `json:"entries"`
	SHA256      string   `json:"plugins_tar_sha256"`
	Absent      bool     `json:"plugins_were_absent"`
}

func verifyPluginArchive(data []byte) error {
	if len(data) < 1024 || len(data)%512 != 0 || !bytes.Equal(data[len(data)-1024:], make([]byte, 1024)) {
		return errors.New("plugin backup is incomplete")
	}
	reader := tar.NewReader(bytes.NewReader(data))
	seen := make(map[string]bool)
	for {
		header, err := reader.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("invalid plugin backup: %w", err)
		}
		name := strings.TrimSuffix(header.Name, "/")
		if path.Clean(name) != name || (name != "Plugins" && !strings.HasPrefix(name, "Plugins/")) || seen[name] {
			return fmt.Errorf("unexpected plugin backup path: %q", header.Name)
		}
		seen[name] = true
		switch header.Typeflag {
		case tar.TypeReg, tar.TypeRegA, tar.TypeDir, tar.TypeSymlink, tar.TypeLink:
		default:
			return fmt.Errorf("unsupported plugin backup entry: %q", header.Name)
		}
		if _, err := io.Copy(io.Discard, reader); err != nil {
			return fmt.Errorf("incomplete plugin backup entry: %w", err)
		}
	}
}

// Snapshot every writable plugin, including unknown files and settings, before
// creating a remote staging directory. The original rename transaction remains
// the authoritative rollback copy if a running plugin changes a setting later.
func savePluginBackup(r remoteRunner, tx string, entries []string) (string, error) {
	if direct, ok := r.(remote); ok {
		direct.commandTimeout = 2 * time.Minute
		r = direct
	}
	command := "if test -L " + root + "/Plugins; then exit 1; elif test -d " + root +
		"/Plugins; then cd " + root + " && tar -cf - Plugins; elif test -e " + root +
		"/Plugins; then exit 1; else echo absent; fi"
	data, err := r.run(command, nil, maxPluginBackup)
	if err != nil {
		return "", fmt.Errorf("could not read a complete plugin backup; nothing installed: %w", err)
	}
	absent := string(data) == "absent\n"
	if absent {
		var empty bytes.Buffer
		if err := tar.NewWriter(&empty).Close(); err != nil {
			return "", err
		}
		data = empty.Bytes()
	}
	if err := verifyPluginArchive(data); err != nil {
		return "", err
	}
	if !absent {
		header, err := tar.NewReader(bytes.NewReader(data)).Next()
		if err != nil || strings.TrimSuffix(header.Name, "/") != "Plugins" || header.Typeflag != tar.TypeDir {
			return "", errors.New("plugin backup does not contain the Plugins directory")
		}
	}
	base, err := backupConfigDir()
	if err != nil {
		return "", err
	}
	base = filepath.Join(base, "SupraLink", "Backups")
	if err := os.MkdirAll(base, 0700); err != nil {
		return "", err
	}
	folder, err := os.MkdirTemp(base, filepath.Base(tx)+"-")
	if err != nil {
		return "", err
	}
	record := backupRecord{
		Schema: 1, Created: time.Now().UTC().Format(time.RFC3339),
		Transaction: tx, Root: root, Entries: entries, SHA256: digest(data), Absent: absent,
	}
	metadata, err := json.MarshalIndent(record, "", "  ")
	if err != nil {
		return folder, err
	}
	files := map[string][]byte{
		"Plugins.tar":          data,
		"backup.json":          metadata,
		"restore-head-unit.sh": restoreTransactionScript(tx, entries, absent),
	}
	for name, content := range files {
		file := filepath.Join(folder, name)
		f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return folder, err
		}
		_, writeErr := f.Write(content)
		syncErr := f.Sync()
		closeErr := f.Close()
		if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
			return folder, err
		}
		read, err := os.ReadFile(file)
		if err != nil || !bytes.Equal(read, content) {
			return folder, fmt.Errorf("could not verify laptop backup file %s", file)
		}
	}
	return folder, nil
}

// Explicit recovery uses the same native rename helper and lock as installation.
// The replaced installation is retained, and a failed restore rolls forward to it.
// This script is saved locally for deliberate use; it is never run automatically.
func restoreTransactionScript(tx string, entries []string, pluginsAbsent bool) []byte {
	return []byte(fmt.Sprintf(`root=%s
tx=%s
apps='%s'
plugins_absent=%t
ops="$tx/%s"
lock="$root/GaugeDeck-install-lock"
fail() { echo "$1" >&2; exit 1; }
paths() {
    live="$root/Plugins/$app"
    old="$tx/old-$app"
    current="$tx/restore-current-$app"
    fresh="$tx/fresh-$app"
    started="$tx/restore-started-$app"
}
test -d "$tx" && test ! -L "$tx" && test -f "$tx/committed" && test ! -L "$tx/committed" || fail 'No committed installation at this backup path.'
test ! -e "$tx/restored" && test ! -L "$tx/restored" || fail 'This backup was already restored.'
test ! -L "$root" && test ! -L "$root/Plugins" || fail 'Unexpected plugin path.'
test -x "$ops" && test ! -L "$ops" || fail 'The original file operations helper is unavailable.'
"$ops" check || fail 'The original file operations helper could not run.'
locked=0
done_ok=0
restoring=0
cleanup() {
    test "$locked" = 1 || return
    rollback_failed=0
    if test "$done_ok" = 0 && test "$restoring" = 1; then
        if test ! -d "$root/Plugins"; then
            mkdir "$root/Plugins" || rollback_failed=1
        fi
        for entry in $apps; do
            app=${entry%%%%:*}
            paths
            test -f "$started" || continue
            if test ! -e "$fresh" && test ! -e "$old" && test -d "$live"; then
                "$ops" move "$live" "$old" || rollback_failed=1
            fi
            if test -d "$current"; then
                "$ops" move "$current" "$live" || rollback_failed=1
            fi
        done
    fi
    if test "$rollback_failed" = 1; then
        echo 'Restore rollback needs inspection. Lock and all remaining copies kept.' >&2
    else
        if ! "$ops" unlock "$lock"; then
            trap - 0
            fail 'Could not release restore lock; inspect before retrying.'
        fi
    fi
}
trap cleanup 0
trap 'fail "Restore received a stop signal."' HUP INT TERM
mkdir "$lock" || fail 'An install or restore lock already exists. Inspect it before continuing.'
locked=1
for entry in $apps; do
    app=${entry%%%%:*}
    paths
    for candidate in "$live" "$old" "$fresh" "$current" "$started"; do
        test ! -L "$candidate" || fail 'Unexpected symbolic link in restore paths.'
    done
    test ! -e "$current" && test ! -e "$started" || fail 'An earlier restore needs inspection.'
    test ! -e "$live" || test -d "$live" || fail 'Current plugin is not a directory.'
    if test -d "$old" || test -f "$fresh"; then :
    elif test -z "${entry#*:}" && test ! -e "$live"; then continue
    else fail 'The original backup or fresh-install marker is missing.'
    fi
done
restoring=1
for entry in $apps; do
    app=${entry%%%%:*}
    paths
    if test ! -d "$old" && test ! -f "$fresh"; then continue; fi
    : > "$started" || fail 'Could not record restore state.'
    if test -d "$live"; then
        "$ops" move "$live" "$current" || fail 'Could not preserve the current installation.'
    fi
    if test -d "$old"; then
        "$ops" move "$old" "$live" || fail 'Could not restore the original plugin.'
    fi
done
if test "$plugins_absent" = true && test -d "$root/Plugins"; then
    empty=1
    for member in "$root/Plugins"/* "$root/Plugins"/.[!.]* "$root/Plugins"/..?*; do
        if test -e "$member" || test -L "$member"; then empty=0; fi
    done
    if test "$empty" = 1; then
        "$ops" unlock "$root/Plugins" || fail 'Could not restore the original absence of the Plugins directory.'
    fi
fi
: > "$tx/restored" || fail 'Could not record the completed restore.'
done_ok=1
echo 'Previous plugin state restored. Replaced installation retained in the transaction folder.'
`, root, tx, strings.Join(entries, " "), pluginsAbsent, fileOpsName))
}
