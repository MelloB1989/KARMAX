# Shared by the two *-shots.sh scripts.
#
# The example may set how long to wait, in example/ci.json:
#   {"settle": 8, "video": 25}
# settle: seconds from launch until a scene stands still; video: length of the
# recording of scene=all.
ci_value() {
  local v=""
  if [ -f "$EXAMPLE/ci.json" ]; then
    v=$(python3 -c 'import json,sys; print(int(json.load(open(sys.argv[1])).get(sys.argv[2], "")))' "$EXAMPLE/ci.json" "$1" 2>/dev/null)
  fi
  echo "${v:-$2}"
}
SETTLE=$(ci_value settle 8)
VIDEO=$(ci_value video 25)
SCENES="all stream question card long"
LARGE_SCENES="all question card"

url() { echo "expochat://play?scene=$1&look=$2"; }

# A strip of 12 frames across the video, if ffmpeg can be had.
filmstrip() {
  local video=$1 out=$2 ff
  ff=$(command -v ffmpeg)
  if [ -z "$ff" ]; then
    python3 -m pip install --quiet --break-system-packages imageio-ffmpeg==0.6.0 &&
      ff=$(python3 -c 'import imageio_ffmpeg; print(imageio_ffmpeg.get_ffmpeg_exe())')
  fi
  [ -n "$ff" ] || { echo "no ffmpeg: no film strip"; return 0; }
  "$ff" -loglevel error -y -i "$video" \
    -vf "fps=12/$VIDEO,scale=300:-2,tile=6x2:padding=8:color=gray" \
    -frames:v 1 "$out" || echo "ffmpeg failed: no film strip"
}
