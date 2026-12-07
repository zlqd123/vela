"""Add the application and compiled dependency licenses to a Windows ZIP."""

import json
import re
import subprocess
import sys
from pathlib import Path
from zipfile import ZIP_DEFLATED, ZipFile


def go_output(*args):
    return subprocess.check_output(
        ["go", *args], cwd=ROOT, encoding="utf-8"
    ).strip()


def json_objects(text):
    decoder = json.JSONDecoder()
    offset = 0
    while offset < len(text):
        if text[offset].isspace():
            offset += 1
            continue
        value, offset = decoder.raw_decode(text, offset)
        yield value


def collect(archive):
    modules = {}
    for package in json_objects(go_output("list", "-deps", "-tags", "prod", "-json", ".")):
        module = package.get("Module")
        if not module or module.get("Main"):
            continue
        effective = module.get("Replace") or module
        directory = effective.get("Dir") or module.get("Dir")
        if not directory:
            raise RuntimeError(f"Missing module directory: {module['Path']}")
        label = module["Path"] + "@" + module.get("Version", "local")
        modules[label] = Path(directory)

    documents = [(ROOT / "LICENSE", "LICENSE")]
    documents.append((Path(go_output("env", "GOROOT")) / "LICENSE", "licenses/Go/LICENSE"))
    missing = []
    notice = re.compile(r"^(licen[cs]e|copying|copyright|notice|third[_-]party|patents)([._-]|$)", re.I)
    for label, directory in sorted(modules.items()):
        found = [p for p in directory.iterdir() if p.is_file() and notice.match(p.name)]
        if not found:
            missing.append(label)
        documents.extend((p, f"licenses/{label}/{p.name}") for p in sorted(found))
    if missing:
        raise RuntimeError("Missing dependency notices: " + ", ".join(missing))
    for source, _ in documents:
        if not source.is_file():
            raise FileNotFoundError(source)

    with ZipFile(archive, "a", ZIP_DEFLATED) as package:
        existing = set(package.namelist())
        for source, destination in documents:
            if destination in existing:
                raise RuntimeError(f"Archive already contains {destination}")
            package.write(source, destination)
        package.writestr("licenses/modules.txt", "\n".join(sorted(modules)) + "\n")
    print(f"Included {len(documents)} license/notice files for {len(modules)} dependency modules")


ROOT = Path(__file__).resolve().parent.parent
if __name__ == "__main__":
    if len(sys.argv) != 2:
        raise SystemExit("usage: python .github/package_windows.py <Windows ZIP>")
    collect(Path(sys.argv[1]).resolve())
