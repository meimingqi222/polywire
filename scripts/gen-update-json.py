#!/usr/bin/env python3
"""Generate update.json for a release directory.

Usage: gen-update-json.py <url-base> <version> <out> [notes-file]
"""
import hashlib
import json
import os
import sys


def main() -> None:
    if len(sys.argv) not in (4, 5):
        raise SystemExit("usage: gen-update-json.py <url-base> <version> <out> [notes-file]")
    base, version, out = sys.argv[1].rstrip("/"), sys.argv[2], sys.argv[3]
    notes = ""
    if len(sys.argv) == 5:
        notes_path = sys.argv[4]
        if os.path.isfile(notes_path):
            with open(notes_path, encoding="utf-8") as f:
                notes = f.read().strip()
        else:
            raise SystemExit(f"notes file not found: {notes_path}")
    directory = os.path.dirname(out) or "."
    assets = []
    for name in sorted(os.listdir(directory)):
        if not (name.endswith((".tar.gz", ".zip", ".dmg")) or
                (name.lower().startswith("polywire-setup-") and name.endswith(".exe"))):
            continue
        path = os.path.join(directory, name)
        if not os.path.isfile(path):
            continue
        h = hashlib.sha256()
        with open(path, "rb") as f:
            for chunk in iter(lambda: f.read(1 << 20), b""):
                h.update(chunk)
        assets.append({
            "name": name,
            "url": f"{base}/{name}",
            "size": os.path.getsize(path),
            "sha256": h.hexdigest(),
        })
    manifest = {"version": version.lstrip("v"), "tag": version, "assets": assets}
    if notes:
        manifest["notes"] = notes
    with open(out, "w") as f:
        json.dump(manifest, f, indent=2)
        f.write("\n")


if __name__ == "__main__":
    main()
