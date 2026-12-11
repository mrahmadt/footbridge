#!/usr/bin/env python3
"""Inventory the licenses of every Go package linked into the engine.

For each non-standard package the engine imports, the nearest license file
between the package directory and its module root is classified. The script
writes a Markdown inventory and a plain-text notices file that reproduces
every license text, as BSD and MIT terms require for binary distribution.

It exits non-zero when a linked package has no license file or a license
outside the allowed set, so CI can block a release on it.

Usage:
  Scripts/license-inventory.py [--markdown PATH] [--notices PATH] [--check]
"""

import argparse
import json
import os
import re
import subprocess
import sys

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
ENGINE = "./engine/cmd/footbridge-engine"
TAGS = "ts_omit_logtail,ts_omit_netlog"
ALLOWED = {"Apache-2.0", "MIT", "BSD-2-Clause", "BSD-3-Clause", "ISC", "Unlicense"}
LICENSE_NAME = re.compile(r"^(LICEN[CS]E|COPYING)([._-].*)?$", re.IGNORECASE)
EXTRA_NAME = re.compile(r"^(NOTICE|PATENTS)([._-].*)?$", re.IGNORECASE)


def classify(text):
    t = re.sub(r"\s+", " ", text)
    found = []
    if "Apache License" in t and "Version 2.0" in t:
        found.append("Apache-2.0")
    if "Permission is hereby granted, free of charge" in t:
        found.append("MIT")
    if "Redistribution and use in source and binary forms" in t:
        if re.search(r"Neither the name|names of (its|the) contributors|name of the copyright holder", t):
            found.append("BSD-3-Clause")
        else:
            found.append("BSD-2-Clause")
    if re.search(r"Permission to use, copy, modify, and(/or)? distribute this software for any purpose", t):
        found.append("ISC")
    if "free and unencumbered software released into the public domain" in t:
        found.append("Unlicense")
    if "Mozilla Public License" in t and "2.0" in t:
        found.append("MPL-2.0")
    return found


def go(*args, env=None):
    full = dict(os.environ, GOOS="darwin", GOARCH="arm64", GOFLAGS="-mod=mod")
    if env:
        full.update(env)
    return subprocess.run(["go", *args], cwd=ROOT, env=full, check=True, capture_output=True, text=True).stdout


def packages():
    out = go("list", "-deps", "-tags", TAGS, "-json=ImportPath,Dir,Standard,Module", ENGINE)
    decoder = json.JSONDecoder()
    index = 0
    while index < len(out):
        while index < len(out) and out[index].isspace():
            index += 1
        if index >= len(out):
            break
        value, index = decoder.raw_decode(out, index)
        yield value


def nearest_license(directory, module_dir):
    current = directory
    while True:
        try:
            names = sorted(os.listdir(current))
        except OSError:
            names = []
        licenses = [n for n in names if LICENSE_NAME.match(n) and os.path.isfile(os.path.join(current, n))]
        if licenses:
            extras = [n for n in names if EXTRA_NAME.match(n) and os.path.isfile(os.path.join(current, n))]
            return current, licenses, extras
        if os.path.samefile(current, module_dir) or current == os.path.dirname(current):
            return None, [], []
        current = os.path.dirname(current)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--markdown")
    parser.add_argument("--notices")
    parser.add_argument("--check", action="store_true", help="only report problems")
    args = parser.parse_args()

    goroot = go("env", "GOROOT").strip()
    goversion = go("env", "GOVERSION").strip()
    entries = {}
    problems = []
    for pkg in packages():
        if pkg.get("Standard"):
            continue
        module = pkg.get("Module") or {}
        if module.get("Main"):
            continue
        module_dir = module.get("Dir")
        if not module_dir:
            problems.append(f"{pkg['ImportPath']}: module source not available")
            continue
        where, licenses, extras = nearest_license(pkg["Dir"], module_dir)
        if not where:
            problems.append(f"{pkg['ImportPath']}: no license file")
            continue
        key = (module["Path"], module.get("Version", ""), where)
        entry = entries.setdefault(key, {"packages": [], "licenses": licenses, "extras": extras})
        entry["packages"].append(pkg["ImportPath"])

    rows = []
    for (path, version, where), entry in sorted(entries.items()):
        texts = []
        kinds = []
        for name in entry["licenses"]:
            with open(os.path.join(where, name), encoding="utf-8", errors="replace") as f:
                text = f.read()
            texts.append((name, text))
            kinds.extend(k for k in classify(text) if k not in kinds)
        for name in entry["extras"]:
            with open(os.path.join(where, name), encoding="utf-8", errors="replace") as f:
                texts.append((name, f.read()))
        if not kinds:
            problems.append(f"{path} {version}: unrecognized license in {', '.join(entry['licenses'])}")
        elif not set(kinds) <= ALLOWED:
            problems.append(f"{path} {version}: {', '.join(kinds)} needs review")
        location = os.path.relpath(where, where[: where.index("@")] + "@" + version) if "@" in where else "."
        rows.append({
            "module": path,
            "version": version,
            "location": "" if location == "." else location,
            "licenses": kinds or ["UNKNOWN"],
            "packages": len(entry["packages"]),
            "texts": texts,
        })

    go_texts = []
    for name in ("LICENSE", "PATENTS"):
        for base in (goroot, os.path.dirname(goroot)):
            path = os.path.join(base, name)
            if os.path.isfile(path):
                with open(path, encoding="utf-8") as f:
                    go_texts.append((name, f.read()))
                break
    if not go_texts or go_texts[0][0] != "LICENSE":
        problems.append("Go standard library: LICENSE not found near GOROOT")
    rows.insert(0, {"module": "Go standard library", "version": goversion, "location": "",
                    "licenses": classify(go_texts[0][1]) if go_texts else ["UNKNOWN"],
                    "packages": None, "texts": go_texts})

    if args.markdown:
        with open(args.markdown, "w", encoding="utf-8") as f:
            f.write("# Third-party licenses\n\n")
            f.write("Generated by `Scripts/license-inventory.py` from the packages linked into the "
                    f"`footbridge-engine` binary (darwin/arm64, tags `{TAGS}`). Do not edit by hand.\n\n")
            f.write("The Swift app also embeds [Sparkle](https://sparkle-project.org/) for software updates. "
                    "Its license and bundled notices ship at `Contents/Resources/Sparkle-LICENSE.txt`. "
                    "The native bridge uses only system frameworks and libraries.\n\n")
            f.write("The full license texts ship in the app bundle at "
                    "`Contents/Resources/ThirdPartyNotices.txt`.\n\n")
            f.write("| Module | Version | License | Linked packages |\n|---|---|---|---|\n")
            for row in rows:
                name = row["module"] + (f" (`{row['location']}`)" if row["location"] else "")
                count = "toolchain" if row["packages"] is None else str(row["packages"])
                f.write(f"| {name} | {row['version']} | {', '.join(row['licenses'])} | {count} |\n")
    if args.notices:
        with open(args.notices, "w", encoding="utf-8") as f:
            f.write("Footbridge includes the following third-party software.\n")
            for row in rows:
                title = f"{row['module']} {row['version']}" + (f" ({row['location']})" if row["location"] else "")
                for name, text in row["texts"]:
                    f.write("\n" + "=" * 78 + "\n")
                    f.write(f"{title} - {name}\n")
                    f.write("=" * 78 + "\n\n")
                    f.write(text.rstrip() + "\n")

    for problem in problems:
        print(f"license-inventory: {problem}", file=sys.stderr)
    if not args.check:
        print(f"license-inventory: {len(rows)} entries, {len(problems)} problems", file=sys.stderr)
    return 1 if problems else 0


if __name__ == "__main__":
    sys.exit(main())
