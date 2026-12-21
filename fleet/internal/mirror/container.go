package mirror

// FastForwardScript runs in an agent's container, as the agent, with git its
// own: it brings the checkout $1's base branch $2, checked out there, up to
// refs/remotes/origin/$2, which fleetd fetched. A checkout fleetd only
// made (HEAD unborn) is checked out; a dirty or diverged one is a note.
const FastForwardScript = `w=$1 b=$2
cd "$w" 2>/dev/null || { echo "note: $w is not there: not fast-forwarded"; exit 0; }
[ "$(git symbolic-ref -q --short HEAD)" = "$b" ] || exit 0
if ! git rev-parse -q --verify HEAD >/dev/null; then
  git checkout -q -B "$b" --track "origin/$b" >/dev/null 2>&1 || echo "note: $w could not check out $b: run git checkout -B $b --track origin/$b"
elif [ -n "$(git status --porcelain --ignore-submodules=all)" ]; then
  echo "note: $b is checked out dirty in $w: not fast-forwarded; run git merge --ff-only origin/$b when it is clean"
else
  git merge -q --ff-only "refs/remotes/origin/$b" >/dev/null 2>&1 || echo "note: $b in $w has commits origin lacks: not fast-forwarded"
fi
`
