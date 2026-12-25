package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

//go:embed payload/SupraLink payload/tools/gaugedeck-fileops
var bundled embed.FS

const (
	root        = "/var/opt/hmi/data/ID5"
	installLock = root + "/GaugeDeck-install-lock"
	fileOpsName = "gaugedeck-fileops"
)

// Plugins in the system partition. The HMI loads both folders, so a
// connector or plugin name must be unique across them.
const systemPlugins = "/opt/hmi/ID5/data/ro/Plugins"

// Before SupraLink had its own folder, this installer put it into
// BoostDeck's. Installing SupraLink now retires that copy.
const legacySlot = "BoostDeck"

// The NBTApps package of SupraLink. The NBTApps agent keeps a record of the
// files it placed, so this installer does not write over them.
var nbtappsPackage = "/var/opt/nbtapp/apps/com.github.kchan438.supralink"

type vehicleInput struct {
	registry                                                      *firmwareRegistry
	Head, Gateway, Local, Version, Fingerprint, DisplayResolution string
	ServicePassword                                               string
	WiFi, Split                                                   bool
}

type inspection struct {
	Version, Result, Fingerprint, Display, Touch string
	Ready, CanRecover                            bool
	screen                                       panel
	frameworks                                   frameworkPair
}

var firmwarePattern = regexp.MustCompile(`(?i)\bNBTevo(?:_|[ \t]+)([a-z][0-9]{5}[a-z])\b`)

func firmwareName(text string) string {
	m := firmwarePattern.FindStringSubmatch(text)
	if len(m) == 2 {
		return "NBTevo_" + strings.ToUpper(m[1])
	}
	return ""
}

func sshConnect(in vehicleInput) (*ssh.Client, net.Conn, string, error) {
	c, err := enetDial(in.Local, in.Head, "22", 4*time.Second)
	if err != nil {
		return nil, nil, "", fmt.Errorf("could not reach head unit SSH: %w", err)
	}
	return sshHandshake(c, in, openLocalAgent)
}

type agentConnection interface {
	io.ReadWriteCloser
	SetDeadline(time.Time) error
}

func localKeyStatus(openAgent func() (agentConnection, error)) string {
	c, err := openAgent()
	if err != nil {
		return "This PC has no available SSH agent. A saved-key login is unavailable."
	}
	defer c.Close()
	if err := c.SetDeadline(time.Now().Add(2 * time.Second)); err == nil {
		keys, err := agent.NewClient(c).List()
		if err == nil {
			if len(keys) == 0 {
				return "The SSH agent on this PC has no keys loaded."
			}
			return "This PC has a key available. Use Check compatibility at the car to see whether the head unit accepts it."
		}
	}
	return "The SSH agent on this PC could not report its available keys."
}

func sshHandshake(c net.Conn, in vehicleInput, openAgent func() (agentConnection, error)) (*ssh.Client, net.Conn, string, error) {
	config := &ssh.ClientConfig{
		User: "root",
		Config: ssh.Config{
			KeyExchanges: append(append([]string{}, ssh.SupportedAlgorithms().KeyExchanges...),
				"diffie-hellman-group14-sha1", "diffie-hellman-group1-sha1"),
			Ciphers: append(append([]string{}, ssh.SupportedAlgorithms().Ciphers...), "aes128-cbc", "aes256-cbc", "3des-cbc"),
			MACs:    append(append([]string{}, ssh.SupportedAlgorithms().MACs...), "hmac-sha1", "hmac-sha1-96"),
		},
		HostKeyAlgorithms: append(append([]string{}, ssh.SupportedAlgorithms().HostKeys...), "ssh-rsa", "ssh-dss"),
	}
	// Some head units pause about 15 seconds before they answer the first
	// authentication request, probably while sshd looks up the client's name
	// without a DNS server on the ENET link.
	deadline := time.Now().Add(30 * time.Second)
	var localAgent agentConnection
	defer func() {
		if localAgent != nil {
			localAgent.Close()
		}
	}()
	if in.ServicePassword != "" && in.Fingerprint != "" {
		config.Auth = []ssh.AuthMethod{ssh.Password(in.ServicePassword)}
	} else if in.Fingerprint != "" {
		config.Auth = []ssh.AuthMethod{ssh.PublicKeysCallback(func() ([]ssh.Signer, error) {
			// The SSH client calls this only after verifying the server's host key.
			connection, err := openAgent()
			if err != nil {
				return nil, nil
			}
			localAgent = connection
			if err := localAgent.SetDeadline(deadline); err != nil {
				return nil, nil
			}
			// An agent can be unavailable or locked even after opening its pipe.
			signers, _ := agent.NewClient(localAgent).Signers()
			return signers, nil
		})}
	}
	var observed string
	config.HostKeyCallback = func(_ string, _ net.Addr, key ssh.PublicKey) error {
		observed = ssh.FingerprintSHA256(key)
		if observed != in.Fingerprint {
			return errors.New("SSH fingerprint has not been confirmed")
		}
		return nil
	}
	_ = c.SetDeadline(deadline)
	conn, channels, requests, err := ssh.NewClientConn(c, net.JoinHostPort(in.Head, "22"), config)
	if err != nil {
		c.Close()
		return nil, nil, observed, err
	}
	return ssh.NewClient(conn, channels, requests), c, observed, nil
}

type remote struct {
	client         *ssh.Client
	socket         net.Conn
	split          bool
	commandTimeout time.Duration
}

type bounded struct {
	data  bytes.Buffer
	limit int
}

func (b *bounded) Write(p []byte) (int, error) {
	if b.data.Len()+len(p) > b.limit {
		return 0, errors.New("SSH response exceeded expected size")
	}
	return b.data.Write(p)
}

func (r remote) run(cmd string, input []byte, limit int) ([]byte, error) {
	if r.split && cmd != "cat /etc/nbt_version.txt" {
		direct := r
		direct.split = false
		routed := "on -f hu-omap /bin/sh -c '" + strings.ReplaceAll(cmd, "'", "'\\''") + "'"
		return direct.run(routed, input, limit)
	}
	timeout := r.commandTimeout
	if timeout == 0 {
		timeout = 8 * time.Second
	}
	_ = r.socket.SetDeadline(time.Now().Add(timeout))
	s, err := r.client.NewSession()
	if err != nil {
		return nil, err
	}
	defer s.Close()
	out, stderr := bounded{limit: limit}, bounded{limit: 2048}
	s.Stdin = bytes.NewReader(input)
	s.Stdout, s.Stderr = &out, &stderr
	if err = s.Run(cmd); err != nil {
		if r.commandTimeout == 0 {
			out.data.Reset()
		}
		if detail := strings.TrimSpace(stderr.data.String()); detail != "" {
			return out.data.Bytes(), fmt.Errorf("%w: %s", err, detail)
		}
		return out.data.Bytes(), err
	}
	return out.data.Bytes(), nil
}

const appFramework = "libAppFramework.A.so"
const coreFramework = "libCoreFramework.A.so"

type frameworkPair struct{ app, core string }

type remoteRunner interface {
	run(cmd string, input []byte, limit int) ([]byte, error)
}

func isNBTPlatform(info []byte) bool {
	platform := strings.Fields(string(info))
	return len(platform) >= 4 && platform[0] == "QNX" && platform[2] == "6.5.0" && platform[len(platform)-1] == "armle"
}

func inspect(r remoteRunner, in vehicleInput, gatewayCheck func(string, string) (string, error), selection ...plugin) inspection {
	result := inspection{Fingerprint: in.Fingerprint}
	detected := ""
	if in.Split {
		versionFile, err := r.run("cat /etc/nbt_version.txt", nil, 1024)
		if err == nil {
			detected = firmwareName(string(versionFile))
		}
	}
	if detected == "" {
		versionFile, err := r.run("cat /opt/sys/etc/nbt_version.txt", nil, 1024)
		if err == nil {
			detected = firmwareName(string(versionFile))
		}
	}
	entered := firmwareName(in.Version)
	if in.Version != "" && (entered == "" || firmwarePattern.FindString(in.Version) != in.Version) {
		result.Result = "Enter the full NBTevo code shown on iDrive."
		return result
	}
	if detected != "" && entered != "" && entered != detected {
		result.Version = detected
		result.Result = "The entered version differs from the version reported over SSH."
		return result
	}
	result.Version = detected
	if result.Version == "" {
		result.Version = entered
	}
	if result.Version == "" {
		result.Result = "The head unit did not expose the screen version over SSH. Enter the full code shown in iDrive and check again."
		return result
	}
	info, err := r.run("uname -a", nil, 1024)
	if err != nil || !isNBTPlatform(info) {
		result.Result = "The head unit must report QNX 6.5.0 ARM."
		return result
	}
	actual := &result.frameworks
	for _, framework := range []struct {
		name string
		hash *string
	}{{appFramework, &actual.app}, {coreFramework, &actual.core}} {
		raw, err := r.run("cat /opt/hmi/ID5/lib/"+framework.name, nil, 4<<20)
		if err != nil || len(raw) == 0 {
			result.Result = "Could not read " + framework.name + " over SSH. Check the head-unit IP and temporary SSH access."
			return result
		}
		*framework.hash = digest(raw)
	}
	display, err := r.run("LD_LIBRARY_PATH=/opt/sys/lib:/lib:/usr/lib /opt/sys/bin/LayerManagerControl get screen 0", nil, 8192)
	if err == nil {
		result.screen = readPanel(display)
	}
	result.Display = result.screen.String()
	registry := in.registry
	if registry == nil {
		registry = &compatibilityRegistry
	}
	// SupraLink installs on any iDrive 6 software, although it is tested on
	// NBTevo_T24081I only. Its framework pair goes into the compatibility
	// report; the other dashboards still need an approved pair.
	anySoftware := onlySupraLink(selection)
	if len(selection) > 0 && !anySoftware && registry.conflicts(result) {
		result.Result = "These framework hashes differ from the reference for " + result.Version + ". Repeat Check compatibility and report the pair if the result repeats."
		return result
	}
	if !anySoftware && !approvedFrameworkPair(*actual) {
		profile, listed := profiles[result.Version]
		switch {
		case listed && *actual == profile && captureOnly[result.Version]:
			result.Result = result.Version + " matches the submitted framework fingerprints. This firmware still needs a native ABI check and parked runtime validation before installation."
		case listed:
			name := coreFramework
			if actual.app != profile.app {
				name = appFramework
			}
			result.Result = "The on-car framework fingerprint for " + name + " differs from the listed profile, and the pair has no approved match. Review the compatibility report."
		default:
			result.Result = result.Version + " has no approved framework pair for this dashboard. Submit the compatibility report for review."
		}
		return result
	}
	if in.DisplayResolution != "" {
		selected := manualPanel(in.DisplayResolution)
		if !selected.supported() {
			result.Result = "Choose a bundled display resolution."
			return result
		}
		if result.screen != (panel{}) && result.screen != selected {
			result.Result = "The manual resolution differs from the active iDrive resolution. Choose the detected resolution or use Automatic."
			return result
		}
		result.screen = selected
		result.Display = result.screen.String() + " (manual selection)"

	} else if !result.screen.automatic() {
		result.Result = "Choose the known iDrive resolution manually, then check compatibility again."
		return result
	}
	if err := customTarget(result.Version, result.screen, selection); err != nil {
		result.Result = err.Error()
		return result
	}
	if len(selection) > 0 && !anySoftware && (profiles[result.Version] != *actual || captureOnly[result.Version]) {
		result.Result = "This dashboard requires an approved framework pair for " + result.Version + "."
		return result
	}
	coding, _ := r.run(`for f in /var/opt/conn/carplay/carplay.ini /fs/sda1/opt/conn/carplay/carplay.ini; do if test -r "$f"; then sed -n '/^#Coded is:/p' "$f"; break; fi; done`, nil, 1024)
	result.Touch = "Touch coding unknown. Use the iDrive controller to navigate."
	if touchCoding.Match(coding) {
		result.Touch = "Touch coded for factory CarPlay. Tap behavior in the gauge menus needs a parked check."
	}
	if _, err := usableIP(in.Gateway); err != nil || (in.Gateway == in.Head && !in.WiFi) {
		result.Result = "Enter separate head unit and diagnostic gateway ENET addresses."
		return result
	}
	if !in.WiFi {
		hu, err := gatewayCheck(in.Local, in.Gateway)
		if err != nil {
			result.Result = "Could not reach the diagnostic gateway on port 6801. Check the gateway IP and ENET connection."
			return result
		}
		if hu != "" && hu != in.Head && !in.Split && !isStandardHeadPair(hu, in.Head) {
			result.Result = "The gateway reports a different head unit IP. Check the ENET connection."
			return result
		}
	}
	if _, err := r.run("test -d "+root+" && test ! -L "+root+" && test -w "+root+" && test ! -L "+root+"/Plugins && { test ! -e "+root+"/Plugins || { test -d "+root+"/Plugins && test -w "+root+"/Plugins; }; }", nil, 128); err != nil {
		result.Result = "The expected writable ID5 Plugins folder is unavailable."
		return result
	}
	result.Result = "Frameworks matched. The selected apps are ready to stage."
	if anySoftware {
		result.Result = "SupraLink is ready to stage."
	}
	result.Ready = true
	return result
}

func digest(b []byte) string { sum := sha256.Sum256(b); return hex.EncodeToString(sum[:]) }

type plugin struct{ name, worker, connector string }

var apps = []plugin{
	{"SupraLink", "supralink-collector-qnx", "130"},
	{"ShiftDeck", "shift-deck-qnx", "104"},
	{"MhdMaps", "mhd-maps-qnx", "103"},
	{"Bootmod3Suite", "bootmod3-qnx", "111"},
	{"MgFlasher", "mgflasher-qnx", "116"},
	{"EngineCodes", "engine-codes-qnx", "102"},
	{"XDriveControl", "xdrive-control-qnx", "112"},
	{"RoadJet", "road-jet-qnx", "217"},
	{"BEAMer", "beamer-qnx", "218"},
	{"LaunchDeck", "shift-deck-qnx", "120"},
	{"HudTest", "hud-shape-qnx", "107"},
	{"WarmDeck", "warmdeck-collector-qnx", "115"},
	{"HybridDeck", "hybriddeck-collector-qnx", "117"},
	{legacySlot, "boostdeck-collector-qnx", "100"},
}

// SupraLink keeps these files in its plugin folder. An upgrade carries them
// over from the previous SupraLink, including one in the legacy BoostDeck slot.
var supraLinkSettings = []string{"tire-profile", "supralink.prefs", "warning-limits", "bar-colors", "value-display", "peak-markers", "shift-points", "head-unit-stats", "free-notice"}

func checkAppLayouts(screen panel, selection []plugin) error {
	for _, app := range selection {
		if (app.name == "RoadJet" || app.name == "BEAMer") && screen != (panel{1280, 480}) {
			return fmt.Errorf("%s currently requires a 1280 × 480 iDrive display", app.name)
		}
	}
	return nil
}

func (p plugin) usesImages() bool {
	return p.name != "XDriveControl" && p.name != "HudTest" && p.name != fullRuntime && !strings.HasPrefix(p.name, "ID6Full")
}

func (p plugin) executables() []string {
	if p.name == fullRuntime {
		return runtimeWorkers
	}
	if p.worker == "" {
		return nil
	}
	if p.name == "MhdMaps" {
		return []string{p.worker, "exhaust-flap-worker-qnx"}
	}
	return []string{p.worker}
}

type manifest struct {
	Name      string `xml:"name"`
	Connector string `xml:"config>dependencies>pluginAppConnector>id"`
	WidgetDB  string `xml:"config>parameters>WidgetDBFile"`
}

const widgetDB = "SupraLink_ALL_Widgets.zip"

func manifestUsesWidgetDB(data []byte) (bool, error) {
	var spec manifest
	if err := xml.Unmarshal(data, &spec); err != nil {
		return false, fmt.Errorf("invalid dashboard manifest: %w", err)
	}
	switch strings.TrimSpace(spec.WidgetDB) {
	case "":
		return false, nil
	case "{pluginDir}/" + widgetDB:
		return true, nil
	default:
		return false, fmt.Errorf("unsupported widget database %q", spec.WidgetDB)
	}
}

var pluginPath = regexp.MustCompile(`^(/var/opt/hmi/data/ID5/Plugins|/opt/hmi/ID5/data/ro/Plugins)/[A-Za-z0-9_.+/-]+\.manifest$`)

func checkConnectors(r remoteRunner, selection ...plugin) error {
	if len(selection) == 0 {
		selection = apps
	}
	list, err := r.run("{ test ! -L "+root+"/Plugins && { test ! -d "+root+"/Plugins || find "+root+"/Plugins -name '*.manifest' -type f; } && { test ! -d "+systemPlugins+" || find "+systemPlugins+" -name '*.manifest' -type f; }; }", nil, 32768)
	if err != nil {
		return fmt.Errorf("could not inspect existing plugins: %w", err)
	}
	for _, path := range strings.Fields(string(list)) {
		if !pluginPath.MatchString(path) || strings.Contains(path, "..") {
			return errors.New("unexpected existing plugin path")
		}
		raw, err := r.run("cat "+path, nil, 65536)
		if err != nil {
			return err
		}
		var m manifest
		if err = xml.Unmarshal(raw, &m); err != nil {
			return fmt.Errorf("could not validate existing manifest %s", path)
		}
		for _, app := range selection {
			own := path == root+"/Plugins/"+app.name+"/"+app.name+".manifest"
			if app.connector != "" && strings.TrimSpace(m.Connector) == app.connector && (m.Name != app.name || !own) {
				return fmt.Errorf("connector %s is already used by %s", app.connector, path)
			}
			if app.name == apps[0].name && strings.TrimSpace(m.Name) == app.name && !own {
				return fmt.Errorf("%s is already installed in %s", app.name, path)
			}
		}
	}
	return nil
}

// legacySupraLink reports whether the BoostDeck folder holds SupraLink, as
// installed before SupraLink had a folder of its own, rather than BoostDeck.
func legacySupraLink(r remoteRunner) (bool, error) {
	live := root + "/Plugins/" + legacySlot
	layout := live + "/" + legacySlot + ".xml"
	raw, err := r.run("test ! -L "+live+" && { test ! -d "+live+" || test ! -L "+layout+" && { test ! -f "+layout+" || cat "+layout+"; }; }", nil, 4<<20)
	if err != nil {
		return false, fmt.Errorf("could not inspect the %s folder: %w", legacySlot, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return false, nil
	}
	var description struct {
		Apps []struct {
			Text string `xml:"text,attr"`
		} `xml:"pluginApp"`
	}
	if err := xml.Unmarshal(raw, &description); err != nil {
		return false, fmt.Errorf("could not read the %s layout: %w", legacySlot, err)
	}
	return len(description.Apps) == 1 && description.Apps[0].Text == "SupraLink", nil
}

func (app plugin) payloadFiles(source fs.FS, screen panel, gateway string) (map[string][]byte, error) {
	files, err := fs.ReadDir(source, "payload/"+app.name)
	if err != nil {
		return nil, err
	}
	filesData := map[string][]byte{"gateway-ip.txt": []byte(gateway + "\n")}
	executables := app.executables()
	expected := append([]string{app.name + ".manifest", app.name + ".xml", "lib" + app.name + ".so"}, executables...)
	if app.name == fullRuntime {
		expected = executables
		filesData["screen-size.txt"] = []byte(fmt.Sprintf("%d %d\n", screen.width, screen.height))
		filesData["panel.txt"] = []byte(fmt.Sprintf("%dx%d\n", screen.width, screen.height))
		filesData["supralink-runtime.txt"] = []byte("iDriveDeck 0.7.18\n")
	}
	if app.usesImages() {
		expected = append(expected, app.name+"_ALL_Images.zip")
	}
	if app.name == "SupraLink" {
		raw, err := fs.ReadFile(source, dashboardPayload+"SupraLink.manifest")
		if err != nil {
			return nil, err
		}
		hasWidgets, err := manifestUsesWidgetDB(raw)
		if err != nil {
			return nil, err
		}
		if hasWidgets {
			expected = append(expected, widgetDB)
		}
	}
	for _, file := range files {
		name := file.Name()
		if !slices.Contains(expected, name) {
			return nil, errors.New("unexpected file in embedded payload")
		}
		data, err := fs.ReadFile(source, "payload/"+app.name+"/"+name)
		if err != nil {
			return nil, err
		}
		if screen.compact() && !strings.HasPrefix(app.name, "ID6Full") && app.name != "XDriveControl" && (name == app.name+".xml" || name == app.name+"_ALL_Images.zip") {
			data, err = fs.ReadFile(source, fmt.Sprintf("payload/layouts/%dx%d/%s", screen.width, screen.height, name))
			if err != nil {
				return nil, fmt.Errorf("missing bundled layout for %s: %w", app.name, err)
			}
		}
		filesData[name] = data
	}
	for _, required := range expected {
		if len(filesData[required]) == 0 {
			return nil, errors.New("embedded payload is incomplete")
		}
	}
	return filesData, nil
}

var errInstallUnconfirmed = errors.New("The dashboard may already be installed. Check the head unit before retrying.")

type blockedInstall struct {
	report     string
	canRecover bool
}

func (e *blockedInstall) Error() string {
	return "The install lock already exists.\n\n" + e.report
}

func install(r remoteRunner, source fs.FS, gateway string, screen panel, recoverLock bool, selection ...plugin) (string, error) {
	return installWithProgress(r, source, gateway, screen, recoverLock, nil, selection...)
}

func installWithProgress(r remoteRunner, source fs.FS, gateway string, screen panel, recoverLock bool, progress func(int, string), selection ...plugin) (string, error) {
	return installWithBackup(r, source, gateway, screen, recoverLock, progress, nil, selection...)
}

func installWithBackup(r remoteRunner, source fs.FS, gateway string, screen panel, recoverLock bool, progress func(int, string), saved func(string), selection ...plugin) (string, error) {
	if progress == nil {
		progress = func(int, string) {}
	}
	progress(20, "Preparing the dashboard installation")
	if len(selection) == 0 {
		selection = apps
	}
	if _, err := usableIP(gateway); err != nil {
		return "", err
	}
	if !screen.supported() {
		return "", errors.New("no supported display layout was selected")
	}
	if err := checkAppLayouts(screen, selection); err != nil {
		return "", err
	}
	lockCheck := "if test -e " + installLock + " || test -L " + installLock + "; then echo locked; fi"
	lock, err := r.run(lockCheck, nil, 512)
	if err != nil {
		return "", fmt.Errorf("install lock check failed: %w", err)
	}
	locked := strings.TrimSpace(string(lock)) == "locked"
	if locked {
		state, report, err := inspectInstallLock(r, "")
		if err != nil {
			return "", fmt.Errorf("could not inspect the existing install lock: %w", err)
		}
		if !recoverLock || state != "staged-only" {
			return "", &blockedInstall{report: report, canRecover: state == "staged-only"}
		}
	} else if len(bytes.TrimSpace(lock)) != 0 {
		return "", errors.New("unexpected response from the install-lock check")
	}
	if err := checkConnectors(r, selection...); err != nil {
		return "", err
	}
	entries := publicationEntries(selection)
	if slices.Contains(selection, apps[0]) {
		if _, err := r.run("test ! -e "+nbtappsPackage+" && test ! -L "+nbtappsPackage, nil, 128); err != nil {
			return "", errors.New("SupraLink was installed with NBTApps. Update or remove it in the NBTApps app instead.")
		}
		retire, err := legacySupraLink(r)
		if err != nil {
			return "", err
		}
		chosen := slices.ContainsFunc(selection, func(app plugin) bool { return app.name == legacySlot })
		if retire && !chosen {
			// Retire the old copy first, so its settings are in the transaction
			// folder when SupraLink is published and a rollback restores both.
			entries = append([]string{legacySlot + ":"}, entries...)
		}
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	tx := root + "/GaugeDeck-" + hex.EncodeToString(nonce[:])
	progress(22, "Saving all plugin files and settings to this laptop")
	localBackup, err := savePluginBackup(r, tx, entries)
	if err != nil {
		return "", fmt.Errorf("required laptop backup failed; installation stopped: %w", err)
	}
	if saved != nil {
		saved(localBackup)
	}
	progress(24, "Laptop backup verified")
	if _, err := r.run("umask 077; mkdir "+tx+" && chmod 755 "+tx, nil, 512); err != nil {
		return "", err
	}
	if err := stageFileOps(r, tx); err != nil {
		return tx, err
	}
	if locked {
		state, report, err := inspectInstallLock(r, tx)
		if err != nil {
			return tx, fmt.Errorf("could not recover the existing install lock: %w", err)
		}
		if state != "cleared" {
			return tx, &blockedInstall{report: report}
		}
	}
	verifyFiles := make(map[string][]byte)
	for appIndex, app := range selection {
		stage := tx + "/new-" + app.name
		live := root + "/Plugins/" + app.name
		identity := "test -f " + live + "/" + app.name + ".manifest"
		if app.name == fullRuntime {
			identity = "{ " + identity + " || test -f " + live + "/supralink-runtime.txt; }"
		}
		check := "test ! -L " + live + " && { test ! -e " + live + " || { test -d " + live + " && " + identity + "; }; }"
		if _, err := r.run(check+" && umask 022 && mkdir "+stage, nil, 512); err != nil {
			return tx, fmt.Errorf("could not prepare %s staging directory: %w", app.name, err)
		}
		filesData, err := app.payloadFiles(source, screen, gateway)
		if err != nil {
			return tx, err
		}
		staged := 0
		for name, data := range filesData {
			path := stage + "/" + name
			if _, err := r.run("umask 022; set -C; cat > "+path, data, 512); err != nil {
				return tx, fmt.Errorf("could not upload %s: %w", name, err)
			}
			read, err := r.run("cat "+path, nil, len(data)+1)
			if err != nil || !bytes.Equal(read, data) {
				return tx, fmt.Errorf("upload verification failed for %s", name)
			}
			verifyFiles[live+"/"+name] = data
			staged++
			progress(25+(45*appIndex+45*staged/len(filesData))/len(selection), "Staging and checking dashboard files")
		}
		for _, name := range app.executables() {
			if _, err := r.run("chmod 755 "+stage+"/"+name, nil, 512); err != nil {
				return tx, fmt.Errorf("could not set execute permission on %s: %w", name, err)
			}
		}
	}
	// Keep the lock and rollback in one QNX shell. Pass the script over stdin
	// so SSH only has to execute a short, fixed command.
	progress(75, "Backing up and publishing the dashboard")
	if _, err := r.run("/bin/sh -s", menuTransactionScript(tx, entries), 1024); err != nil {
		// A disconnect can lose the reply after the transaction committed.
		var exit *ssh.ExitError
		if !errors.As(err, &exit) || exit.Signal() != "" {
			return tx, fmt.Errorf("%w Publication result unavailable: %w", errInstallUnconfirmed, err)
		}
		return tx, fmt.Errorf("publication was interrupted: %w", err)
	}
	verified := 0
	progress(85, "Verifying installed files")
	for path, expected := range verifyFiles {
		actual, err := r.run("cat "+path, nil, len(expected)+1)
		if err != nil {
			return tx, fmt.Errorf("%w Could not read back published file %s: %w", errInstallUnconfirmed, path, err)
		}
		if !bytes.Equal(actual, expected) {
			return tx, fmt.Errorf("published file differs from staged data: %s", path)
		}
		verified++
		progress(85+14*verified/len(verifyFiles), "Verifying installed files")
	}
	return tx, nil
}

// Uninstall uses the same locked, reversible rename transaction as installation.
// It needs a writable HMI plugin directory but no diagnostic gateway or display profile.
func uninstall(r remoteRunner, selection []plugin) (string, int, error) {
	info, err := r.run("uname -a", nil, 1024)
	fields := strings.Fields(string(info))
	if err != nil || len(fields) < 4 || fields[0] != "QNX" || fields[1] != "hu-omap" ||
		fields[2] != "6.5.0" || fields[len(fields)-1] != "armle" {
		return "", 0, errors.New("Could not verify the QNX 6.5 ARM HMI node.")
	}
	if _, err := r.run("test -d "+root+" && test ! -L "+root+" && test -w "+root+" && test ! -L "+root+"/Plugins", nil, 128); err != nil {
		return "", 0, errors.New("The writable ID5 Plugins folder is unavailable.")
	}
	if err := checkConnectors(r, selection...); err != nil {
		return "", 0, err
	}
	var names []string
	for _, app := range selection {
		live := root + "/Plugins/" + app.name
		path := live + "/" + app.name + ".manifest"
		raw, err := r.run("test ! -L "+live+" && { test ! -e "+live+" || { test ! -L "+path+" && cat "+path+"; }; }", nil, 65536)
		if err != nil {
			return "", 0, fmt.Errorf("could not verify %s: %w", app.name, err)
		}
		if len(raw) == 0 {
			continue
		}
		var identity manifest
		if err := xml.Unmarshal(raw, &identity); err != nil || identity.Name != app.name || strings.TrimSpace(identity.Connector) != app.connector {
			return "", 0, fmt.Errorf("the manifest for %s does not match this installer", app.name)
		}
		names = append(names, app.name+":")
	}
	if len(names) == 0 {
		return "", 0, nil
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", 0, err
	}
	tx := root + "/GaugeDeck-" + hex.EncodeToString(nonce[:])
	if _, err := r.run("umask 077; mkdir "+tx+" && chmod 755 "+tx, nil, 512); err != nil {
		return "", 0, err
	}
	if err := stageFileOps(r, tx); err != nil {
		return tx, 0, err
	}
	moved, err := r.run("/bin/sh -s", menuTransactionScript(tx, names), 1024)
	if err != nil {
		return tx, 0, fmt.Errorf("uninstall was interrupted: %w", err)
	}
	return tx, len(strings.Fields(string(moved))), nil
}

func stageFileOps(r remoteRunner, tx string) error {
	data, err := bundled.ReadFile("payload/tools/" + fileOpsName)
	if err != nil {
		return err
	}
	path := tx + "/" + fileOpsName
	if _, err := r.run("umask 077; set -C; cat > "+path, data, 512); err != nil {
		return fmt.Errorf("could not upload the file operations helper: %w", err)
	}
	actual, err := r.run("cat "+path, nil, len(data)+1)
	if err != nil {
		return fmt.Errorf("could not read back the file operations helper: %w", err)
	}
	if !bytes.Equal(actual, data) {
		return errors.New("file operations helper differs from the bundled copy")
	}
	if _, err := r.run("chmod 700 "+path+" && "+path+" check", nil, 512); err != nil {
		return fmt.Errorf("the head unit could not run the bundled file operations helper: %w", err)
	}
	return nil
}

func inspectInstallLock(r remoteRunner, recoveryTx string) (string, string, error) {
	var script bytes.Buffer
	fmt.Fprintf(&script, "root=%s\nlock=%s\ncurrent=%s\nops=\"$current/%s\"\napps='", root, installLock, recoveryTx, fileOpsName)
	for _, app := range apps {
		fmt.Fprintf(&script, "%s ", app.name)
	}
	script.WriteString(`'
exists() { test -e "$1" || test -L "$1"; }
lock_empty() {
    for member in "$lock"/* "$lock"/.[!.]* "$lock"/..?*; do
        if exists "$member"; then return 1; fi
    done
    return 0
}
staged_only() {
    test -d "$lock" && test ! -L "$lock" && lock_empty || return 1
    for app in $apps; do
        if exists "$root/Plugins/$app"; then return 1; fi
    done
    complete=0
    for tx in "$root"/GaugeDeck-????????????????; do
        if test "$tx" = "$current" || ! exists "$tx"; then continue; fi
        test -d "$tx" && test ! -L "$tx" || return 1
        has_all_stages=1
        for app in $apps; do
            if exists "$tx/old-$app" || exists "$tx/fresh-$app"; then return 1; fi
            if ! test -d "$tx/new-$app" || test -L "$tx/new-$app"; then has_all_stages=0; fi
        done
        if test "$has_all_stages" = 1; then complete=1; fi
    done
    test "$complete" = 1
}
if staged_only; then
    if test -n "$current"; then
        "$ops" unlock "$lock" || exit 1
        echo cleared
        exit 0
    fi
    echo staged-only
else
    echo review
fi
show_path() {
    if test -L "$1"; then state=symlink
    elif test -d "$1"; then state=directory
    elif test -f "$1"; then state=file
    elif test -e "$1"; then state=other
    else state=missing
    fi
    echo "$2: $state"
}
echo "Install lock: $lock"
show_path "$lock" 'Lock type'
if test -d "$lock" && test ! -L "$lock"; then
    if lock_empty; then echo 'Lock contents: empty'; else echo 'Lock contents: nonempty'; fi
fi
echo
echo 'Live app paths:'
for app in $apps; do
    show_path "$root/Plugins/$app" "$app"
done
for tx in "$root"/GaugeDeck-????????????????; do
    if test ! -d "$tx" || test -L "$tx"; then continue; fi
    echo
    echo "Transaction $tx"
    for app in $apps; do
        for prefix in new old fresh; do
            marker="$prefix-$app"
            show_path "$tx/$marker" "$marker"
        done
    done
done
`)
	out, err := r.run("/bin/sh -s", script.Bytes(), 16384)
	if err != nil {
		return "", "", err
	}
	state, report, _ := strings.Cut(string(out), "\n")
	switch state {
	case "cleared", "staged-only", "review":
		return state, strings.TrimSpace(report), nil
	default:
		return "", "", errors.New("unexpected install recovery response")
	}
}

func publicationScript(tx string, selection ...plugin) []byte {
	return menuTransactionScript(tx, publicationEntries(selection))
}

func publicationEntries(selection []plugin) []string {
	if len(selection) == 0 {
		selection = apps
	}
	names := make([]string, 0, len(selection))
	selected := map[string]bool{}
	for _, app := range selection {
		selected[app.name] = true
		required := app.worker
		if required == "" {
			required = "lib" + app.name + ".so"
		}
		names = append(names, app.name+":"+required)
		if app.name == "MhdMaps" {
			names = append(names, "ExhaustFlap:")
		}
	}
	if selected[fullRuntime] {
		for _, app := range fullMenus {
			if !selected[app.name] {
				names = append(names, app.name+":")
			}
		}
	}
	return names
}

func menuTransactionScript(tx string, names []string) []byte {
	var script bytes.Buffer
	fmt.Fprintf(&script, "root=%s\ntx=%s\nops=\"$tx/%s\"\napps='%s'\nsettings='%s'\nlegacy=%s\n", root, tx, fileOpsName, strings.Join(names, " "), strings.Join(supraLinkSettings, " "), legacySlot)
	script.WriteString(`lock="$root/GaugeDeck-install-lock"
fail() { echo "$1" >&2; exit 1; }
paths() {
    live="$root/Plugins/$app"
    old="$tx/old-$app"
    stage="$tx/new-$app"
    fresh="$tx/fresh-$app"
}
cleanup() {
    if test "$locked" = 0; then return; fi
    rollback_failed=0
    if test "$done_ok" = 0; then
        for entry in $apps; do
	            app=${entry%%:*}
            paths
            if test -d "$old" || test -f "$fresh"; then
                if test ! -e "$stage" && test -d "$live"; then
                    "$ops" move "$live" "$stage" || rollback_failed=1
                fi
                if test -d "$old"; then
                    if test -e "$live" || test -L "$live"; then
                        rollback_failed=1
                    else
                        "$ops" move "$old" "$live" || rollback_failed=1
                    fi
                fi
            fi
        done
    fi
    if test "$rollback_failed" = 1; then
        echo 'Rollback needs inspection. The install lock and backups were kept.' >&2
    else
        if ! "$ops" unlock "$lock"; then
            trap - 0
            fail 'Could not release the install lock.'
        fi
    fi
}
locked=0
done_ok=0
trap cleanup 0
trap 'fail "Publication received a stop signal."' HUP INT TERM
if ! mkdir "$lock"; then
    if test -e "$lock" || test -L "$lock"; then
        fail 'The install lock already exists. Check for an active or interrupted install before retrying.'
    fi
    fail 'Could not create the install lock.'
fi
locked=1
test ! -L "$root/Plugins" || fail 'The Plugins folder is a symbolic link.'
mkdir -p "$root/Plugins" || fail 'Could not create the Plugins folder.'
for entry in $apps; do
    app=${entry%%:*}
    worker=${entry#*:}
    paths
    if test -z "$worker" && ! test -e "$live" && ! test -L "$live"; then
        continue
    fi
    test ! -L "$live" || fail "$app plugin path is a symbolic link."
    if test -e "$live"; then
        test -d "$live" && { test -f "$live/$app.manifest" || { test "$app" = ID6LibraryLab && test -f "$live/supralink-runtime.txt"; }; } || fail "$app plugin path cannot be replaced."
        "$ops" move "$live" "$old" || fail "Could not back up $app."
    else
        : > "$fresh" || fail "Could not record the new $app install."
    fi
    if test -z "$worker"; then
        test ! -e "$live" && test ! -L "$live" && test -d "$old" ||
            fail "Could not verify backup of $app."
        echo "$app"
        continue
    fi
    if test "$app" = SupraLink; then
        for pref in $settings; do
            # The previous SupraLink, or the one this transaction retired from
            # the legacy BoostDeck slot.
            from="$old/$pref"
            if test ! -e "$from" && test ! -L "$from"; then
                from="$tx/old-$legacy/$pref"
                if test ! -e "$from" && test ! -L "$from"; then continue; fi
            fi
            test -f "$from" && test ! -L "$from" ||
                fail "Cannot preserve $pref from a non-regular file."
            test ! -e "$stage/$pref" && test ! -L "$stage/$pref" ||
                fail "$pref already exists in the staged app."
            cat "$from" > "$stage/$pref" && chmod 644 "$stage/$pref" ||
                fail "Could not preserve $pref."
        done
    fi
    "$ops" move "$stage" "$live" || fail "Could not publish $app."
    if test "$app" = ID6LibraryLab; then
        test -f "$live/supralink-runtime.txt" || fail "Published renderer is missing its identity file."
    else
        test -f "$live/$app.manifest" || fail "Published $app is missing its manifest."
    fi
    case "$worker" in
        *.so) test -f "$live/$worker" || fail "Published $app is missing its plugin." ;;
        *) test -x "$live/$worker" || fail "Published $app is missing its executable worker." ;;
    esac
done
: > "$tx/committed" || fail 'Could not record the committed installation.'
done_ok=1
`)
	return script.Bytes()
}
