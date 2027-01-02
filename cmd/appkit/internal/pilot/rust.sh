set -eu
# Check the workspace's default members or one explicit headless package.
action=${1:-all}
set -- --locked --no-default-features
if [ -n "${APPKIT_HEADLESS_PACKAGE:-}" ]; then
  set -- "$@" --package "$APPKIT_HEADLESS_PACKAGE"
fi

# Capture first so a Cargo failure cannot disappear behind a successful filter.
tree=$(cargo tree "$@" -e features --prefix none --format '{p}')
printf '%s\n' "$tree" | awk '
  $2 ~ /^v[0-9]/ {
    packages++
    if ($1 ~ /^(iced|gpui|egui|eframe|slint|rfd|muda|tao|wry|tauri|dioxus-desktop)(_|$)/ ||
        $1 ~ /^(gtk[34]?|gdk[34]?|gdk-pixbuf|qt[56]?|dark-light|i-slint|webview2-com)([-_]|$)/ ||
        $1 ~ /^(winit|wgpu|x11|x11rb|xkbcommon|wayland|smithay-client-toolkit|glutin)([-_]|$)/) {
      print "unexpected GUI dependency in headless build:", $1
      bad = 1
    }
  }
  END {
    if (!packages) print "empty or unrecognized Cargo dependency tree"
    exit (bad || !packages)
  }
' >&2

case "$action" in
  lint|all)
    cargo fmt --all -- --check
    cargo clippy "$@" --all-targets -- -D warnings ;;
  test|build) ;;
  *) echo "unknown Rust check: $action" >&2; exit 2 ;;
esac
case "$action" in test|all) cargo test "$@" ;; esac
case "$action" in build|all) cargo build "$@" ;; esac
