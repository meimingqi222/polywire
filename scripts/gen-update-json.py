#!/usr/bin/env python3
"""Generate update.json for a release directory."""
import hashlib
import json
import os
import sys


def main() -> None:
    if len(sys.argv) != 4:
        raise SystemExit("usage: gen-update-json.py <url-base> <version> <out>")
    base, version, out = sys.argv[1].rstrip("/"), sys.argv[2], sys.argv[3]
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
    with open(out, "w") as f:
        json.dump({"version": version.lstrip("v"), "tag": version, "assets": assets}, f, indent=2)
        f.write("\n")


if __name__ == "__main__":
    main()
