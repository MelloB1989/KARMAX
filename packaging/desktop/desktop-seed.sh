#!/usr/bin/env bash
# Seed a friendly native desktop for the current user (idempotent, never overwrites):
#   - XDG dirs (~/Desktop ~/Downloads ~/Documents) + ~/.config/user-dirs.dirs
#   - ~/Desktop shortcuts: Chrome, Terminal, Files, Text Editor
#   - ~/.config/gtk-3.0/bookmarks for file managers
#   - xdg-mime default handlers (folders, text, PDF, images, http/https)
# Run by desktop-session.sh on every start and by install.sh (files step).
set -uo pipefail

HOME_DIR="${HOME:?}"

mkdir -p "$HOME_DIR/Desktop" "$HOME_DIR/Downloads" "$HOME_DIR/Documents" "$HOME_DIR/.config/gtk-3.0"

if [ ! -f "$HOME_DIR/.config/user-dirs.dirs" ]; then
  cat > "$HOME_DIR/.config/user-dirs.dirs" <<'EOT'
XDG_DESKTOP_DIR="$HOME/Desktop"
XDG_DOWNLOAD_DIR="$HOME/Downloads"
XDG_DOCUMENTS_DIR="$HOME/Documents"
EOT
fi
[ -f "$HOME_DIR/.config/user-dirs.locale" ] || printf 'en_US\n' > "$HOME_DIR/.config/user-dirs.locale"

if [ ! -f "$HOME_DIR/.config/gtk-3.0/bookmarks" ]; then
  mkdir -p "$HOME_DIR/.karmax"
  cat > "$HOME_DIR/.config/gtk-3.0/bookmarks" <<EOT
file://$HOME_DIR/Desktop Desktop
file://$HOME_DIR/Downloads Downloads
file://$HOME_DIR/Documents Documents
file://$HOME_DIR/.karmax KARMAX
EOT
fi

# write_shortcut <file> <name> <comment> <icon> <exec> <mime-or-empty>
write_shortcut() {
  local f="$HOME_DIR/Desktop/$1"
  [ -e "$f" ] && return 0
  {
    printf '[Desktop Entry]\nType=Application\nName=%s\nComment=%s\nIcon=%s\nExec=%s\nTerminal=false\n' "$2" "$3" "$4" "$5"
    [ -n "$6" ] && printf 'MimeType=%s\n' "$6"
  } > "$f"
  chmod +x "$f"
}

first_of() { for c in "$@"; do command -v "$c" >/dev/null 2>&1 && { echo "$c"; return 0; }; done; return 1; }

CHROME="$(first_of google-chrome google-chrome-stable chromium chromium-browser || true)"
TERM_APP="$(first_of ptyxis xfce4-terminal gnome-terminal xterm || true)"
FILES_APP="$(first_of nautilus thunar pcmanfm || true)"
EDIT_APP="$(first_of gnome-text-editor gedit mousepad || true)"

[ -n "$CHROME" ]    && write_shortcut "google-chrome.desktop" "Google Chrome" "Web browser" "web-browser" "$CHROME" ""
[ -n "$TERM_APP" ]  && write_shortcut "terminal.desktop" "Terminal" "Command line" "utilities-terminal" "$TERM_APP" ""
[ -n "$FILES_APP" ] && write_shortcut "files.desktop" "Files" "File manager" "system-file-manager" "$FILES_APP $HOME_DIR" ""
[ -n "$EDIT_APP" ]  && write_shortcut "text-editor.desktop" "Text Editor" "Edit text and code" "accessories-text-editor" "$EDIT_APP" "text/plain;"

# Default handlers so xdg-open picks real apps. First installed candidate wins.
if command -v xdg-mime >/dev/null 2>&1; then
  APPDIRS=(/usr/share/applications /usr/local/share/applications "$HOME_DIR/.local/share/applications")
  have_desktop() { for d in "${APPDIRS[@]}"; do [ -f "$d/$1" ] && return 0; done; return 1; }
  # set_default "<mime types, space separated>" desktop-file...
  set_default() {
    local mimes="$1"; shift
    local df
    for df in "$@"; do
      if have_desktop "$df"; then
        # shellcheck disable=SC2086
        xdg-mime default "$df" $mimes 2>/dev/null || true
        return 0
      fi
    done
  }
  set_default "inode/directory" org.gnome.Nautilus.desktop nautilus.desktop thunar.desktop Thunar.desktop
  set_default "text/plain text/markdown text/x-python text/x-shellscript application/json application/xml" \
    org.gnome.TextEditor.desktop org.xfce.mousepad.desktop mousepad.desktop gedit.desktop
  set_default "application/pdf" org.gnome.Papers.desktop papers.desktop org.gnome.Evince.desktop evince.desktop
  set_default "image/png image/jpeg image/gif image/webp image/svg+xml image/bmp" \
    org.gnome.Loupe.desktop loupe.desktop eog.desktop org.gnome.eog.desktop
  set_default "x-scheme-handler/http x-scheme-handler/https text/html" \
    google-chrome.desktop google-chrome-stable.desktop chromium.desktop
fi
exit 0
