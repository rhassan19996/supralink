package main

import (
	"errors"
	"fmt"
	"io/fs"
	"strings"
)

type request struct {
	progress                            func(int, string)
	DownloadID                          string
	Apps                                []string
	Head, Gateway, Local, Fingerprint   string
	ServicePassword                     string
	EntryPassword                       string
	Fullscreen, EntryNav                bool
	Version, DisplayResolution          string
	WiFi, CheckOnly, Uninstall, CarPlay bool
}

type outcome struct {
	GatewayWarning                                    string `json:",omitempty"`
	State, Message, Head, Gateway, Local, Fingerprint string
	BackupPath                                        string `json:",omitempty"`
	LocalBackupPath                                   string `json:",omitempty"`
	Firmware                                          string `json:",omitempty"`
	Display                                           string `json:",omitempty"`
	AppHash, CoreHash                                 string
	ReferenceMatches                                  []string
	ReferenceConflict                                 bool
	CompatibilityReport                               string `json:",omitempty"`
	ReportURL                                         string `json:",omitempty"`
	RelatedReportsURL                                 string `json:",omitempty"`
}

func choose(names []string) ([]plugin, error) {
	return selectMenus(names, false)
}

func selectMenus(names []string, removal bool) ([]plugin, error) {
	available := apps
	if removal {
		available = append(append([]plugin(nil), apps...),
			plugin{name: "ExhaustFlap", connector: "120"})
	}
	var selected []plugin
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			return nil, errors.New("One menu was selected twice.")
		}
		seen[name] = true
		for _, app := range available {
			if app.name == name {
				selected = append(selected, app)
				break
			}
		}
	}
	if len(selected) == 0 || len(selected) != len(names) {
		return nil, errors.New("Choose at least one available menu.")
	}
	if !removal && ((seen["MhdMaps"] && seen["Bootmod3Suite"]) ||
		(seen["MgFlasher"] && (seen["MhdMaps"] || seen["Bootmod3Suite"]))) {
		return nil, errors.New("Choose the tuning suite that matches your car: MHD+, Bootmod3, or MG Flasher.")
	}
	return selected, nil
}

type dashboardBuild struct {
	release  string
	source   fs.FS
	registry firmwareRegistry
}

func bundledBuild() dashboardBuild {
	return dashboardBuild{dashboardRelease, bundled, compatibilityRegistry}
}

func perform(in request, build dashboardBuild) (response outcome) {
	fail := func(err error) outcome { return outcome{Message: err.Error()} }
	if in.EntryNav || in.Fullscreen || in.Uninstall || len(in.Apps) != 1 || in.Apps[0] != apps[0].name {
		return fail(errors.New("This installer supports only the SupraLink dashboard."))
	}
	selection, err := installMenus(in)
	if err != nil {
		return fail(err)
	}
	in.Head = strings.TrimSpace(in.Head)
	in.Gateway = strings.TrimSpace(in.Gateway)
	if _, err := usableIP(in.Gateway); in.Gateway != "" && err != nil {
		return fail(err)
	}
	var target endpoint
	if in.Head == "" {
		target, err = findHead(in.WiFi, in.Gateway)
		if err != nil {
			return fail(err)
		}
	} else {
		if _, err := usableIP(in.Head); err != nil {
			return fail(err)
		}
		target = endpoint{Head: in.Head, Gateway: in.Gateway, Local: in.Local}
	}
	// Preserve an absent IP across trust and confirmation. Only the
	// compatibility check and the payload need the fallback value.
	ip, warning := installGateway(in.Gateway, target.Gateway)
	if warning == "" {
		target.Gateway = ip
	}
	settings := vehicleInput{registry: &build.registry, Head: target.Head, Gateway: ip, Local: target.Local,
		Fingerprint: in.Fingerprint, WiFi: in.WiFi, Version: strings.TrimSpace(in.Version),
		DisplayResolution: in.DisplayResolution, ServicePassword: in.ServicePassword}
	client, socket, observed, err := sshConnect(settings)
	if err != nil {
		if observed != "" && observed != in.Fingerprint {
			return outcome{State: "trust", Head: target.Head, Gateway: target.Gateway, Local: target.Local, Fingerprint: observed}
		}
		if in.ServicePassword == "" && observed != "" && observed == in.Fingerprint &&
			strings.Contains(err.Error(), "ssh: unable to authenticate") {
			return outcome{State: "password", Message: "The head unit did not accept an SSH key from this PC."}
		}
		return fail(fmt.Errorf("SSH could not connect to %s. Check that temporary SSH access is enabled. %w", target.Head, err))
	}
	defer client.Close()
	runner := remote{client: client, socket: socket}
	kernel, err := runner.run("uname -a", nil, 1024)
	if err != nil {
		return fail(err)
	}
	runner.split = strings.Contains(strings.ToLower(string(kernel)), "hu-jacinto")
	settings.Split = runner.split
	if in.Uninstall {
		return removeShiftDeck(runner, selection)
	}
	if in.progress != nil {
		in.progress(10, "Checking firmware and display")
	}
	result := inspect(runner, settings, checkGateway, selection...)
	defer func() { response.attachReport(result, build) }()
	if !result.Ready {
		return fail(errors.New(result.Result))
	}
	if err := checkAppLayouts(result.screen, selection); err != nil {
		return fail(err)
	}
	if in.CheckOnly {
		if err := checkConnectors(runner, selection...); err != nil {
			return fail(err)
		}
		message := fmt.Sprintf("Compatibility check passed. Gateway %s is reachable. You can install SupraLink.", ip)
		if in.WiFi {
			message = "Compatibility check passed. Gateway reachability was not checked over Wi-Fi."
		}
		if warning != "" {
			message += " " + warning
		}
		if result.Version != testedFirmware {
			message += " SupraLink is tested on " + testedFirmware + " only."
		}
		return outcome{State: "checked", Message: message, GatewayWarning: warning,
			Head: target.Head, Local: target.Local, Gateway: target.Gateway, Fingerprint: observed}
	}
	var localBackup string
	backup, err := installWithBackup(runner, build.source, ip, result.screen, false, in.progress, func(path string) { localBackup = path }, selection...)
	response = installationOutcome(backup, err)
	response.LocalBackupPath = localBackup
	if localBackup != "" {
		response.Message += " Verified laptop backup: " + localBackup
	}
	if err == nil && warning != "" {
		response.Message += " Wrote the default gateway " + ip + "."
	}
	return response
}

func installationOutcome(backup string, err error) outcome {
	if err != nil {
		var state string
		if errors.Is(err, errInstallUnconfirmed) {
			state = "unconfirmed"
		}
		if backup != "" {
			err = fmt.Errorf("%w. Head-unit transaction folder %s", err, backup)
		}
		return outcome{State: state, Message: err.Error()}
	}
	return outcome{State: "installed", BackupPath: backup, Message: fmt.Sprintf(
		"SupraLink installed. Save your backup path: %s", backup)}
}

func removeShiftDeck(runner remoteRunner, selection []plugin) outcome {
	backup, count, err := uninstall(runner, selection)
	if err != nil {
		message := err.Error()
		if backup != "" {
			message += " Transaction folder: " + backup
		}
		return outcome{Message: message}
	}
	if count == 0 {
		return outcome{State: "uninstalled", Message: "ShiftDeck is already absent."}
	}
	return outcome{State: "uninstalled", Message: "ShiftDeck removed. Restart iDrive while parked. Backup: " + backup}
}

func installGateway(entered, discovered string) (string, string) {
	if entered != "" {
		return entered, ""
	}
	if discovered != "" {
		return discovered, ""
	}
	return "169.254.21.3", "The installer will write the default gateway 169.254.21.3. If ENET readings are unavailable, try Auto."
}
