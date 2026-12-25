package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"
)

var hostFileOps string

func TestMain(m *testing.M) {
	// The shell fixture uses POSIX commands and the host build of fileops.c.
	// Windows package checks exercise selection, staging data and the local API.
	if runtime.GOOS == "windows" {
		os.Exit(m.Run())
	}
	os.Exit(func() int {
		dir, err := os.MkdirTemp("", "gauge-fileops-test-")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer os.RemoveAll(dir)
		backupConfigDir = func() (string, error) { return filepath.Join(dir, "backup-config"), nil }
		hostFileOps = filepath.Join(dir, fileOpsName)
		cmd := exec.Command("cc", "-std=c99", "-Wall", "-Wextra", "-Werror", "-o", hostFileOps, "native/fileops.c")
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build file operations test helper: %v\n%s", err, out)
			return 1
		}
		return m.Run()
	}())
}

// The transaction scripts and native fileops fixture require a POSIX shell and
// filesystem. The Windows build still exercises the package and selection tests.
func shellFixtureDir(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("transaction fixture requires POSIX sh and file permissions")
	}
	return t.TempDir()
}

// The imported multi-menu tests need a few files that the SupraLink-only build
// does not distribute. Unique fixture contents make wrong layout choices visible.
func stockMenuFixture() fstest.MapFS {
	files := fstest.MapFS{}
	add := func(path string) { files[path] = &fstest.MapFile{Data: []byte(path)} }
	for _, app := range apps {
		base := "payload/" + app.name + "/"
		files[base+app.name+".manifest"] = &fstest.MapFile{Data: []byte("<plugin><name>" + app.name + "</name></plugin>")}
		add(base + "lib" + app.name + ".so")
		for _, worker := range app.executables() {
			add(base + worker)
		}
		layouts := []string{app.name + ".xml"}
		if app.usesImages() {
			layouts = append(layouts, app.name+"_ALL_Images.zip")
		}
		for _, name := range layouts {
			add(base + name)
			add("payload/layouts/800x480/" + name)
			add("payload/layouts/960x480/" + name)
		}
	}
	return files
}

type identifyOnly struct {
	version string
	t       *testing.T
}

func (r identifyOnly) run(cmd string, _ []byte, _ int) ([]byte, error) {
	r.t.Helper()
	if cmd != "cat /opt/sys/etc/nbt_version.txt" {
		r.t.Fatalf("unexpected command on blocked firmware: %s", cmd)
	}
	return []byte(r.version + "\r\n"), nil
}

func TestConflictingFirmwareEntryStopsBeforeFrameworkCheck(t *testing.T) {
	got := inspect(identifyOnly{"NBTevo_N18092I", t}, vehicleInput{Version: "NBTevo_Y24073J"}, checkGateway)
	if got.Ready || !strings.Contains(got.Result, "differs") {
		t.Fatal(got)
	}
}

type shellFixture struct {
	dir                 string
	failMapRename       bool
	failRemoveShiftDeck bool
	corruptStagedRead   bool
}

func (f shellFixture) run(command string, input []byte, _ int) ([]byte, error) {
	if command == "uname -a" {
		return []byte("QNX hu-omap 6.5.0 TI-OMAP5432-uEVM armle"), nil
	}
	// Simulate the head unit with real local shell/filesystem semantics.
	const missingUtilities = "printf() { return 126; }\nls() { return 126; }\nrmdir() { echo 'rmdir: cannot execute - No such file or directory' >&2; return 126; }\nmv() { return 126; }\n"
	cmd := strings.ReplaceAll(command, root, f.dir)
	if strings.HasSuffix(command, "/"+fileOpsName+" check") {
		start := strings.LastIndex(cmd, " && ")
		cmd = cmd[:start] + " && " + hostFileOps + " check"
	}
	if f.corruptStagedRead && strings.HasPrefix(command, "cat ") && strings.HasSuffix(command, "/new-SupraLink/SupraLink.xml") {
		return []byte("truncated upload"), nil
	}
	if strings.Contains(command, "find "+root+"/Plugins") {
		cmd += " | sed 's|" + f.dir + "|" + root + "|'"
	}
	if command == "/bin/sh -s" {
		input = bytes.ReplaceAll(input, []byte(root), []byte(f.dir))
		for _, operation := range []string{"check", "move", "unlock"} {
			input = bytes.ReplaceAll(input, []byte(`"$ops" `+operation), []byte("test_fileops "+operation))
		}
		guard := ""
		if f.failMapRename {
			guard = `case "$1:$2:$3" in move:*/new-MhdMaps:*/Plugins/MhdMaps) return 1;; esac; `
		}
		if f.failRemoveShiftDeck {
			guard = `case "$1:$2:$3" in move:*/Plugins/ShiftDeck:*/old-ShiftDeck) return 1;; esac; `
		}
		input = append([]byte(missingUtilities+"test_fileops() { "+guard+hostFileOps+" \"$@\"; }\n"), input...)
	}
	process := exec.Command("sh", "-c", missingUtilities+cmd)
	process.Stdin = bytes.NewReader(input)
	out, err := process.Output()
	if failure, ok := err.(*exec.ExitError); ok {
		return out, fmt.Errorf("%w: %s", err, bytes.TrimSpace(failure.Stderr))
	}
	return out, err
}

func TestInstallStagesThreeAndRestoresAfterFailedRename(t *testing.T) {
	assets := stockMenuFixture()
	for _, failure := range []bool{false, true} {
		t.Run(fmt.Sprint(failure), func(t *testing.T) {
			dir := shellFixtureDir(t)
			old := filepath.Join(dir, "Plugins", "SupraLink")
			if err := os.MkdirAll(old, 0755); err != nil {
				t.Fatal(err)
			}
			manifest := []byte("<plugin><name>SupraLink</name></plugin>")
			if err := os.WriteFile(filepath.Join(old, "SupraLink.manifest"), manifest, 0644); err != nil {
				t.Fatal(err)
			}
			tx, err := install(shellFixture{dir: dir, failMapRename: failure}, assets, "169.254.21.3", panel{1440, 540}, false, apps[:3]...)
			if failure {
				if err == nil || !strings.Contains(err.Error(), "Could not publish MhdMaps") {
					t.Fatalf("expected rollback, got %v", err)
				}
				got, e := os.ReadFile(filepath.Join(old, "SupraLink.manifest"))
				if e != nil || !bytes.Equal(got, manifest) {
					t.Fatal("original plugin was not restored", e)
				}
				for _, name := range []string{"ShiftDeck", "MhdMaps"} {
					if _, e := os.Stat(filepath.Join(dir, "Plugins", name)); !os.IsNotExist(e) {
						t.Fatalf("%s was published", name)
					}
				}
				if _, e := os.Stat(filepath.Join(dir, "GaugeDeck-install-lock")); !os.IsNotExist(e) {
					t.Fatalf("rollback left an install lock: %v", e)
				}
				if _, e := install(shellFixture{dir: dir}, assets, "169.254.21.3", panel{1440, 540}, false, apps[:3]...); e != nil {
					t.Fatalf("retry after rollback: %v", e)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			backup := filepath.Join(dir, filepath.Base(tx), "old-SupraLink", "SupraLink.manifest")
			got, e := os.ReadFile(backup)
			if e != nil || !bytes.Equal(got, manifest) {
				t.Fatal("backup was not preserved", e)
			}
			if _, e := os.Stat(filepath.Join(dir, "Plugins", "EngineCodes")); !os.IsNotExist(e) {
				t.Fatalf("unrelated EngineCodes menu was installed: %v", e)
			}
			for _, app := range apps[:3] {
				live := filepath.Join(dir, "Plugins", app.name)
				got, e := os.ReadFile(filepath.Join(live, "gateway-ip.txt"))
				if e != nil || string(got) != "169.254.21.3\n" {
					t.Fatalf("wrong gateway for %s", app.name)
				}
				xml, e := os.ReadFile(filepath.Join(live, app.name+".xml"))
				base, _ := assets.ReadFile("payload/" + app.name + "/" + app.name + ".xml")
				if e != nil || len(base) == 0 || !bytes.Equal(xml, base) {
					t.Fatal("expected firmware-scaled base layout", e)
				}
				f, e := os.Stat(filepath.Join(live, app.worker))
				if e != nil || f.Mode().Perm()&0111 == 0 {
					t.Fatalf("%s is not executable", app.worker)
				}
			}
		})
	}
}

type publicationFixture struct {
	shellFixture
	fault     string
	published bool
}

func (f *publicationFixture) run(cmd string, input []byte, limit int) ([]byte, error) {
	data, err := f.shellFixture.run(cmd, input, limit)
	if err != nil {
		return data, err
	}
	if cmd == "/bin/sh -s" {
		f.published = true
		if f.fault == "publication" {
			return nil, fmt.Errorf("connection lost")
		}
	} else if f.published && strings.HasPrefix(cmd, "cat "+root+"/Plugins/") {
		if f.fault == "readback" {
			return nil, fmt.Errorf("connection lost")
		}
		return []byte("mismatched bytes"), nil
	}
	return data, nil
}

func TestInstallationOutcomeAfterPublication(t *testing.T) {
	for _, fault := range []string{"publication", "readback", "mismatch"} {
		t.Run(fault, func(t *testing.T) {
			dir := shellFixtureDir(t)
			if err := os.Mkdir(filepath.Join(dir, "Plugins"), 0755); err != nil {
				t.Fatal(err)
			}
			f := &publicationFixture{shellFixture: shellFixture{dir: dir}, fault: fault}
			tx, err := install(f, bundled, "169.254.21.3", panel{1280, 480}, false, apps[0])
			result := installationOutcome(tx, err)
			if !f.published || err == nil || tx == "" || !strings.Contains(result.Message, tx) {
				t.Fatalf("missing publication or transaction details: %+v", result)
			}
			if fault == "mismatch" {
				if result.State != "" || !strings.Contains(result.Message, "differs") {
					t.Errorf("expected verified failure: %+v", result)
				}
			} else if result.State != "unconfirmed" || !strings.Contains(result.Message, "connection lost") {
				t.Errorf("expected unconfirmed installation: %+v", result)
			}
		})
	}
}

func TestStagedReadbackMismatchLeavesLivePluginsAlone(t *testing.T) {
	dir := shellFixtureDir(t)
	live := filepath.Join(dir, "Plugins", "SupraLink")
	if err := os.MkdirAll(live, 0755); err != nil {
		t.Fatal(err)
	}
	manifest := []byte("<plugin><name>SupraLink</name></plugin>")
	path := filepath.Join(live, "SupraLink.manifest")
	if err := os.WriteFile(path, manifest, 0644); err != nil {
		t.Fatal(err)
	}
	_, err := install(shellFixture{dir: dir, corruptStagedRead: true}, bundled, "169.254.21.3", panel{1280, 480}, false)
	if err == nil || !strings.Contains(err.Error(), "upload verification failed for SupraLink.xml") {
		t.Fatalf("expected upload verification failure, got %v", err)
	}
	actual, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(actual, manifest) {
		t.Fatal("existing plugin was changed", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "GaugeDeck-install-lock")); !os.IsNotExist(err) {
		t.Fatal("publication started after a failed staged readback", err)
	}
}

func TestPublicationLeavesAnExistingLockAlone(t *testing.T) {
	dir := shellFixtureDir(t)
	lock := filepath.Join(dir, "GaugeDeck-install-lock")
	if err := os.Mkdir(lock, 0755); err != nil {
		t.Fatal(err)
	}
	fixture := shellFixture{dir: dir}
	if _, err := fixture.run("/bin/sh -s", publicationScript(root+"/GaugeDeck-test"), 1024); err == nil || !strings.Contains(err.Error(), "lock already exists") {
		t.Fatalf("expected a lock error, got %v", err)
	}
	if _, err := os.Stat(lock); err != nil {
		t.Fatal(err)
	}
}

func TestBlockedInstallReportsPreviousTransactionWithoutChanges(t *testing.T) {
	dir := shellFixtureDir(t)
	lock := filepath.Join(dir, "GaugeDeck-install-lock")
	tx := filepath.Join(dir, "GaugeDeck-ae68da9e4a9d7ec9")
	for _, path := range []string{lock, filepath.Join(tx, "old-BoostDeck"), filepath.Join(tx, "new-ShiftDeck"), filepath.Join(dir, "Plugins", "BoostDeck")} {
		if err := os.MkdirAll(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	marker := filepath.Join(tx, "fresh-MhdMaps")
	if err := os.WriteFile(marker, nil, 0644); err != nil {
		t.Fatal(err)
	}
	newTx, err := install(shellFixture{dir: dir}, bundled, "169.254.21.3", panel{1280, 480}, true)
	if newTx != "" || err == nil {
		t.Fatalf("expected a read-only lock report, got %q, %v", newTx, err)
	}
	for _, line := range []string{"Lock type: directory", "Live app paths:", "BoostDeck: directory", "GaugeDeck-ae68da9e4a9d7ec9", "old-BoostDeck: directory", "new-ShiftDeck: directory", "fresh-MhdMaps: file"} {
		if !strings.Contains(err.Error(), line) {
			t.Fatalf("report missing %q: %v", line, err)
		}
	}
	for _, path := range []string{lock, filepath.Join(tx, "old-BoostDeck"), marker} {
		if _, err := os.Stat(path); err != nil {
			t.Fatal(err)
		}
	}
	transactions, err := filepath.Glob(filepath.Join(dir, "GaugeDeck-????????????????"))
	if err != nil || len(transactions) != 1 || transactions[0] != tx {
		t.Fatalf("blocked attempt created another transaction: %v, %v", transactions, err)
	}
}

func TestStagedOnlyLockRecoveryInstallsAllApps(t *testing.T) {
	assets := stockMenuFixture()
	dir := shellFixtureDir(t)
	lock := filepath.Join(dir, "GaugeDeck-install-lock")
	previous := filepath.Join(dir, "GaugeDeck-0123456789abcdef")
	for _, path := range []string{lock, filepath.Join(dir, "Plugins")} {
		if err := os.Mkdir(path, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, app := range apps {
		if err := os.MkdirAll(filepath.Join(previous, "new-"+app.name), 0755); err != nil {
			t.Fatal(err)
		}
	}
	partial := filepath.Join(dir, "GaugeDeck-fedcba9876543210", "new-BoostDeck")
	if err := os.MkdirAll(partial, 0755); err != nil {
		t.Fatal(err)
	}
	fixture := shellFixture{dir: dir}
	_, err := install(fixture, assets, "169.254.21.3", panel{1280, 480}, false)
	blocked, ok := err.(*blockedInstall)
	if !ok || !blocked.canRecover {
		t.Fatalf("expected a recoverable staged transaction: %v", err)
	}
	// Recheck on confirmation. A file appearing in the lock rules out recovery.
	guard := filepath.Join(lock, ".owner")
	if err := os.WriteFile(guard, []byte("active"), 0600); err != nil {
		t.Fatal(err)
	}
	_, err = install(fixture, assets, "169.254.21.3", panel{1280, 480}, true)
	if blocked, ok := err.(*blockedInstall); !ok || blocked.canRecover {
		t.Fatalf("expected a nonempty lock to block recovery: %v", err)
	}
	if err := os.Remove(guard); err != nil {
		t.Fatal(err)
	}
	if _, err := install(fixture, assets, "169.254.21.3", panel{1280, 480}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lock); !os.IsNotExist(err) {
		t.Fatal("install lock remains", err)
	}
	for _, app := range apps {
		if _, err := os.Stat(filepath.Join(previous, "new-"+app.name)); err != nil {
			t.Fatal("previous staging was changed", err)
		}
		if worker, err := os.Stat(filepath.Join(dir, "Plugins", app.name, app.worker)); err != nil || worker.Mode().Perm()&0111 == 0 {
			t.Fatal("new worker is missing or not executable", err)
		}
	}
}

type compatibilityFixture struct {
	identifyOnly
	app, core []byte
	display   string
}

func (r compatibilityFixture) run(cmd string, _ []byte, _ int) ([]byte, error) {
	switch cmd {
	case "cat /opt/sys/etc/nbt_version.txt":
		return []byte(r.version), nil
	case "uname -a":
		return []byte("QNX hu-omap 6.5.0 2015/12/01 TI-OMAP5432-uEVM armle\n"), nil
	case "cat /opt/hmi/ID5/lib/" + appFramework:
		return r.app, nil
	case "cat /opt/hmi/ID5/lib/" + coreFramework:
		return r.core, nil
	case "LD_LIBRARY_PATH=/opt/sys/lib:/lib:/usr/lib /opt/sys/bin/LayerManagerControl get screen 0":
		return []byte(r.display), nil
	}
	if strings.HasPrefix(cmd, "for f in ") {
		return []byte("#Coded is: def,1180_480,touch_screen\n"), nil
	}
	if strings.HasPrefix(cmd, "test -d "+root) {
		return nil, nil
	}
	r.t.Fatalf("unexpected check: %s", cmd)
	return nil, nil
}

func TestInspectionRequiresMatchingFrameworksAndActivePanel(t *testing.T) {
	const version = "NBTevo_N18032I"
	fixture := compatibilityFixture{
		identifyOnly: identifyOnly{version, t},
		app:          []byte("app framework"), core: []byte("core framework"),
		display: "- resolution: x=1440, y=540\n",
	}
	saved := profiles[version]
	profiles[version] = frameworkPair{digest(fixture.app), digest(fixture.core)}
	defer func() { profiles[version] = saved }()
	input := vehicleInput{Head: "169.254.21.10", Gateway: "169.254.21.3"}
	reportsHead := func(_, _ string) (string, error) { return input.Head, nil }
	got := inspect(fixture, input, reportsHead)
	if !got.Ready || got.screen != (panel{1440, 540}) || !strings.Contains(got.Touch, "Touch coded") {
		t.Fatal(got)
	}
	mismatch := fixture
	mismatch.core = []byte("other core")
	if got := inspect(mismatch, input, reportsHead); got.Ready || !strings.Contains(got.Result, coreFramework) {
		t.Fatal(got)
	}
	fixture.display = ""
	if got := inspect(fixture, input, reportsHead); got.Ready || got.Display != "Unknown" {
		t.Fatal(got)
	}
	input.DisplayResolution = "1280x480"
	if got := inspect(fixture, input, reportsHead); !got.Ready || got.screen != (panel{1280, 480}) || !strings.Contains(got.Display, "manual") {
		t.Fatal(got)
	}
	if got := inspect(mismatch, input, reportsHead); got.Ready {
		t.Fatal(got)
	}
	fixture.display = "- resolution: x=1920, y=720\n"
	if got := inspect(fixture, input, reportsHead); got.Ready || !strings.Contains(got.Result, "differs") {
		t.Fatal(got)
	}
	input.DisplayResolution = "1920x720"
	if got := inspect(fixture, input, reportsHead); !got.Ready || got.screen != (panel{1920, 720}) {
		t.Fatal(got)
	}
	input.DisplayResolution = ""
	if got := inspect(fixture, input, reportsHead); !got.Ready || got.Display != "1920 × 720" {
		t.Fatal(got)
	}
	fixture.display = ""
	input.DisplayResolution = "1600x600"
	if got := inspect(fixture, input, reportsHead); got.Ready || !strings.Contains(got.Result, "bundled") {
		t.Fatal(got)
	}
	input.DisplayResolution = "800x720"
	if got := inspect(fixture, input, reportsHead); got.Ready || !strings.Contains(got.Result, "bundled") {
		t.Fatal(got)
	}
	input.DisplayResolution = ""
	fixture.display = "- resolution: x=800, y=480\n"
	if got := inspect(fixture, input, reportsHead); !got.Ready || got.screen != (panel{800, 480}) {
		t.Fatal(got)
	}
	if got := inspect(fixture, input, func(_, _ string) (string, error) { return "", fmt.Errorf("connection refused") }); got.Ready || !strings.Contains(got.Result, "port 6801") {
		t.Fatal(got)
	}
	if got := inspect(fixture, input, func(_, _ string) (string, error) { return "169.254.21.100", nil }); got.Ready || !strings.Contains(got.Result, "different head unit") {
		t.Fatal(got)
	}
}

func TestAppSelectionPublishesOnlyChosenApps(t *testing.T) {
	selection, err := choose([]string{"BoostDeck", "EngineCodes"})
	if err != nil {
		t.Fatal(err)
	}
	script := string(publicationScript(root+"/GaugeDeck-test", selection...))
	if !strings.Contains(script, "BoostDeck:boostdeck-collector-qnx EngineCodes:engine-codes-qnx") || strings.Contains(script, "MhdMaps") {
		t.Fatal("publication does not match selection")
	}
	if _, err := choose([]string{"MhdMaps", "MhdMaps"}); err == nil {
		t.Fatal("accepted duplicate app")
	}
	if _, err := choose([]string{"BadApp"}); err == nil {
		t.Fatal("accepted unknown app")
	}
}

func TestUninstallBacksUpSelectionAndRollsBackAfterFailure(t *testing.T) {
	selection, err := selectMenus([]string{"BoostDeck", "ShiftDeck"}, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint(fail), func(t *testing.T) {
			dir := shellFixtureDir(t)
			for _, app := range []plugin{selection[0], selection[1], {name: "OtherApp", connector: "99"}} {
				folder := filepath.Join(dir, "Plugins", app.name)
				if err := os.MkdirAll(folder, 0755); err != nil {
					t.Fatal(err)
				}
				data := fmt.Sprintf("<plugin><name>%s</name><config><dependencies><pluginAppConnector><id>%s</id></pluginAppConnector></dependencies></config></plugin>", app.name, app.connector)
				if err := os.WriteFile(filepath.Join(folder, app.name+".manifest"), []byte(data), 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(folder, "gateway-ip.txt"), []byte("169.254.20.4\n"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			backup, count, err := uninstall(shellFixture{dir: dir, failRemoveShiftDeck: fail}, selection)
			if fail && err == nil || !fail && (err != nil || count != 2) {
				t.Fatalf("uninstall returned %q, %d, %v", backup, count, err)
			}
			for _, name := range []string{"BoostDeck", "ShiftDeck", "OtherApp"} {
				folder := filepath.Join(dir, "Plugins", name)
				if !fail && name != "OtherApp" {
					if _, err := os.Stat(folder); !os.IsNotExist(err) {
						t.Fatalf("active folder still present: %s, %v", folder, err)
					}
					folder = filepath.Join(dir, filepath.Base(backup), "old-"+name)
				}
				if got, err := os.ReadFile(filepath.Join(folder, "gateway-ip.txt")); err != nil || string(got) != "169.254.20.4\n" {
					t.Fatalf("settings unavailable for %s: %q, %v", name, got, err)
				}
			}
			if _, err := os.Stat(filepath.Join(dir, filepath.Base(installLock))); !os.IsNotExist(err) {
				t.Fatalf("transaction left its lock: %v", err)
			}
		})
	}
}

func TestInstallLaunchDeckAndHUD(t *testing.T) {
	assets := stockMenuFixture()
	selection, err := choose([]string{"LaunchDeck", "HudTest"})
	if err != nil {
		t.Fatal(err)
	}
	dir := shellFixtureDir(t)
	_, err = install(shellFixture{dir: dir}, assets, "169.254.21.3", panel{1440, 540}, false, selection...)
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range selection {
		live := filepath.Join(dir, "Plugins", app.name)
		worker, err := os.Stat(filepath.Join(live, app.worker))
		if err != nil || worker.Mode().Perm()&0111 == 0 {
			t.Fatalf("%s worker not executable: %v", app.name, err)
		}
	}
	launch := filepath.Join(dir, "Plugins", "LaunchDeck")
	want, err := assets.ReadFile("payload/LaunchDeck/LaunchDeck.xml")
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(launch, "LaunchDeck.xml"))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("incorrect LaunchDeck layout: %v", err)
	}
}

func TestCompactInstallStagesHUDMenuAndDashboardArtwork(t *testing.T) {
	assets := stockMenuFixture()
	for _, size := range []panel{{800, 480}, {960, 480}} {
		t.Run(size.String(), func(t *testing.T) {
			selection, err := choose([]string{"BoostDeck", "HudTest", "WarmDeck", "HybridDeck", "MgFlasher"})
			if err != nil {
				t.Fatal(err)
			}
			dir := shellFixtureDir(t)
			_, err = install(shellFixture{dir: dir}, assets, "169.254.21.3", size, false, selection...)
			if err != nil {
				t.Fatal(err)
			}
			sizeDir := fmt.Sprintf("%dx%d", size.width, size.height)
			for _, name := range []string{
				"BoostDeck/BoostDeck.xml", "BoostDeck/BoostDeck_ALL_Images.zip", "HudTest/HudTest.xml",
				"WarmDeck/WarmDeck.xml", "WarmDeck/WarmDeck_ALL_Images.zip",
				"HybridDeck/HybridDeck.xml", "HybridDeck/HybridDeck_ALL_Images.zip",
				"MgFlasher/MgFlasher.xml", "MgFlasher/MgFlasher_ALL_Images.zip",
			} {
				want, err := assets.ReadFile("payload/layouts/" + sizeDir + "/" + filepath.Base(name))
				if err != nil {
					t.Fatal(err)
				}
				got, err := os.ReadFile(filepath.Join(dir, "Plugins", name))
				if err != nil || !bytes.Equal(want, got) {
					t.Fatalf("wrong compact file %s: %v", name, err)
				}
			}
		})
	}
}

func TestCaptureOnlyProfileMatchesWithoutEnablingInstall(t *testing.T) {
	const version = "NBTevo_J16383I"
	if !captureOnly[version] || captureOnly["NBTevo_O18184I"] {
		t.Fatal("unexpected capture-only status")
	}
	fixture := compatibilityFixture{
		identifyOnly: identifyOnly{version, t},
		app:          []byte("app"), core: []byte("core"),
	}
	saved := profiles[version]
	profiles[version] = frameworkPair{digest(fixture.app), digest(fixture.core)}
	defer func() { profiles[version] = saved }()
	got := inspect(fixture, vehicleInput{}, checkGateway)
	if got.Ready || !strings.Contains(got.Result, "matches the submitted framework fingerprints") {
		t.Fatalf("unexpected capture-only inspection result: %+v", got)
	}
	if profiles["NBTevo_W20204I"] != profiles["NBTevo_V20153I"] || captureOnly["NBTevo_W20204I"] {
		t.Fatal("W20204I should reuse the verified V20153I framework pair")
	}
}

type splitFirmwareFixture struct {
	compatibilityFixture
	jacintoVersion string
}

func (r splitFirmwareFixture) run(cmd string, input []byte, limit int) ([]byte, error) {
	if cmd == "cat /etc/nbt_version.txt" {
		return []byte(r.jacintoVersion), nil
	}
	return r.compatibilityFixture.run(cmd, input, limit)
}

func TestSplitFirmwarePrefersJacintoScreenVersion(t *testing.T) {
	const version = "NBTevo_Y22292I"
	fixture := splitFirmwareFixture{
		compatibilityFixture: compatibilityFixture{
			identifyOnly: identifyOnly{"NBTevo_Z24000I", t},
			app:          []byte("app"), core: []byte("core"),
			display: "- resolution: x=1280, y=480",
		},
		jacintoVersion: "NBTevo Y22292I\n",
	}
	saved := profiles[version]
	profiles[version] = frameworkPair{digest(fixture.app), digest(fixture.core)}
	defer func() { profiles[version] = saved }()
	in := vehicleInput{Split: true, Head: "169.254.21.10", Gateway: "169.254.21.3"}
	gateway := func(_, _ string) (string, error) { return in.Head, nil }
	for _, entered := range []string{"", "nbtevo y22292i", version} {
		in.Version = entered
		if got := inspect(fixture, in, gateway); !got.Ready || got.Version != version {
			t.Fatalf("%q: %+v", entered, got)
		}
	}
}

func TestInspectUsesApprovedFrameworkPairForFirmwareVariants(t *testing.T) {
	app, core := []byte("approved app"), []byte("approved core")
	profile, only := "NBTevo_V20153I", "NBTevo_J16383I"
	savedProfile, savedOnly := profiles[profile], profiles[only]
	profiles[profile] = frameworkPair{digest(app), digest(core)}
	profiles[only] = frameworkPair{digest(app), digest([]byte("capture-only core"))}
	defer func() {
		profiles[profile], profiles[only] = savedProfile, savedOnly
	}()
	in := vehicleInput{Head: "169.254.21.10", Gateway: "169.254.21.3"}
	gateway := func(_, _ string) (string, error) { return in.Head, nil }
	for _, tc := range []struct {
		name, version string
		app, core     []byte
		ready         bool
	}{
		{"unlisted exact pair", "NBTevo_Z24000I", app, core, true},
		{"listed variant exact pair", "NBTevo_W20204I", app, core, true},
		{"only app matches", "NBTevo_Z24000I", app, []byte("other core"), false},
		{"only core matches", "NBTevo_Z24000I", []byte("other app"), core, false},
		{"capture-only pair", "NBTevo_Z24000I", app, []byte("capture-only core"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := compatibilityFixture{
				identifyOnly: identifyOnly{tc.version, t},
				app:          tc.app, core: tc.core, display: "- resolution: x=1280, y=480",
			}
			got := inspect(fixture, in, gateway)
			if got.Ready != tc.ready || got.Version != tc.version {
				t.Fatalf("unexpected inspection: %+v", got)
			}
		})
	}
}
