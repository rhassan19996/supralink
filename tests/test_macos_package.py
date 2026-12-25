"""Verify the Apple Silicon app bundle without requiring an Apple host."""
import importlib.util
from pathlib import Path
import plistlib
import stat
import struct
import tempfile
import unittest
from zipfile import ZipFile
import sys

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tools"))
SPEC = importlib.util.spec_from_file_location("package_macos", ROOT / "tools/package-macos.py")
PACKAGE = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(PACKAGE)


class MacPackageTest(unittest.TestCase):
    def test_rejects_wrong_executable_architecture_and_missing_payload(self):
        good = struct.pack("<IIII", 0xFEEDFACF, 0x0100000C, 0, 2) + bytes(16) + b"payload-content"
        PACKAGE.check_macho(good, {"SupraLink/file": b"payload-content"})
        for data in (b"MZ" + good, good.replace(struct.pack("<I", 0x0100000C), struct.pack("<I", 0x01000007), 1)):
            with self.subTest(data=data[:16]), self.assertRaises(ValueError):
                PACKAGE.check_macho(data, {})
        with self.assertRaisesRegex(ValueError, "missing embedded"):
            PACKAGE.check_macho(good, {"SupraLink/file": b"different-content"})

    def test_bundle_preserves_executable_and_verifies_archived_payload(self):
        from hashlib import sha256
        payload = {"SupraLink/file": b"dashboard-payload", "tools/gaugedeck-fileops": b"fileops-payload"}
        executable = struct.pack("<IIII", 0xFEEDFACF, 0x0100000C, 0, 2) + bytes(16) + b"".join(payload.values())
        files = {
            PACKAGE.EXECUTABLE: executable,
            f"{PACKAGE.APP}/Contents/Info.plist": PACKAGE.app_plist("local-test"),
            "payload/SupraLink/file": payload["SupraLink/file"],
        }
        files["SHA256SUMS.txt"] = "".join(f"{sha256(data).hexdigest()}  {name}\n" for name, data in sorted(files.items())).encode()
        with tempfile.TemporaryDirectory() as directory:
            archive = Path(directory) / "installer.zip"
            PACKAGE.write_archive(archive, files)
            PACKAGE.verify_archive(archive, payload)
            with ZipFile(archive) as zipped:
                mode = zipped.getinfo(PACKAGE.EXECUTABLE).external_attr >> 16
                self.assertEqual(mode, stat.S_IFREG | 0o755)
                info = plistlib.loads(zipped.read(f"{PACKAGE.APP}/Contents/Info.plist"))
                self.assertEqual(info["CFBundleExecutable"], "SupraLinkInstaller")
                self.assertIn("ENET", info["NSLocalNetworkUsageDescription"])
            files["payload/SupraLink/file"] = b"wrong-payload"
            PACKAGE.write_archive(archive, files)
            with self.assertRaisesRegex(ValueError, "payload mismatch"):
                PACKAGE.verify_archive(archive, payload)


if __name__ == "__main__":
    unittest.main()
