"""Regression checks for concurrent release preparation and vehicle checks."""
import os
from pathlib import Path

from playwright.sync_api import expect, sync_playwright


def test_release_ui():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    library = {"Chart": "Bundled chart", "ChartDigest": "chart-a", "Saved": [], "Releases": []}
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        page = browser.new_page()
        page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
        page.route("**/app/offline", lambda route: route.fulfill(json=library))
        release_lookups = []
        page.route("**/app/newest", lambda route: release_lookups.append(route))
        check_result = {"State": "checked", "Message": "Compatibility check passed.",
                        "Head": "169.254.199.119", "Gateway": "", "Fingerprint": "example",
                        "GatewayWarning": "The installer will write the default gateway 169.254.21.3."}
        page.route("**/app/install", lambda route: route.fulfill(json=check_result))
        page.goto(url)
        notice = page.get_by_role("complementary", name="SupraLink is free for the Supra community.")
        expect(notice).to_be_visible()
        expect(notice).to_contain_text("free to install and use")
        expect(notice).to_contain_text("refund")
        expect(notice).to_contain_text("organization")
        expect(notice.get_by_role("link", name="SupraLink on GitHub")).to_have_attribute(
            "href", "https://github.com/kchan438/supralink")
        expect(notice.get_by_role("link", name="supralinkgithub@gmail.com")).to_have_attribute(
            "href", "mailto:supralinkgithub@gmail.com?subject=SupraLink%20was%20sold%20to%20me")
        client = page.get_by_role("link", name="Bavarian SSH Client for Windows")
        expect(client).to_be_visible()
        expect(client).to_have_attribute("href", "https://ssh.bavarian-aa.uk/")
        expect(page.locator(".vehicle ol li")).to_contain_text(
            ["wired ENET", "Bavarian SSH Client", "Check compatibility"])
        expect(page.locator(".vehicle ol li").nth(1)).to_contain_text("Enable SSH")
        expect(page.locator(".vehicle .minor")).to_contain_text("30 seconds")
        check = page.locator("#check")
        install = page.locator("#install")
        expect(page.locator("#downloadStatus")).to_have_text("Finding, downloading and checking the newest release…")
        expect(check).to_be_disabled()
        expect(install).to_be_disabled()

        library["Releases"] = [{"ID": "1", "Tag": "new-dashboard"}]
        release_lookups.pop().fulfill(json=library)
        expect(page.locator("#newest")).to_be_enabled()
        expect(page.locator("#release")).to_have_value("")
        check.click()
        expect(install).to_be_enabled()

        install.click()
        expect(page.locator("#promptDetail")).to_contain_text(check_result["GatewayWarning"])
        page.locator("#cancel").click()

        chart_response = {**library, "ChartError": "Refresh failed"}
        page.route("**/app/chart", lambda route: route.fulfill(json=chart_response))
        update = page.locator("#update")
        update.click()
        expect(page.locator("#chartMessage")).to_have_text("Refresh failed")
        expect(install).to_be_enabled()

        chart_response.update(ChartError="", ChartResult="Chart updated", ChartDigest="chart-b")
        update.click()
        expect(page.locator("#chartMessage")).to_have_text("Chart updated")
        expect(install).to_be_disabled()

        # An older, in-flight check cannot grant approval after the chart changes.
        checks = []
        page.route("**/app/install", lambda route: checks.append(route))
        check.click()
        chart_response["ChartDigest"] = "chart-c"
        update.click()
        expect(update).to_be_enabled()
        checks.pop().fulfill(json=check_result)
        expect(check).to_be_enabled()
        expect(install).to_be_disabled()
        # The chart can finish updating between an install request and a
        # nonterminal trust/password response. That prompt must not authorize a retry.
        charts = []
        page.route("**/app/chart", lambda route: charts.append(route))
        dialog = page.locator("#operation")

        def begin_install():
            check.click()
            checks.pop().fulfill(json=check_result)
            expect(install).to_be_enabled()
            update.click()
            install.click()
            page.locator("#next").click()
            page.locator("#next").click()
            expect(page.locator("#meter")).to_be_visible()
            expect(page.locator("#quit")).to_be_disabled()
            posted = checks[-1].request.post_data_json
            assert posted["Gateway"] == "" and posted["Head"] == check_result["Head"]
            assert "GatewayWarning" not in posted

        begin_install()
        chart_response["ChartDigest"] = "chart-d"
        charts.pop().fulfill(json=chart_response)
        expect(update).to_be_enabled()
        checks.pop().fulfill(json={"State": "trust", "Head": "fixture", "Fingerprint": "example"})
        expect(dialog).to_be_hidden()
        expect(page.locator("#vehicleStatus")).to_contain_text("Check compatibility again")
        expect(install).to_be_disabled()

        # A late catalog or chart response must preserve the installation
        # receipt, including the only displayed copy of the backup path.
        begin_install()
        backup = "/var/opt/hmi/data/ID5/GaugeDeck-0123456789abcdef"
        local_backup = "/Users/driver/Library/Application Support/SupraLink/Backups/GaugeDeck-0123456789abcdef-fixture"
        receipt = "SupraLink installed. Save your backup path: " + backup
        expect(page.locator("#verified")).to_be_hidden()
        checks.pop().fulfill(json={"State": "installed", "Message": receipt, "BackupPath": backup,
                                  "LocalBackupPath": local_backup})
        expect(dialog).to_be_hidden()
        chart_response.update(ChartDigest="chart-e", Message="Download the offline files again for v2.")
        charts.pop().fulfill(json=chart_response)
        expect(update).to_be_enabled()
        expect(page.locator("#restart")).to_be_visible()
        expect(page.locator("#vehicleStatus")).to_have_text(receipt)
        expect(page.locator("dialog[open] #verified")).to_be_visible()
        expect(page.locator("#detailsTitle")).to_have_text("SupraLink installed")
        expect(page.locator("dialog[open] #backup")).to_have_text(backup)
        expect(page.locator("#localBackup")).to_have_text(local_backup)
        for width, height in [(1104, 781), (736, 510), (550, 390)]:
            page.set_viewport_size({"width": width, "height": height})
            for selector in ("#verified", "#closeDetails", "#receipt li:last-child", "#backup", "#done"):
                expect(page.locator(selector)).to_be_in_viewport(ratio=1)
            # Backup paths may occupy another receipt page on small screens.
            if page.locator("#paging").is_visible():
                page.locator("#nextPage").click()
                expect(page.locator("#localBackup")).to_be_in_viewport(ratio=1)
                page.locator("#prevPage").click()
            else:
                expect(page.locator("#localBackup")).to_be_in_viewport(ratio=1)
            assert page.evaluate("""() => [document.documentElement, document.querySelector('#details')]
                .every(el => el.scrollHeight <= el.clientHeight && el.scrollWidth <= el.clientWidth)""")
        page.set_viewport_size({"width": 1104, "height": 781})
        page.get_by_role("button", name="Done").click()
        expect(page.locator("#details")).to_be_hidden()
        page.locator("#restart").click()
        expect(page.locator("dialog[open] #backup")).to_have_text(backup)
        expect(page.locator("#verified")).to_be_visible()
        page.get_by_role("button", name="Close", exact=True).click()
        expect(page.locator("#details")).to_be_hidden()
        page.locator("#settings").click()
        expect(page.locator("#verified")).to_be_hidden()
        expect(page.locator("#done")).to_be_hidden()
        page.keyboard.press("Escape")
        expect(page.locator("#downloadStatus")).to_have_text(chart_response["Message"])
        begin_install()
        checks.pop().fulfill(json={"Message": "Published file verification failed."})
        charts.pop().fulfill(json=chart_response)
        expect(page.locator("#vehicleStatus")).to_contain_text("verification failed")
        expect(page.locator("#detailsTitle")).to_have_text("Installation failed")
        expect(page.locator("#errorText")).to_have_text("Published file verification failed.")
        expect(page.locator("#restart")).to_be_hidden()
        expect(page.locator("#verified")).to_be_hidden()
        expect(install).to_be_disabled()
        page.keyboard.press("Escape")
        page.get_by_role("button", name="Error details").click()
        expect(page.locator("#errorText")).to_be_visible()
        page.locator("#done").click()

        # The installer can lose SSH after publication even if the browser
        # receives a complete response.
        begin_install()
        charts.pop().fulfill(json=chart_response)
        checks.pop().fulfill(json={"State": "unconfirmed", "Message": "Readback lost. Head-unit transaction folder /example"})
        expect(page.locator("#detailsTitle")).to_have_text("Installation unconfirmed")
        expect(page.locator("#errorText")).to_contain_text("transaction folder /example")
        expect(page.locator("#restart")).to_be_hidden()
        expect(install).to_be_disabled()
        page.locator("#done").click()

        # A stream can stop before a result arrives. Show the last known step
        # without claiming a failed or successful installation.
        begin_install()
        charts.pop().fulfill(json=chart_response)
        checks.pop().fulfill(content_type="application/x-ndjson",
                             body='{"Percent":85,"Phase":"Verifying installed files"}\n')
        expect(page.locator("#detailsTitle")).to_have_text("Installation unconfirmed")
        expect(page.locator("#errorStep")).to_contain_text("Verifying installed files")
        expect(page.locator("#errorText")).to_contain_text("connection closed before verification")
        page.locator("#closeDetails").click()

        begin_install()
        charts.pop().fulfill(json=chart_response)
        error = "Could not read <file>.\n" * 65 + "Head-unit transaction folder /example"
        checks.pop().fulfill(json={"Message": error})
        expect(page.locator("#errorText")).to_have_text(error)
        expect(page.locator("#errorStep")).to_be_hidden()
        page.set_viewport_size({"width": 550, "height": 390})
        expect(page.locator("#nextPage")).to_be_visible()
        page.locator("#nextPage").click()
        expect(page.locator("#pageNumber")).to_contain_text("2 /")
        page.evaluate("Object.defineProperty(navigator, 'clipboard', {value:{writeText: async text=>window.copied=text}})")
        page.get_by_role("button", name="Copy error").click()
        assert page.evaluate("window.copied") == error
        assert page.evaluate("document.documentElement.scrollHeight <= innerHeight")
        page.locator("#done").click()
        page.locator("#secondStep").click()
        check.click()
        checks.pop().fulfill(json=check_result)
        expect(install).to_be_enabled()
        expect(page.locator("#vehicleDetails")).to_be_hidden()
        page.route("**/app/quit", lambda route: route.fulfill(json={"Result": "Installer closed."}))
        page.locator("#quit").click()
        expect(page.locator("#vehicleStatus")).to_have_text("Installer closed. You can close this browser tab.")
        expect(install).to_be_disabled()
        browser.close()


def test_cached_payload_without_archive():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    library = {
        "Chart": "Bundled chart",
        "ChartDigest": "chart-a",
        "Saved": [
            {"ID": "1", "Tag": "prepared-only"},
            {"ID": "2", "Tag": "with-archive", "ArchivePath": "/fixture/SupraLink-Dashboard.zip"},
        ],
        "Releases": [],
        "PreferredID": "1",
    }
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        page = browser.new_page()
        page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
        page.route("**/app/offline", lambda route: route.fulfill(json=library))
        page.route("**/app/newest", lambda route: route.fulfill(json=library))
        checks = []

        def check_vehicle(route):
            checks.append(route.request.post_data_json)
            route.fulfill(json={"State": "checked", "Message": "Compatibility check passed."})

        page.route("**/app/install", check_vehicle)
        page.goto(url)
        expect(page.locator("#release")).to_have_value("1")
        expect(page.locator("#ready")).to_be_visible()
        expect(page.locator("#savedFile")).to_be_hidden()
        page.locator("#check").click()
        expect(page.locator("#install")).to_be_enabled()
        assert checks[0]["DownloadID"] == "1"

        page.locator("#release").select_option("2")
        expect(page.locator("#ready")).to_be_visible()
        expect(page.locator("#savedFile")).to_be_visible()
        expect(page.locator("#filename")).to_have_text(library["Saved"][1]["ArchivePath"])
        browser.close()


NO_INTERNET = "No internet connection. Connect this PC to the internet and choose Get newest release to get the newest SupraLink."
NO_GITHUB = {"Message": "Cannot reach GitHub. Check your internet connection and retry.", "NoConnection": True}


def test_newest_release_button():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    library = {"Chart": "Bundled chart", "ChartDigest": "chart-a", "Saved": [], "Releases": []}
    beta7 = {"ID": "7", "Tag": "v0.1.0-beta.7", "Beta": True}
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        page = browser.new_page()
        page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
        page.route("**/app/offline", lambda route: route.fulfill(json=library))
        lookups = []
        page.route("**/app/newest", lambda route: lookups.append(route))
        page.goto(url)
        release = page.locator("#release")
        newest = page.locator("#newest")
        # The installer gets the newest release at startup.
        expect(page.locator("#downloadStatus")).to_have_text("Finding, downloading and checking the newest release…")
        expect(newest).to_be_disabled()
        # Without internet it says how to get the newest release.
        lookups.pop().fulfill(json={**library, **NO_GITHUB})
        expect(page.locator("#downloadStatus")).to_have_text(NO_INTERNET)
        expect(newest).to_be_enabled()
        expect(release).to_have_value("")

        # A failed lookup by button keeps the current selection.
        newest.click()
        expect(page.locator("#downloadStatus")).to_have_text("Finding, downloading and checking the newest release…")
        lookups.pop().fulfill(json={**library, **NO_GITHUB})
        expect(newest).to_be_enabled()
        expect(release).to_have_value("")
        expect(page.locator("#downloadStatus")).to_contain_text("Cannot reach GitHub")

        page.route("**/app/install", lambda route: route.fulfill(json={"State": "checked", "Message": "Compatibility check passed."}))
        page.locator("#check").click()
        expect(page.locator("#install")).to_be_enabled()
        newest.click()
        message = "v0.1.0-beta.7 is the newest release. It is selected and saved for offline use."
        lookups.pop().fulfill(json={**library, "Releases": [beta7], "Saved": [beta7], "NewestID": "7", "Message": message})
        expect(release).to_have_value("7")
        expect(page.locator("#ready")).to_be_visible()
        expect(page.locator("#downloadStatus")).to_have_text(message)
        # The selected dashboard changed, so the vehicle must be checked again.
        expect(page.locator("#install")).to_be_disabled()
        browser.close()


def test_offline_start_explains_how_to_get_the_newest_release():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    beta8 = {"ID": "8", "Tag": "v0.1.0-beta.8", "Beta": True}
    library = {"Chart": "Bundled chart", "ChartDigest": "chart-a", "Saved": [beta8], "Releases": [], "PreferredID": "8"}
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        page = browser.new_page()
        page.add_init_script("Object.defineProperty(navigator, 'onLine', {get: () => false})")
        page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
        page.route("**/app/offline", lambda route: route.fulfill(json=library))
        lookups = []
        page.route("**/app/newest", lambda route: lookups.append(route))
        page.goto(url)
        expect(page.locator("#downloadStatus")).to_have_text(NO_INTERNET + " Until then, v0.1.0-beta.8 saved on this PC can be installed.")
        expect(page.locator("#release")).to_have_value("8")
        expect(page.locator("#check")).to_be_enabled()
        assert not lookups, "an offline PC must not try to reach GitHub"
        browser.close()


def test_release_actions_and_selection():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    latest = {"ID": "8", "Tag": "v0.1.0-beta.8"}
    older = {"ID": "7", "Tag": "v0.1.0-beta.7"}
    local = {"ID": "local-abc", "Local": True, "Tag": "Local custom (abc)"}
    library = {"Chart": "Bundled chart", "ChartDigest": "a", "Saved": [latest], "Releases": [latest]}
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        page = browser.new_page()
        page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
        page.route("**/app/offline", lambda route: route.fulfill(json=library))
        page.route("**/app/newest", lambda route: route.fulfill(json={**library, "NewestID": "8"}))
        page.route("**/app/install", lambda route: route.fulfill(json={"State": "checked", "Message": "Passed"}))
        page.route("**/app/releases", lambda route: route.fulfill(json=library))
        downloads, imports = [], []
        page.route("**/app/download", lambda route: downloads.append(route))
        page.route("**/app/local", lambda route: imports.append(route))
        page.goto(url)
        release = page.locator("#release")
        expect(release).to_have_value("8")
        for name in ("newest", "addLocal", "download", "refresh"):
            expect(page.locator("#" + name)).to_be_visible()
        page.keyboard.press("Control+Shift+D")
        expect(page.locator("#operation")).to_be_hidden()
        library["Releases"].append(older)
        page.locator("#refresh").click()
        expect(release.locator("option")).to_have_count(3)
        release.select_option("7")
        expect(page.locator("#download")).to_have_text("Download for offline use")
        expect(page.locator("#check")).to_be_disabled()
        with page.expect_request("**/app/download"):
            page.locator("#download").click()
        request = downloads.pop()
        assert request.request.post_data_json["ID"] == "7"
        library["Saved"].append(older)
        request.fulfill(json=library)
        expect(page.locator("#download")).to_have_text("Download again")
        page.locator("#check").click()
        expect(page.locator("#install")).to_be_enabled()

        def import_zip():
            with page.expect_file_chooser() as chooser:
                page.locator("#addLocal").click()
            with page.expect_request("**/app/local"):
                chooser.value.set_files({"name": "custom.zip", "mimeType": "application/zip", "buffer": b"zip"})
            expect(page.locator("#downloadStatus")).to_contain_text("Checking the local build")
            return imports.pop()

        request = import_zip()
        assert request.request.post_data_json == {"ID": "7", "Name": "custom.zip", "Data": "emlw"}
        request.fulfill(json={**library, "Message": "Invalid ZIP"})
        expect(page.locator("#downloadStatus")).to_have_text("Invalid ZIP")
        expect(release).to_have_value("7")
        request = import_zip()
        library["Saved"].append(local)
        request.fulfill(json={**library, "AddedID": local["ID"]})
        expect(release).to_have_value(local["ID"])
        expect(page.locator("#download")).to_be_disabled()
        expect(page.locator("#install")).to_be_disabled()
        page.locator("#check").click()
        page.locator("#install").click()
        expect(page.locator("#promptDetail")).to_contain_text(local["Tag"])
        page.locator("#cancel").click()
        page.locator("#newest").click()
        expect(release).to_have_value("8")
        expect(page.locator("#install")).to_be_disabled()
        browser.close()


def test_bundled_test_build_survives_startup():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    published = {"ID": "8", "Tag": "v0.1.0-beta.8"}
    library = {"Chart": "Bundled chart", "BundledRelease": "local-abc123", "Saved": [published], "PreferredID": "8"}
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        page = browser.new_page()
        page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
        page.route("**/app/offline", lambda route: route.fulfill(json=library))
        page.route("**/app/releases", lambda route: route.fulfill(json={**library, "Releases": [published]}))
        page.route("**/app/newest", lambda route: route.fulfill(json={**library, "NewestID": "8"}))
        page.goto(url)
        expect(page.locator("#newest")).to_be_enabled()
        expect(page.locator("#release option:checked")).to_contain_text("local-abc123")
        page.locator("#newest").click()
        expect(page.locator("#release")).to_have_value("8")
        browser.close()


def test_failed_library_load_does_not_replace_a_test_build():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    library = {"Chart": "Bundled chart", "BundledRelease": "local-123"}
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        page = browser.new_page()
        page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
        page.route("**/app/offline", lambda route: route.fulfill(json={"Message": "Library busy"}))
        automatic = []
        page.route("**/app/newest", lambda route: automatic.append(route))
        page.route("**/app/releases", lambda route: route.fulfill(json=library))
        page.goto(url)
        expect(page.locator("#downloadStatus")).to_have_text("Library busy", timeout=1500)
        expect(page.locator("#check")).to_be_disabled()
        assert not automatic
        page.locator("#refresh").click()
        expect(page.locator("#check")).to_be_enabled()
        expect(page.locator("#release option:checked")).to_contain_text("local-123")
        browser.close()


def test_pending_file_read_blocks_vehicle_and_library_actions():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        page = browser.new_page()
        page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
        page.route("**/app/offline", lambda route: route.fulfill(json={"Chart": "Bundled chart"}))
        page.route("**/app/newest", lambda route: route.fulfill(json={"Chart": "Bundled chart"}))
        page.route("**/app/install", lambda route: route.fulfill(json={"State": "checked"}))
        page.goto(url)
        page.locator("#check").click()
        expect(page.locator("#install")).to_be_enabled()
        page.evaluate("() => { File.prototype.arrayBuffer = () => new Promise((_, fail) => { window.failRead = fail }) }")
        page.locator("#localFile").set_input_files({"name": "slow.zip", "mimeType": "application/zip", "buffer": b"zip"})
        page.wait_for_function("typeof window.failRead === 'function'")
        for name in ("newest", "addLocal", "refresh", "update", "release", "check", "install"):
            expect(page.locator("#" + name)).to_be_disabled(timeout=1000)
        page.evaluate("window.failRead()")
        expect(page.locator("#downloadStatus")).to_contain_text("Could not read slow.zip")
        expect(page.locator("#refresh")).to_be_enabled()
        expect(page.locator("#install")).to_be_enabled()
        browser.close()


def test_failed_check_is_cleared_for_new_dashboard():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    library = {"Chart": "Bundled chart"}
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        page = browser.new_page()
        page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
        page.route("**/app/offline", lambda route: route.fulfill(json=library))
        page.route("**/app/newest", lambda route: route.fulfill(json=library))
        page.route("**/app/install", lambda route: route.fulfill(json={
            "Firmware": "unknown", "Message": "Incompatible", "CompatibilityReport": "Previous dashboard"}))
        page.goto(url)
        page.locator("#check").click()
        expect(page.locator("#report")).to_be_visible()
        library.update(Saved=[{"ID": "8", "Tag": "v0.1.0-beta.8"}], NewestID="8")
        page.locator("#newest").click()
        expect(page.locator("#release")).to_have_value("8")
        expect(page.locator("#report")).to_be_hidden(timeout=1000)
        expect(page.locator("#firmware")).to_have_text("Awaiting check")
        browser.close()


def test_fixed_installer_layout():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    asset = {"ID": "8", "Tag": "v0.1.0-beta.8", "ArchivePath": "C:/Downloads/" + "long-folder/" * 15 + "dashboard.zip"}
    library = {"Chart": "Saved 2026-12-01 08:30 PST", "ChartDigest": "a"}
    ready = {**library, "Releases": [asset], "Saved": [asset], "NewestID": "8", "Message": "Ready for offline use."}
    report = {"State": "checked", "Firmware": "NBTevo_T24081I", "Display": "1280 × 480",
              "CompatibilityReport": "SupraLink build: v0.1.0-beta.8\nSupraLink in-car validation: tested",
              "ReferenceMatches": ["NBTevo_T24081I"], "AppHash": "a"*64, "CoreHash": "b"*64,
              "RelatedReportsURL": "https://example.org", "ReportURL": "https://example.org",
              "Message": "Compatibility check passed. Gateway 169.254.21.3 is reachable. You can install SupraLink."}
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        for width, height in [(1104, 781), (1280, 720), (884, 612), (736, 510), (1000, 550)]:
            page = browser.new_page(viewport={"width": width, "height": height})
            page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
            page.route("**/app/offline", lambda route: route.fulfill(json=library))
            pending = []
            page.route("**/app/newest", lambda route: pending.append(route))
            page.route("**/app/install", lambda route: route.fulfill(json=report))
            page.route("**/app/chart", lambda route: route.fulfill(json={**ready, "ChartError": "Network error. " * 150}))
            page.goto(url)
            expect(page.locator("#downloadStatus")).to_contain_text("Finding")

            def positions():
                return [page.locator("#" + name).bounding_box() for name in ("release", "newest", "check", "install", "update")]

            initial = positions()

            def stable():
                assert positions() == initial, (width, height, initial, positions())
                assert page.locator(".picker, .readings").evaluate_all("""items => items.every(el =>
                    el.lastElementChild.getBoundingClientRect().bottom <=
                    el.nextElementSibling.getBoundingClientRect().top)""")
                assert page.evaluate("""() => [document.documentElement, ...document.querySelectorAll('dialog[open]')]
                    .every(el => el.scrollHeight <= el.clientHeight && el.scrollWidth <= el.clientWidth)""")

            pending.pop().fulfill(json=ready)
            expect(page.locator("#vehicleStatus")).to_have_text("Waiting for a compatibility check.", timeout=1500)
            page.locator("#check").click()
            expect(page.locator("#install")).to_be_enabled()
            stable()
            for button, content in [("report", "coreHash"), ("savedFile", "filename"), ("settings", "head")]:
                page.locator("#" + button).click()
                expect(page.locator("dialog[open] #" + content)).to_be_in_viewport(ratio=1)
                stable()
                page.keyboard.press("Escape")
                expect(page.locator("#" + button)).to_be_focused()
            page.locator("#update").click()
            expect(page.locator("#chartMessage")).to_contain_text("Network error")
            stable()
            page.locator("#chartDetails").click()
            expect(page.locator("#nextPage")).to_be_visible()
            page.locator("#nextPage").click()
            expect(page.locator("#pageNumber")).to_contain_text("2 /")
            page.keyboard.press("Escape")
            expect(page.locator("#addLocal")).to_be_in_viewport(ratio=1)
            stable()
            if width == 736:
                # At high scaling the steps share one pane. Neither step can
                # cover its status area or put the actions below the window.
                page.set_viewport_size({"width": 700, "height": 510})
                page.locator("#readNotice").click()
                expect(page.locator("#noticePage")).to_contain_text("supralinkgithub@gmail.com")
                page.keyboard.press("Escape")
                for w, h in [(700, 510), (550, 390)]:
                    page.set_viewport_size({"width": w, "height": h})
                    for step, section in [("firstStep", ".picker"), ("secondStep", ".readings")]:
                        page.locator("#" + step).click()
                        assert page.locator(section).evaluate("""el =>
                            el.lastElementChild.getBoundingClientRect().bottom <=
                            el.nextElementSibling.getBoundingClientRect().top""")
                        expect(page.locator("#update" if step == "firstStep" else "#install")).to_be_in_viewport(ratio=1)
            page.close()
        browser.close()


def test_local_build_precedes_online_and_offline_releases():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    label = "Local SupraLink-0.0.0-test.1234567-T24081I-Dashboard (abcdef012345)"
    local = {"ID": "local-a", "Tag": label, "Local": True}
    online = {"ID": "2", "Tag": "v2"}
    library = {"Chart": "Bundled", "Saved": [local, online, {"ID": "1", "Tag": "v1"}], "PreferredID": "local-a"}
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        page = browser.new_page()
        page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
        page.route("**/app/offline", lambda route: route.fulfill(json=library))
        page.route("**/app/releases", lambda route: route.fulfill(json={**library, "Releases": [online]}))
        page.goto(url)
        expect(page.locator("#release")).to_have_value("local-a")
        page.set_viewport_size({"width": 1120, "height": 820})
        # The build identifier at the end of the label must fit beside the arrow.
        assert page.locator("#release").evaluate("""select => {
            const ctx = document.createElement('canvas').getContext('2d');
            ctx.font = getComputedStyle(select).font;
            return ctx.measureText(select.selectedOptions[0].text).width + 44 <= select.clientWidth;
        }""")
        expect(page.locator("#release")).to_have_attribute("title", label)
        page.locator("#refresh").click()
        expect(page.locator("#refresh")).to_be_enabled()
        expect(page.locator("#release option")).to_have_text(
            ["Bundled dashboard", label, "v2 · Saved", "v1 · Saved"])
        expect(page.locator("#release")).to_have_value("local-a")
        browser.close()


def test_release_actions_stay_in_place_after_download():
    html = (Path(__file__).resolve().parents[2] / "installer/index.html").read_text(encoding="utf-8")
    url = "http://127.0.0.1:63147/app/"
    release = {"ID": "8", "Tag": "v0.1.0-beta.8", "Beta": True}
    archive = r"C:\Users\Driver\Downloads\SupraLink-v0.1.0-beta.8-T24081I-Dashboard.zip"
    library = {"Chart": "Bundled chart", "Releases": [release], "Saved": []}
    with sync_playwright() as playwright:
        browser = playwright.chromium.launch(executable_path=os.getenv("SUPRALINK_TEST_CHROMIUM"))
        page = browser.new_page(viewport={"width": 1120, "height": 820})
        page.route(url, lambda route: route.fulfill(body=html, content_type="text/html"))
        page.route("**/app/offline", lambda route: route.fulfill(json=library))
        page.route("**/app/releases", lambda route: route.fulfill(json=library))
        page.route("**/app/newest", lambda route: route.fulfill(json={
            **library, "NewestID": "8", "Saved": [{**release, "ArchivePath": archive}],
            "ChartResult": "Chart updated"}))
        page.add_init_script("Object.defineProperty(navigator, 'onLine', {get: () => false})")
        page.goto(url)
        buttons = [page.locator("#" + name) for name in ("newest", "addLocal", "download", "refresh")]
        expect(buttons[0]).to_be_enabled()
        before = [b.bounding_box() for b in buttons]
        buttons[0].click()
        expect(page.locator("#filename")).to_have_text(archive)
        expect(page.locator("#download")).to_have_text("Download again")
        assert before == [b.bounding_box() for b in buttons]
        assert before[0]["y"] == before[1]["y"] < before[2]["y"] == before[3]["y"]
        assert before[0]["x"] == before[2]["x"] < before[1]["x"] == before[3]["x"]
        expect(page.locator("#update")).to_be_in_viewport(ratio=1)
        expect(page.locator("#install")).to_be_in_viewport(ratio=1)
        page.set_viewport_size({"width": 375, "height": 760})
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
        browser.close()


if __name__ == "__main__":
    test_release_actions_stay_in_place_after_download()
    test_release_ui()
    test_cached_payload_without_archive()
    test_newest_release_button()
    test_offline_start_explains_how_to_get_the_newest_release()
    test_release_actions_and_selection()
    test_bundled_test_build_survives_startup()
    test_failed_library_load_does_not_replace_a_test_build()
    test_pending_file_read_blocks_vehicle_and_library_actions()
    test_failed_check_is_cleared_for_new_dashboard()
    test_fixed_installer_layout()
    test_local_build_precedes_online_and_offline_releases()
