"""Package the existing browser-based installer for Apple Silicon Macs."""
import argparse
from hashlib import sha256
import os
from pathlib import Path
import plistlib
import shutil
import stat
import struct
import subprocess
import tempfile
from zipfile import ZipFile, ZipInfo, ZIP_DEFLATED

from dashboard_payload import read_dashboard_payload, release_tag


APP = "SupraLink Installer.app"
EXECUTABLE = f"{APP}/Contents/MacOS/SupraLinkInstaller"


def check_macho(data, embedded):
    if len(data) < 32:
        raise ValueError("Missing Apple Silicon Mach-O executable")
    magic, cpu, _, kind = struct.unpack_from("<IIII", data)
    if (magic, cpu, kind) != (0xFEEDFACF, 0x0100000C, 2):
        raise ValueError("Expected an arm64 macOS executable")
    for name, content in embedded.items():
        if not content or content not in data:
            raise ValueError(f"Mac executable is missing embedded {name}")


def app_plist(version):
    return plistlib.dumps({
        "CFBundleName": "SupraLink Installer",
        "CFBundleDisplayName": "SupraLink Installer",
        "CFBundleIdentifier": "org.supralink.installer",
        "CFBundleExecutable": "SupraLinkInstaller",
        "CFBundlePackageType": "APPL",
        "CFBundleVersion": "1",
        "CFBundleShortVersionString": "0.1.0",
        "SupraLinkDashboardBuild": version,
        "LSMinimumSystemVersion": "14.0",
        "NSHighResolutionCapable": True,
        "NSLocalNetworkUsageDescription": "Connect to your Supra head unit and diagnostic gateway over a wired ENET adapter.",
    }, sort_keys=True)


def write_archive(destination, files):
    with ZipFile(destination, "w", ZIP_DEFLATED) as archive:
        for name, content in sorted(files.items()):
            entry = ZipInfo(name)
            entry.create_system = 3
            mode = 0o755 if name == EXECUTABLE else 0o644
            entry.external_attr = (stat.S_IFREG | mode) << 16
            entry.compress_type = ZIP_DEFLATED
            archive.writestr(entry, content)


def verify_archive(archive_path, embedded):
    with ZipFile(archive_path) as archive:
        if archive.testzip() is not None:
            raise ValueError("Mac ZIP failed its CRC check")
        executable = archive.read(EXECUTABLE)
        check_macho(executable, embedded)
        mode = archive.getinfo(EXECUTABLE).external_attr >> 16
        if not mode & stat.S_IXUSR:
            raise ValueError("Mac app executable permission is missing")
        info = plistlib.loads(archive.read(f"{APP}/Contents/Info.plist"))
        if info["CFBundleExecutable"] != "SupraLinkInstaller" or info["CFBundlePackageType"] != "APPL":
            raise ValueError("Mac app metadata does not match the executable")
        for name, data in embedded.items():
            if name.startswith("SupraLink/") and archive.read("payload/" + name) != data:
                raise ValueError(f"Mac ZIP payload mismatch: {name}")
        sums = archive.read("SHA256SUMS.txt").decode()
        expected = "".join(f"{sha256(archive.read(name)).hexdigest()}  {name}\n"
                           for name in sorted(archive.namelist()) if name != "SHA256SUMS.txt")
        if sums != expected:
            raise ValueError("Mac ZIP checksum manifest does not match its contents")


def main():
    root = Path(__file__).resolve().parents[1]
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--payload", type=Path, default=root / "build/native/SupraLink")
    parser.add_argument("--release", type=release_tag)
    args = parser.parse_args()
    # Preserve the existing native architecture, ABI, assets and build-stamp gates.
    payload = {f"SupraLink/{name}": data for name, data in read_dashboard_payload(args.payload).items()}
    payload["tools/gaugedeck-fileops"] = (root / "installer/payload/tools/gaugedeck-fileops").read_bytes()
    if not all(payload.values()):
        raise ValueError("Installer payload contains an empty file")
    manifest = "".join(f"{sha256(data).hexdigest()}  {name}\n" for name, data in sorted(payload.items()))
    version = args.release or "local-" + sha256(manifest.encode()).hexdigest()
    env = dict(os.environ, CGO_ENABLED="0", GOPROXY="off", GOTOOLCHAIN="local",
               GOFLAGS="-mod=readonly")
    # Cross-compilation flags must not leak into the host test run.
    env.pop("GOOS", None)
    env.pop("GOARCH", None)
    go = os.environ.get("GO", "go")
    out = root / "build"
    out.mkdir(exist_ok=True)
    stem = f"SupraLink-{args.release}-Installer-macOS-arm64" if args.release else "SupraLink-Installer-macOS-arm64"
    destination = out / (stem + ".zip")
    with tempfile.TemporaryDirectory(dir=out) as temporary:
        work = Path(temporary)
        installer = work / "installer"
        shutil.copytree(root / "installer", installer,
                        ignore=shutil.ignore_patterns("payload"))
        for name, data in payload.items():
            target = installer / "payload" / name
            target.parent.mkdir(parents=True, exist_ok=True)
            target.write_bytes(data)
        subprocess.run([go, "version"], env=env, check=True)
        subprocess.run([go, "test", "-count=1", "./..."], cwd=installer,
                       env=dict(env, SUPRALINK_TEST_SOURCE_DIR=str(root / "installer")), check=True)
        executable = work / "SupraLinkInstaller"
        subprocess.run([go, "build", "-buildvcs=false", "-trimpath", "-ldflags",
                        f"-X main.dashboardRelease={version}", "-o", str(executable), "."],
                       cwd=installer, env=dict(env, GOOS="darwin", GOARCH="arm64"), check=True)
        binary = executable.read_bytes()
        check_macho(binary, payload)
        files = {
            EXECUTABLE: binary,
            f"{APP}/Contents/Info.plist": app_plist(version),
            "README.md": (root / "macos/README.md").read_bytes(),
            "LICENSE": (root / "LICENSE").read_bytes(),
        }
        files.update({"payload/" + name: data for name, data in payload.items() if name.startswith("SupraLink/")})
        files["SHA256SUMS.txt"] = "".join(f"{sha256(data).hexdigest()}  {name}\n"
                                          for name, data in sorted(files.items())).encode()
        archive = work / destination.name
        write_archive(archive, files)
        verify_archive(archive, payload)
        archive.replace(destination)
    print("Verified macOS arm64: Mach-O architecture, executable permission, app metadata, embedded payload and ZIP checksums")
    print("Unsigned development package; macOS launch, ENET and parked-car validation are still required.")
    print(destination.resolve())
    print("SHA256 " + sha256(destination.read_bytes()).hexdigest())


if __name__ == "__main__":
    main()
