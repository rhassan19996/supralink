"""Exercise the release commands against isolated dashboard payloads."""
from pathlib import Path, PureWindowsPath
import shutil
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest
from xml.etree import ElementTree
from zipfile import ZipFile


class DashboardPackageTest(unittest.TestCase):
    commands = ("package-dashboard.py", "package-windows.py", "package-macos.py")

    def setUp(self):
        root = Path(__file__).resolve().parents[1]
        temp = TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        workspace = Path(temp.name)
        self.tools = workspace / "tools"
        self.tools.mkdir()
        for name in (*self.commands, "dashboard_payload.py"):
            shutil.copy(root / "tools" / name, self.tools / name)
        self.output = workspace / "build"
        self.payload = workspace / "SupraLink"
        shutil.copytree(root / "installer/payload/SupraLink", self.payload)

    def package(self, command):
        return subprocess.run(
            [sys.executable, str(self.tools / command), "--payload", str(self.payload)],
            capture_output=True, text=True,
        )

    def assertBothReject(self, message):
        for command in self.commands:
            with self.subTest(command=command):
                result = self.package(command)
                self.assertNotEqual(result.returncode, 0)
                self.assertIn(message, result.stderr)
        self.assertFalse(list(self.output.glob("*.zip")))

    def test_stale_bundled_native_code_is_rejected(self):
        # The regular release commands use the checked-in payload.
        bundled = self.tools.parent / "installer/payload/SupraLink"
        bundled.parent.mkdir(parents=True)
        self.payload.rename(bundled)
        self.payload = bundled
        (bundled.parents[1] / "native.sha256").write_text("obsolete")
        self.assertBothReject("Outdated bundled native payload")

    def test_default_native_build_requires_current_stamp(self):
        dest = self.output / "native/SupraLink"
        dest.parent.mkdir(parents=True)
        self.payload.rename(dest)
        self.payload = dest
        (dest.parent / "native.sha256").write_text("obsolete")
        self.assertBothReject("Outdated local native payload")

    def test_stamp_covers_compiled_assets(self):
        import importlib.util
        spec = importlib.util.spec_from_file_location("dashboard_payload", self.tools / "dashboard_payload.py")
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
        root = self.tools.parent
        files = {path.name: path.read_bytes() for path in self.payload.iterdir()}
        for name in ("native/supralink/fullscreen_art.py", "native/supralink/footer_layout.py",
                     "native/supralink/bench-include/string", "native/supralink/artwork/footer-1.png",
                     "installer/payload/SupraLink/SupraLink.xml",
                     "installer/payload/SupraLink/SupraLink_ALL_Images.zip"):
            with self.subTest(name=name):
                before = mod.native_stamp(root, files)
                source = root / name
                source.parent.mkdir(parents=True, exist_ok=True)
                source.write_bytes(b"changed")
                self.assertNotEqual(before, mod.native_stamp(root, files))

    def test_missing_swipe_widget_is_rejected(self):
        with ZipFile(self.payload / "SupraLink_ALL_Widgets.zip", "w") as widgets:
            widgets.writestr("Unrelated.pbw", b"unused")
        self.assertBothReject("Dashboard widget database is missing SupraLinkBodySwipe.pbw")

    def test_layout_and_widget_database_must_agree(self):
        layout = self.payload / "SupraLink.xml"
        layout.write_bytes(layout.read_bytes().replace(b'SupraLinkBodySwipe', b'UnusedWidget'))
        self.assertBothReject("Dashboard layout is missing the swipe widget")

    def test_old_native_plugin_cannot_ship_with_swipe_widget(self):
        dashboard = self.payload / "libSupraLink.so"
        dashboard.write_bytes(dashboard.read_bytes().replace(
            b"SupraLink native CID gestures v1", b"SupraLink prior CID input method"))
        self.assertBothReject("Rebuild the SupraLink native dashboard with CID swipe support")

    def test_versioned_dashboard_archive_and_root(self):
        tag = "v0.1.0-beta.6"
        cmd = [sys.executable, str(self.tools / "package-dashboard.py"),
               "--payload", str(self.payload), "--release", tag]
        subprocess.run(cmd, check=True)
        stem = f"SupraLink-{tag}-T24081I-Dashboard"
        with ZipFile(self.output / (stem + ".zip")) as archive:
            self.assertEqual(set(archive.namelist()),
                             {f"{stem}/payload/SupraLink/{p.name}" for p in self.payload.iterdir()})

    def test_portable_release_tag_length(self):
        tag = "v1." + "1" * 29
        stem = f"SupraLink-{tag}-T24081I-Installer-Windows"
        # Explorer's Extract All adds a destination folder matching the ZIP stem.
        downloads = PureWindowsPath("C:/Users/Example User/Downloads")
        exe = downloads / stem / stem / "arm64" / f"SupraLinkInstaller-{tag}.exe"
        self.assertLess(len(str(exe)), 260)
        subprocess.run([sys.executable, str(self.tools / "package-dashboard.py"),
                        "--payload", str(self.payload), "--release", tag], check=True)
        for command in self.commands:
            with self.subTest(command=command):
                result = subprocess.run([sys.executable, str(self.tools / command),
                                         "--release", tag + "1"], capture_output=True, text=True)
                self.assertEqual(result.returncode, 2)
                self.assertIn("--release", result.stderr)

    def test_unpublishable_git_tags_are_rejected(self):
        for tag in ("v1..2", "v1.2.lock"):
            with self.subTest(tag=tag):
                result = subprocess.run(
                    [sys.executable, str(self.tools / "package-dashboard.py"),
                     "--payload", str(self.payload), "--release", tag],
                    capture_output=True, text=True,
                )
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("--release", result.stderr)

    def test_wrong_target_library_is_rejected(self):
        # Change e_machine from ARM to x86-64 while keeping all feature markers.
        with (self.payload / "libSupraLink.so").open("r+b") as binary:
            binary.seek(18)
            binary.write(bytes((62, 0)))
        self.assertBothReject("architecture in libSupraLink.so")

    def test_stale_dial_plugin_cannot_ship_with_live_arc_artwork(self):
        dashboard = self.payload / "libSupraLink.so"
        dashboard.write_bytes(dashboard.read_bytes().replace(
            b"SupraLink live boost arc v1", b"SupraLink old boost lookup"))
        self.assertBothReject("Rebuild the SupraLink native dashboard with live boost arc")

    def test_shift_light_settings_require_matching_plugin(self):
        dashboard = self.payload / "libSupraLink.so"
        dashboard.write_bytes(dashboard.read_bytes().replace(
            b"SupraLink independent shift lights v2", b"SupraLink independent shift lights v1"))
        self.assertBothReject("Rebuild the SupraLink native dashboard with independent shift lights")

    def test_shift_lights_require_a_reachable_submenu(self):
        path = self.payload / "SupraLink.xml"
        layout = ElementTree.parse(path)
        # The row sits in Options or in an Options folder (option_order.py).
        options = next(rows for rows in layout.iter() if rows.find("button[@text='Shift lights']") is not None)
        options.remove(options.find("button[@text='Shift lights']"))
        ElementTree.SubElement(options, "checkbox", text="Shift lights", action="40", model="3636")
        layout.write(path, encoding="utf-8")
        self.assertBothReject("Expected the Shift lights submenu")

    def test_shift_light_checkboxes_require_native_bindings(self):
        path = self.payload / "SupraLink.xml"
        original = path.read_bytes()
        for selector, attribute, value in (
                ("hmiStates/hmiState[@id='4410']/components/checkbox[@id='4415']", "action", "40"),
                ("hmiStates/hmiState[@id='4410']/components/checkbox[@id='300']", "model", "4414"),
                ("actions/raAction[@id='4413']", "id", "99999"),
                ("models/raBoolModel[@id='4414']", "id", "99999")):
            with self.subTest(selector=selector):
                layout = ElementTree.fromstring(original)
                layout.find(f"pluginApp/{selector}").set(attribute, value)
                path.write_bytes(ElementTree.tostring(layout, encoding="utf-8"))
                self.assertBothReject("Expected the Shift lights checkbox")

    def test_incomplete_image_database_is_rejected(self):
        archive = self.payload / "SupraLink_ALL_Images.zip"
        with ZipFile(archive) as images:
            background = images.read("5100.png")
        # A valid ZIP with the background but missing gauges and the footer.
        with ZipFile(archive, "w") as images:
            images.writestr("5100.png", background)
        self.assertBothReject("Dashboard image database is missing")

    def test_oversize_image_database_is_rejected(self):
        archive = self.payload / "SupraLink_ALL_Images.zip"
        # ZIP allows a preamble; pad the intact artwork to the exact cutoff.
        data = archive.read_bytes()
        archive.write_bytes(bytes(1000 * 1024 - len(data)) + data)
        with ZipFile(archive) as images:
            self.assertIsNone(images.testzip())
        self.assertBothReject("Dashboard image database must be below 1000 KiB")

    def test_missing_dynamic_frame_is_rejected(self):
        archive = self.payload / "SupraLink_ALL_Images.zip"
        original = self.payload.parent / "original-images.zip"
        archive.rename(original)
        # The metric face, bar modes, peak marker, fifth footer and the last
        # six-tab footer are selected by native code. Each variant omits one PNG.
        with ZipFile(original) as source:
            for frame in ("5101.png", "51493.png", "51543.png", "51891.png", "52004.png", "52015.png"):
                with self.subTest(frame=frame):
                    self.assertIn(frame, source.namelist())
                    with ZipFile(archive, "w") as images:
                        for info in source.infolist():
                            if info.filename != frame:
                                images.writestr(info.filename, source.read(info), compress_type=info.compress_type)
                    self.assertBothReject("Dashboard image database is missing " + frame)

    def test_dashboard_opened_from_my_vehicle_has_supralink_title(self):
        app = ElementTree.parse(self.payload / "SupraLink.xml").find("pluginApp")
        action_id = app.find("entryButton").attrib["action"]
        target = app.find(f"actions/hmiAction[@id='{action_id}']").attrib["target"]
        dashboard = app.find(f"hmiStates/hmiState[@id='{target}']")
        self.assertEqual(dashboard.attrib["text"], "SupraLink")

    def test_stale_menu_label_is_rejected(self):
        layout = self.payload / "SupraLink.xml"
        app = ElementTree.parse(layout)
        app.find("pluginApp").set("text", "Sport displays+")
        app.write(layout, encoding="utf-8")
        self.assertBothReject("Expected one SupraLink entry under My Vehicle")

    def test_broken_entry_and_stale_dashboard_title_are_rejected(self):
        path = self.payload / "SupraLink.xml"
        original = path.read_bytes()
        for selector, attribute, value in (
                ("entryButton", "action", "99999"),
                ("actions/hmiAction[@id='10']", "target", "3700"),
                ("hmiStates/hmiState[@id='100']", "text", "Sport displays+")):
            with self.subTest(selector=selector):
                layout = ElementTree.fromstring(original)
                layout.find(f"pluginApp/{selector}").set(attribute, value)
                path.write_bytes(ElementTree.tostring(layout, encoding="utf-8"))
                self.assertBothReject("My Vehicle entry must open the SupraLink dashboard")

    def test_fullscreen_label_on_the_wrong_option_is_rejected(self):
        path = self.payload / "SupraLink.xml"
        layout = ElementTree.parse(path)
        options = layout.find("pluginApp/hmiStates/hmiState[@id='100']/optionComponents")
        fullscreen = options.find("checkbox[@model='153']")
        options.find("button").set("text", fullscreen.attrib["text"])
        fullscreen.set("text", "Sport displays+ on full screen")
        layout.write(path, encoding="utf-8")
        self.assertBothReject("Expected the SupraLink fullscreen checkbox in dashboard Options")

    def test_head_unit_stats_needs_its_option_and_tab(self):
        path = self.payload / "SupraLink.xml"
        original = path.read_bytes()
        for selector, attribute, value in (
                ("hmiStates/hmiState[@id='4270']/components/checkbox[@id='4470']", "action", "63"),
                ("hmiStates/hmiState[@id='100']/components/button[@id='355']", "action", "54"),
                ("actions/raAction[@id='57']", "id", "58")):
            with self.subTest(selector=selector):
                layout = ElementTree.fromstring(original)
                layout.find(f"pluginApp/{selector}").set(attribute, value)
                path.write_bytes(ElementTree.tostring(layout, encoding="utf-8"))
                self.assertBothReject("Expected the Show head unit stats checkbox and the Head unit stats tab")

    def test_manifest_must_use_supralinks_own_connector(self):
        # Connector 100 is BoostDeck's. SupraLink has its own so both can be installed.
        manifest = self.payload / "SupraLink.manifest"
        manifest.write_text(manifest.read_text().replace("<id>130</id>", "<id>100</id>"))
        self.assertBothReject("Expected the SupraLink plugin manifest with connector 130")

    def test_binaries_must_not_use_the_boostdeck_folder(self):
        dashboard = self.payload / "libSupraLink.so"
        dashboard.write_bytes(dashboard.read_bytes() + b"/var/opt/hmi/data/ID5/Plugins/BoostDeck/supralink.prefs" + bytes(1))
        self.assertBothReject("own SupraLink plugin folder")

    def test_snapshot_pair_must_match(self):
        # The checked-in legacy binaries are the starting point for these fixtures.
        collector = self.payload / "supralink-collector-qnx"
        dashboard = self.payload / "libSupraLink.so"
        original_worker, original_dashboard = collector.read_bytes(), dashboard.read_bytes()
        # A normal bundled pair is accepted, including the original unmarked pair.
        result = self.package("package-dashboard.py")
        self.assertEqual(result.returncode, 0, result.stderr)
        (self.output / "SupraLink-Dashboard.zip").unlink()

        # Use synthetic markers with distinct versions irrespective of the current bundled ABI.
        original_worker = original_worker.replace(b"SupraLink snapshot ABI:", b"unused snapshot label:")
        original_dashboard = original_dashboard.replace(b"SupraLink snapshot ABI:", b"unused snapshot label:")
        marker = b"SupraLink snapshot ABI: "
        collector.write_bytes(original_worker + marker + b"987\n")
        dashboard.write_bytes(original_dashboard)
        self.assertBothReject("Snapshot ABI mismatch")
        dashboard.write_bytes(original_dashboard + marker + b"988\x00")
        self.assertBothReject("Snapshot ABI mismatch")
        dashboard.write_bytes(original_dashboard + marker + b"987\x00")
        result = self.package("package-dashboard.py")
        self.assertEqual(result.returncode, 0, result.stderr)


if __name__ == "__main__":
    unittest.main()
