package main

import (
	"archive/tar"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type backupFailureFixture struct {
	shellFixture
	corrupt bool
	writes  bool
}

func (f *backupFailureFixture) run(cmd string, data []byte, limit int) ([]byte, error) {
	if strings.Contains(cmd, "tar -cf - Plugins") {
		if f.corrupt {
			return []byte("truncated archive"), nil
		}
		return nil, errors.New("tar failed")
	}
	if strings.HasPrefix(cmd, "umask 077; mkdir ") {
		f.writes = true
	}
	return f.shellFixture.run(cmd, data, limit)
}

func TestRequiredBackupFailureStopsBeforeAnyRemoteWrite(t *testing.T) {
	for _, corrupt := range []bool{false, true} {
		t.Run(map[bool]string{false: "read error", true: "corrupt archive"}[corrupt], func(t *testing.T) {
			dir := shellFixtureDir(t)
			original := map[string][]byte{"unknown-setting": []byte("keep me")}
			slot := writePlugin(t, dir, "SupraLink", "130", original)
			f := &backupFailureFixture{shellFixture: shellFixture{dir: dir}, corrupt: corrupt}
			tx, err := install(f, bundled, "169.254.21.3", panel{1280, 480}, false, apps[0])
			if err == nil || tx != "" || f.writes || !strings.Contains(err.Error(), "required laptop backup failed") {
				t.Fatalf("backup did not block installation: %q, %v, writes=%v", tx, err, f.writes)
			}
			checkFiles(t, slot, original)
		})
	}
}

func TestLaptopBackupIncludesOtherPluginsHiddenFilesAndModes(t *testing.T) {
	dir := shellFixtureDir(t)
	slot := writePlugin(t, dir, "SupraLink", "130", map[string][]byte{".hidden": []byte("hidden prefs")})
	writePlugin(t, dir, "OtherApp", "555", map[string][]byte{"unrecognized": []byte("other app")})
	if err := os.Mkdir(filepath.Join(slot, "empty-folder"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".hidden", filepath.Join(slot, "pref-link")); err != nil {
		t.Fatal(err)
	}
	backup, err := savePluginBackup(shellFixture{dir: dir}, root+"/GaugeDeck-0123456789abcdef", []string{"SupraLink:supralink-collector-qnx"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(backup, "Plugins.tar"))
	if err != nil || verifyPluginArchive(data) != nil {
		t.Fatalf("invalid saved archive: %v", err)
	}
	metadata, err := os.ReadFile(filepath.Join(backup, "backup.json"))
	var record backupRecord
	if err != nil || json.Unmarshal(metadata, &record) != nil || record.SHA256 != digest(data) || record.Absent {
		t.Fatalf("bad backup record: %s, %v", metadata, err)
	}
	found := map[string]*tar.Header{}
	reader := tar.NewReader(bytes.NewReader(data))
	for {
		header, err := reader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		found[strings.TrimSuffix(header.Name, "/")] = header
	}
	for _, name := range []string{"Plugins/SupraLink/.hidden", "Plugins/SupraLink/empty-folder", "Plugins/OtherApp/unrecognized"} {
		if found[name] == nil {
			t.Fatalf("missing %s", name)
		}
	}
	if found["Plugins/SupraLink/.hidden"].Mode != 0600 || found["Plugins/SupraLink/pref-link"].Linkname != ".hidden" {
		t.Fatal("archive lost permissions or symbolic link")
	}
	for _, name := range []string{"Plugins.tar", "backup.json", "restore-head-unit.sh"} {
		stat, err := os.Stat(filepath.Join(backup, name))
		if err != nil || stat.Mode().Perm() != 0600 {
			t.Fatalf("backup permissions: %s, %v", name, err)
		}
	}
}

func TestLaptopBackupDiskFailureBlocksInstallation(t *testing.T) {
	dir := shellFixtureDir(t)
	writePlugin(t, dir, "SupraLink", "130", nil)
	previous := backupConfigDir
	backupConfigDir = func() (string, error) { return "", errors.New("backup disk unavailable") }
	t.Cleanup(func() { backupConfigDir = previous })
	tx, err := install(shellFixture{dir: dir}, bundled, "169.254.21.3", panel{1280, 480}, false, apps[0])
	if tx != "" || err == nil || !strings.Contains(err.Error(), "backup disk unavailable") {
		t.Fatalf("expected backup disk failure: %q, %v", tx, err)
	}
	transactions, _ := filepath.Glob(filepath.Join(dir, "GaugeDeck-*"))
	if len(transactions) != 0 {
		t.Fatalf("created remote state without a verified laptop backup: %v", transactions)
	}
}

func TestRestoreReturnsUpgradesAndFreshInstallsToTheirPreviousState(t *testing.T) {
	for _, upgrade := range []bool{false, true} {
		t.Run(map[bool]string{false: "fresh", true: "upgrade"}[upgrade], func(t *testing.T) {
			dir := shellFixtureDir(t)
			original := map[string][]byte{"unknown-setting": []byte("original")}
			if upgrade {
				writePlugin(t, dir, "SupraLink", "130", original)
			}
			var backup string
			f := shellFixture{dir: dir}
			tx, err := installWithBackup(f, bundled, "169.254.21.3", panel{1280, 480}, false, nil, func(path string) { backup = path }, apps[0])
			if err != nil {
				t.Fatal(err)
			}
			script, err := os.ReadFile(filepath.Join(backup, "restore-head-unit.sh"))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.run("/bin/sh -s", script, 4096); err != nil {
				t.Fatal(err)
			}
			if upgrade {
				checkFiles(t, filepath.Join(dir, "Plugins", "SupraLink"), original)
			} else if _, err := os.Stat(filepath.Join(dir, "Plugins", "SupraLink")); !os.IsNotExist(err) {
				t.Fatalf("fresh install was not removed: %v", err)
			}
			if !upgrade {
				if _, err := os.Stat(filepath.Join(dir, "Plugins")); !os.IsNotExist(err) {
					t.Fatalf("original absence of Plugins was not restored: %v", err)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, filepath.Base(tx), "restore-current-SupraLink", "libSupraLink.so")); err != nil {
				t.Fatal("replaced installation was not preserved", err)
			}
			if _, err := f.run("/bin/sh -s", script, 4096); err == nil {
				t.Fatal("restored the same transaction twice")
			}
			if _, err := os.Stat(filepath.Join(dir, "GaugeDeck-install-lock")); !os.IsNotExist(err) {
				t.Fatal("restore left a lock", err)
			}
		})
	}
}

func TestRestoreFailureRollsForwardAndRetainsEveryCopy(t *testing.T) {
	dir := shellFixtureDir(t)
	writePlugin(t, dir, "SupraLink", "130", map[string][]byte{"previous": []byte("old")})
	f := shellFixture{dir: dir}
	tx, err := install(f, bundled, "169.254.21.3", panel{1280, 480}, false, apps[0])
	if err != nil {
		t.Fatal(err)
	}
	script := restoreTransactionScript(tx, publicationEntries([]plugin{apps[0]}), false)
	script = bytes.Replace(script, []byte(`"$ops" move "$old" "$live"`), []byte("false"), 1)
	if _, err := f.run("/bin/sh -s", script, 4096); err == nil {
		t.Fatal("expected restore failure")
	}
	for _, file := range []string{"Plugins/SupraLink/libSupraLink.so", filepath.Base(tx) + "/old-SupraLink/previous"} {
		if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
			t.Fatal("restore failure lost a copy", file, err)
		}
	}
}

func TestRestoreLegacyMigrationAndRefuseAnExistingLock(t *testing.T) {
	dir := shellFixtureDir(t)
	files := map[string][]byte{
		"BoostDeck.xml":   []byte(`<?xml version="1.0"?><pluginApps><pluginApp text="SupraLink"/></pluginApps>`),
		"unknown-setting": []byte("legacy value"),
	}
	writePlugin(t, dir, legacySlot, "100", files)
	f := shellFixture{dir: dir}
	var backup string
	_, err := installWithBackup(f, bundled, "169.254.21.3", panel{1280, 480}, false, nil, func(path string) { backup = path }, apps[0])
	if err != nil {
		t.Fatal(err)
	}
	script, err := os.ReadFile(filepath.Join(backup, "restore-head-unit.sh"))
	if err != nil {
		t.Fatal(err)
	}
	lock := filepath.Join(dir, "GaugeDeck-install-lock")
	if err := os.Mkdir(lock, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run("/bin/sh -s", script, 4096); err == nil {
		t.Fatal("restored while an installation was locked")
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatal("removed an existing lock", err)
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run("/bin/sh -s", script, 4096); err != nil {
		t.Fatal(err)
	}
	checkFiles(t, filepath.Join(dir, "Plugins", legacySlot), files)
	if _, err := os.Stat(filepath.Join(dir, "Plugins", "SupraLink")); !os.IsNotExist(err) {
		t.Fatalf("new SupraLink remained after restoring the legacy copy: %v", err)
	}
}

func TestPluginArchiveRejectsTruncationAndUnsafePaths(t *testing.T) {
	for _, name := range []string{"../outside", "Plugins/../outside", "/Plugins/file", "Unrelated/file"} {
		var data bytes.Buffer
		writer := tar.NewWriter(&data)
		if err := writer.WriteHeader(&tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0600, Size: 3}); err != nil {
			t.Fatal(err)
		}
		if _, err := writer.Write([]byte("abc")); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		if err := verifyPluginArchive(data.Bytes()); err == nil {
			t.Fatalf("accepted unsafe archive path %s", name)
		}
	}
	if err := verifyPluginArchive(bytes.Repeat([]byte{0}, 512)); err == nil {
		t.Fatal("accepted an incomplete archive")
	}
}

func TestRestoreRefusesAmbiguousPriorRecoveryWithoutMovingAnything(t *testing.T) {
	dir := shellFixtureDir(t)
	writePlugin(t, dir, "SupraLink", "130", map[string][]byte{"previous": []byte("old")})
	f := shellFixture{dir: dir}
	tx, err := install(f, bundled, "169.254.21.3", panel{1280, 480}, false, apps[0])
	if err != nil {
		t.Fatal(err)
	}
	localTx := filepath.Join(dir, filepath.Base(tx))
	if err := os.WriteFile(filepath.Join(localTx, "restore-started-SupraLink"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(localTx, "old-SupraLink"), filepath.Join(localTx, "restore-current-SupraLink")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run("/bin/sh -s", restoreTransactionScript(tx, publicationEntries([]plugin{apps[0]}), false), 4096); err == nil {
		t.Fatal("accepted ambiguous prior restore state")
	}
	for _, file := range []string{"Plugins/SupraLink/libSupraLink.so", filepath.Base(tx) + "/restore-current-SupraLink/previous"} {
		if _, err := os.Stat(filepath.Join(dir, file)); err != nil {
			t.Fatal("refused restore changed existing recovery state", file, err)
		}
	}
}
