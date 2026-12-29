#!/bin/sh
# The commands of a chat, for Claude Code: an MCP server on stdin and stdout.
# It runs as the chat's user and can do nothing by itself. $1 is the list of
# tools; a call is left as a file in ~/calls, where fleetd takes it, checks it
# and runs it as somebody else, and its result comes back beside it.
PATH=/usr/sbin:/usr/bin:/sbin:/bin; export PATH
umask 077
q="$HOME/calls"
mkdir -p "$q" && cd "$q" || exit 1
rm -f ./*.req ./*.taken ./*.res ./*.part
n=0
while IFS= read -r line; do
  id=$(printf %s "$line" | jq -c 'if has("id") then .id else empty end') || continue
  [ -n "$id" ] || continue # nothing is asked
  case $(printf %s "$line" | jq -r '.method // empty | strings') in
  initialize)
    printf %s "$line" | jq -c '{jsonrpc: "2.0", id, result: {protocolVersion: (.params.protocolVersion // "2025-06-18"), capabilities: {tools: {}}, serverInfo: {name: "fleet", version: "1"}}}' ;;
  ping) jq -nc --argjson id "$id" '{jsonrpc: "2.0", $id, result: {}}' ;;
  tools/list) jq -c --argjson id "$id" '{jsonrpc: "2.0", $id, result: {tools: .}}' "$1" ;;
  tools/call)
    n=$((n + 1)); c="$$-$n"
    printf %s "$line" | jq -c '{name: .params.name, args: (.params.arguments // {} | if has("question") then [tojson] else .args // [] end)}' > "$c.part" && mv "$c.part" "$c.req"
    i=0
    while [ ! -e "$c.res" ] && [ "$i" -lt 1800 ]; do i=$((i + 1)); sleep 0.1; done
    if [ ! -e "$c.res" ]; then
      if rm "$c.req" 2>/dev/null; then printf 'It did not run: nobody took the request.' > "$c.res"
      else rm -f "$c.taken"; printf 'No answer came: it may have run.' > "$c.res"; fi
    fi
    jq -Rsc --argjson id "$id" '{jsonrpc: "2.0", $id, result: {content: [{type: "text", text: .}]}}' "$c.res"
    rm -f "$c.res" ;;
  *) jq -nc --argjson id "$id" '{jsonrpc: "2.0", $id, error: {code: -32601, message: "no such method"}}' ;;
  esac
done
