#!/usr/bin/env bash
# Last step of a failed job: the error lines once more, at the end of the log.
f="$OUT/errors.txt"
if [ -s "$f" ]; then
  echo "================ errors ================"
  cat "$f"
  {
    echo '### Errors'
    echo '```'
    head -c 60000 "$f"
    echo '```'
  } >>"$GITHUB_STEP_SUMMARY"
else
  echo "no compile or run errors were collected: read the failed step above"
fi
