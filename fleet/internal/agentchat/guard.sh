#!/bin/sh
# Claude Code asks this before every tool of a chat (a PreToolUse hook). $1 is
# the folder that may be read, $2 the tools of the profile. Exit 2 refuses, and
# whatever is not plainly inside the folder is refused.
PATH=/usr/sbin:/usr/bin:/sbin:/bin; export PATH # root's folders alone
no() { echo "refused: $1" >&2; exit 2; }
root=$(realpath -e -- "$1") || no "no folder"
in=$(cat) || no "no request"
tool=$(printf %s "$in" | jq -er '.tool_name | strings') || no "no tool"
case ",$2," in *",$tool,"*) ;; *) no "$tool is not a tool of this chat" ;; esac
inside() {
  case $1 in *'
'*) no "a path of two lines" ;; esac
  # Claude Code trims a path and the shell does not: one they could read apart is refused.
  case $1 in [!/.A-Za-z0-9_]* | *[!A-Za-z0-9_./\)\]-]) no "write the path from ./ and without spaces around it" ;; esac
  p=$(cd "$root" && realpath -m -- "$1") || no "no such path"
  case $p in "$root" | "$root"/*) ;; *) no "it is outside this chat's folder" ;; esac
}
field() { printf %s "$in" | jq -r ".tool_input.$1 // empty | strings"; }
pattern() { # one that names its files by itself must stay below the folder it is asked in
  case $1 in [!A-Za-z0-9_.*?\[{!]*) no "start the pattern with a name or a *" ;; esac
  case $1 in /* | '~'* | *..* | *'$'* | *'{/'* | *',/'*) no "the pattern leaves this chat's folder" ;; esac
}
cwd=$(printf %s "$in" | jq -r '.cwd // empty | strings')
[ -z "$cwd" ] || inside "$cwd"
case $tool in
Read)
  f=$(field file_path); [ -n "$f" ] || no "no file"; inside "$f"
  [ -f "$p" ] || no "no such file" ;;
Grep) f=$(field path); inside "${f:-.}"; pattern "$(field glob)" ;;
Glob) f=$(field path); inside "${f:-.}"; pattern "$(field pattern)" ;;
WebSearch | WebFetch | Bash) ;;
mcp__fleet__*) ;; # a command of the profile: fleetd checks what it is given
*) no "$tool is not known here" ;;
esac
exit 0
