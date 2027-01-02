set -eu
action=${1:-all}
case "$action" in
  lint|test) verify=check ;;
  all|build) verify=build ;;
  *) echo "unknown Rust check: $action" >&2; exit 2 ;;
esac
set -- --locked --no-default-features
if [ -n "${APPKIT_HEADLESS_PACKAGE:-}" ]; then
  set -- "$@" --package "$APPKIT_HEADLESS_PACKAGE"
fi

# Use only the Python standard library to read Cargo JSON. Keep compiler
# diagnostics on stderr and propagate Cargo failures before checking output.
python3 -I -c '
import json
import os
import re
import subprocess
import sys
from pathlib import Path

def cargo(*args):
    result = subprocess.run(["cargo", *args], stdout=subprocess.PIPE)
    if result.returncode:
        sys.exit(result.returncode if result.returncode > 0 else 128 - result.returncode)
    return result.stdout.decode()

verify, *flags = sys.argv[1:]
tree = cargo("tree", *flags, "-e", "features", "--prefix", "none", "--format", "pkg {p}")
packages = re.findall(r"^pkg (\S+) v\S+(.*)$", tree, re.MULTILINE)
if not packages:
    sys.exit("empty or unrecognized Cargo dependency tree")

meta = json.loads(cargo("metadata", "--locked", "--no-default-features",
                        "--no-deps", "--format-version", "1"))
members = {p["name"]: p for p in meta["packages"]}
selected = os.environ.get("APPKIT_HEADLESS_PACKAGE")
if selected:
    if selected not in members:
        sys.exit(f"expected a workspace package name: {selected}")
    required = {members[selected]["id"]: selected}
else:
    required = {p["id"]: p["name"] for p in members.values()
                if p["id"] in meta["workspace_default_members"]}
if not required:
    sys.exit("no selected workspace package")

# Match Cargo package names, including renamed dependencies. Exempt only
# the starter pair at its own workspace paths, never all path dependencies.
gui = re.compile(
    r"^(iced|gpui|egui|eframe|slint|rfd|muda|tao|wry|tauri|dioxus-desktop|"
    r"gtk[34]?|gdk[34]?|gdk-pixbuf|qt[56]?|dark-light|i-slint|webview2-com|"
    r"winit|wgpu|x11|x11rb|xkbcommon|wayland|smithay-client-toolkit|glutin)([-_]|$)"
)
for name, origin in packages:
    if not gui.match(name):
        continue
    base, _, suffix = name.rpartition("-")
    if suffix in ("core", "cli") and {base + "-core", base + "-cli"} <= members.keys():
        directory = Path(meta["workspace_root"]) / "crates" / name
        if origin in (f" ({directory})", f" ({directory}) (*)"):
            continue
    sys.exit(f"unexpected GUI dependency in headless build: {name}")

# Fresh and cached artifacts must come from this invocation and belong
# to the selected package itself. A build script or test is not a target.
kinds = {"bin", "lib", "rlib", "dylib", "cdylib", "staticlib", "proc-macro"}
for line in cargo(verify, *flags, "--message-format=json-render-diagnostics").splitlines():
    msg = json.loads(line)
    if (msg["reason"] == "compiler-artifact" and not msg["profile"]["test"]
            and kinds.intersection(msg["target"]["kind"])):
        required.pop(msg["package_id"], None)
if required:
    sys.exit("no enabled headless target for " + ", ".join(sorted(required.values())))
' "$verify" "$@"

case "$action" in
  lint|all)
    cargo fmt --all -- --check
    cargo clippy "$@" --all-targets -- -D warnings ;;
esac
case "$action" in test|all) cargo test "$@" ;; esac
