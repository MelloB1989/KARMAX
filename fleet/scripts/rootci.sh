#!/usr/bin/env bash
# rootci.sh: vet, gofmt and the race suite of the repository's root Go module,
# on a build host.
#
#   fleet/scripts/rootci.sh [--host <ssh host>] [--shards <n>] [--procs <n>] [--lock <file>] <branch>
#
# It tests the branch as pushed to origin, not your working tree. The host needs
# ssh, git, go, a C compiler, python3 and flock, and no access to GitHub: the commit is
# pushed to a mirror there. Everything stays under ~/rootci on the host.
#
#   --host    default: the host in DOCKER_HOST=ssh://…
#   --shards  packages tested at the same time (default 6)
#   --procs   go's -p within each (default 2)
#   --lock    a lock file on the host to wait for, relative to its home
#             (default: one per repository, so two runs never share a checkout)
#
# A failed test is rerun alone 3 times. Any pass makes it flaky, none makes it
# real. Both are printed in full.
#
# exit: 0 all passed, 1 a real failure, 2 it could not run, 3 only flaky failures
set -euo pipefail

usage() { sed -n '5,5s/^# *//p' "$0" >&2; exit 2; }
die() { echo "rootci: $*" >&2; exit 2; }

host='' shards=6 procs=2 lock='' branch=''
case ${DOCKER_HOST:-} in ssh://*) host=${DOCKER_HOST#ssh://} ;; esac
while [ $# -gt 0 ]; do
  case $1 in
    --host | --shards | --procs | --lock)
      [ $# -ge 2 ] || usage
      declare "${1#--}=$2"; shift 2 ;;
    -*) usage ;;
    *) [ -z "$branch" ] || usage; branch=$1; shift ;;
  esac
done
[ -n "$branch" ] || usage
[ -n "$host" ] || die "no build host: pass --host <ssh host>"
case $host in -*) die "bad host $host" ;; esac
[[ $shards =~ ^[1-9][0-9]*$ && $procs =~ ^[1-9][0-9]*$ ]] || die "--shards and --procs take a number"

root=$(git rev-parse --show-toplevel) || die "run it inside the repository"
cd "$root"
url=$(git remote get-url origin) || die "the repository has no origin"
name=$(basename "${url%/}" .git | tr -c 'A-Za-z0-9._\n-' _)
# FETCH_HEAD stays alone: two runs in one repository would share it.
sha=$(git ls-remote origin "refs/heads/$branch" | cut -f1) || die "cannot read origin"
[ -n "$sha" ] || die "origin has no branch $branch"
git fetch -q --no-tags --no-write-fetch-head origin "refs/heads/$branch" || die "cannot fetch $branch"
git cat-file -e "$sha^{commit}" || die "$branch moved while it was fetched: run it again"

export GIT_SSH_COMMAND="${GIT_SSH_COMMAND:-ssh -o BatchMode=yes}"
remote="rootci/$name"
ssh -o BatchMode=yes "$host" "mkdir -p $remote && { [ -d $remote/mirror.git ] || git init -q --bare $remote/mirror.git; }" ||
  die "cannot prepare $host"
git push -q --no-verify --force "$host:$remote/mirror.git" "$sha:refs/heads/rootci-$sha" || die "cannot push to $host"

runner=$(cat <<'PY'
import collections, fcntl, json, os, queue, re, shutil, signal, subprocess, sys, tempfile, threading, time

base, sha, branch, shards, procs, lock = sys.argv[1:7]
shards = int(shards)
os.chdir(os.path.expanduser("~"))
base = os.path.abspath(base)
src = os.path.join(base, "src")
times_file = os.path.join(base, "times.json")
RERUNS = 3

def say(*a):
    print(*a, flush=True)

class CannotRun(Exception):
    pass

def go_env(name):
    return subprocess.run(["go", "env", name], capture_output=True, text=True, check=True).stdout.strip()

def main():
    waited = time.time()
    held = open(lock or os.path.join(base, "lock"), "a")
    try:
        fcntl.flock(held, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        say("waiting for another run on this host")
        fcntl.flock(held, fcntl.LOCK_EX)
    # --lock may name a lock that others share, so the checkout keeps its own.
    own = open(os.path.join(base, "lock"), "a") if lock else None
    if own:
        fcntl.flock(own, fcntl.LOCK_EX)
    waited = time.time() - waited
    # Short, because tests put unix sockets under it.
    tmp = tempfile.mkdtemp(prefix="rci", dir="/tmp")
    try:
        return run(tmp, waited)
    finally:
        shutil.rmtree(tmp, ignore_errors=True)
        shutil.rmtree(src, ignore_errors=True)
        subprocess.run(["git", "--git-dir", os.path.join(base, "mirror.git"), "update-ref", "-d", "refs/heads/rootci-" + sha])

def run(tmp, waited):
    start = time.time()
    # Tests get a home of their own. The caches stay, and so does the path of the
    # checkout: go keys its build cache by path, so a new one would rebuild all.
    env = dict(os.environ, CGO_ENABLED="1", GOCACHE=go_env("GOCACHE"), GOMODCACHE=go_env("GOMODCACHE"),
               GOPATH=go_env("GOPATH"), HOME=os.path.join(tmp, "h"), TMPDIR=os.path.join(tmp, "t"))
    os.mkdir(env["HOME"]); os.mkdir(env["TMPDIR"])
    if os.path.exists(src):
        shutil.rmtree(src)  # left by a run that was killed
    for cmd in (["git", "clone", "-q", "--shared", "--no-checkout", os.path.join(base, "mirror.git"), src],
                ["git", "-C", src, "checkout", "-q", "--detach", sha]):
        if subprocess.run(cmd).returncode:
            raise CannotRun("the checkout failed")

    def sh(cmd):
        p = subprocess.run(["nice"] + cmd, cwd=src, env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                           stderr=subprocess.STDOUT, text=True, errors="replace")
        return p.returncode, p.stdout

    listed = subprocess.run(["go", "list", "-e", "-f", "{{.ImportPath}}\t{{len .TestGoFiles}}\t{{len .XTestGoFiles}}", "./..."],
                            cwd=src, env=env, capture_output=True, text=True)
    pkgs, untested = [], 0
    for line in listed.stdout.splitlines():
        path, a, b = line.split("\t")
        if a == b == "0":
            untested += 1
        else:
            pkgs.append(path)
    if listed.returncode or not pkgs and not untested:
        raise CannotRun("go list found no packages\n" + listed.stderr)

    try:
        with open(times_file) as f:
            times = json.load(f)
    except (OSError, ValueError):
        times = {}
    # A package without a past time goes first: it may be the slow one.
    order = sorted(pkgs, key=lambda p: -times.get(p, float("inf")))

    checks = {}
    def gofmt():
        files = subprocess.run(["git", "ls-files", "-z", "*.go"], cwd=src, capture_output=True, text=True).stdout.split("\0")
        nested = [os.path.dirname(m) + "/" for m in subprocess.run(["git", "ls-files", "-z", "*go.mod"], cwd=src,
                  capture_output=True, text=True).stdout.split("\0") if os.path.dirname(m)]
        files = [f for f in files if f and not f.startswith(tuple(nested))]
        code, out = sh(["gofmt", "-l"] + files) if files else (0, "")
        checks["gofmt"] = out if code or out.strip() else ""
    def vet():
        code, out = sh(["go", "vet", "-p", procs, "./..."])
        checks["vet"] = (out or "go vet exited %d" % code) if code else ""

    def go_test(pkg, only=None):
        cmd = ["go", "test", "-race", "-json", "-count=1", "-p", procs]
        if only:
            cmd += ["-run", "^" + re.escape(only) + "$"]
        code, out = sh(cmd + [pkg])
        return Result(pkg, code, out)

    def in_shards(jobs):
        todo = queue.Queue()
        for j in jobs:
            todo.put(j)
        broken = []
        def work():
            while True:
                try:
                    job = todo.get_nowait()
                except queue.Empty:
                    return
                try:
                    job()
                except Exception as e:
                    broken.append(e)
        threads = [threading.Thread(target=work) for _ in range(shards)]
        for t in threads: t.start()
        for t in threads: t.join()
        if broken:
            raise broken[0]

    results = {}
    def test(pkg):
        results[pkg] = go_test(pkg)
        if results[pkg].code:
            say("  failed:", short(pkg), "(rerunning at the end)" if not results[pkg].build_failed else "(does not build)")
    say("testing %d packages in %d shards" % (len(pkgs), shards))
    in_shards([gofmt, vet] + [lambda p=p: test(p) for p in order])

    # What failed, each run alone. A build failure is not worth repeating.
    units = []
    for pkg in order:
        r = results[pkg]
        if r.code:
            for name in (r.failed or [None]):
                units.append({"pkg": pkg, "test": name, "first": r, "passes": 0, "runs": 0})
    def rerun(u):
        if u["first"].build_failed:
            return
        for _ in range(RERUNS):
            again = go_test(u["pkg"], u["test"])
            u["runs"] += 1
            # "No tests to run" also exits 0. Only a test that ran can pass.
            if again.code == 0 and (u["test"] is None or u["test"] in again.passed):
                u["passes"] += 1
    in_shards([lambda u=u: rerun(u) for u in units])
    # A crash ends the package before its other tests ran. If the test it stopped
    # in turns out flaky, the rest still has to pass once.
    for pkg in order:
        mine = [u for u in units if u["pkg"] == pkg]
        if mine and results[pkg].crashed and mine[0]["test"] and all(u["passes"] for u in mine):
            u = {"pkg": pkg, "test": None, "first": results[pkg], "passes": 0, "runs": 0}
            rerun(u)
            units.append(u)

    real = [u for u in units if not u["passes"]]
    flaky = [u for u in units if u["passes"]]
    bad = {u["pkg"] for u in real}
    shaky = {u["pkg"] for u in flaky} - bad
    failed_checks = [n for n in ("gofmt", "vet") if checks[n]]

    for n in failed_checks:
        say("\n=== %s\n%s" % (n, checks[n].rstrip()))
    for kind, group in (("REAL", real), ("FLAKY", flaky)):
        for u in group:
            title = short(u["pkg"]) + (" " + u["test"] if u["test"] else " (whole package)")
            how = "does not build" if u["first"].build_failed else "passed %d of %d reruns alone" % (u["passes"], u["runs"])
            say("\n=== %s %s: %s\n%s" % (kind, title, how, u["first"].block(u["test"]).rstrip()))

    for pkg, r in results.items():
        if not r.code:
            times[pkg] = r.elapsed
    with open(times_file + ".new", "w") as f:
        json.dump({p: t for p, t in times.items() if p in results}, f)
    os.replace(times_file + ".new", times_file)

    say("\n%s @ %s" % (branch, sha[:12]))
    say("gofmt %s, vet %s" % tuple("FAILED" if checks[n] else "ok" for n in ("gofmt", "vet")))
    say("packages: %d ok, %d failed, %d flaky, %d without tests" % (len(pkgs) - len(bad) - len(shaky), len(bad), len(shaky), untested))
    say("tests: %d passed, %d skipped" % (sum(len(r.passed) for r in results.values()), sum(r.skipped for r in results.values())))
    say("slowest: " + ", ".join("%s %.1fs" % (short(p), r.elapsed) for p, r in
                                sorted(results.items(), key=lambda x: -x[1].elapsed)[:5]))
    took = time.time() - start
    say("took %dm%02ds" % divmod(int(took), 60) + (", after waiting %ds" % waited if waited >= 1 else ""))
    if real or failed_checks:
        say("RESULT: failed"); return 1
    if flaky:
        say("RESULT: only flaky failures"); return 3
    say("RESULT: ok"); return 0

class Result:
    """One go test -json run of one package."""
    def __init__(self, pkg, code, out):
        self.pkg, self.code = pkg, code
        self.passed, self.failed, self.skipped, self.elapsed = set(), [], 0, 0.0
        self.lines = []  # (top-level test or None, text)
        started, ended = set(), set()
        self.build_failed = False
        for line in out.splitlines(keepends=True):
            try:
                e = json.loads(line)
                action = e["Action"]
            except (ValueError, KeyError, TypeError):
                self.lines.append((None, line)); continue
            name = e.get("Test")
            top = name.split("/")[0] if name else None
            if action in ("output", "build-output"):
                if not re.match(r"=== (RUN|PAUSE|CONT|NAME) ", e["Output"]):
                    self.lines.append((top, e["Output"]))
            elif action == "build-fail":
                self.build_failed = True
            elif name is None:
                if action in ("pass", "fail", "skip"):
                    self.elapsed = e.get("Elapsed", 0.0)
                    self.build_failed = self.build_failed or bool(e.get("FailedBuild"))
            elif name == top:
                if action == "run":
                    started.add(top)
                elif action in ("pass", "fail", "skip"):
                    ended.add(top)
                    if action == "pass": self.passed.add(top)
                    elif action == "skip": self.skipped += 1
                    else: self.failed.append(top)
        cut = started - ended
        text = "".join(t for _, t in self.lines)
        self.crashed = bool(cut) or bool(re.search(r"^(panic: |fatal error: )", text, re.M))

    def block(self, test):
        """Everything the test printed; for a crash, all the package did."""
        if test is None or self.crashed:
            return "".join(t for _, t in self.lines)
        return "".join(t for top, t in self.lines if top == test)

module = ""
def short(pkg):
    return pkg[len(module) + 1:] if module and pkg.startswith(module + "/") else pkg

try:
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(2))
    signal.signal(signal.SIGHUP, lambda *_: sys.exit(2))
    m = subprocess.run(["git", "--git-dir", os.path.join(base, "mirror.git"), "show", sha + ":go.mod"], capture_output=True, text=True)
    if m.returncode:
        raise CannotRun("the branch has no go.mod at its root")
    module = next((l.split()[1] for l in m.stdout.splitlines() if l.startswith("module ")), "")
    sys.exit(main())
except CannotRun as e:
    say("rootci: " + str(e)); sys.exit(2)
except (OSError, subprocess.SubprocessError) as e:
    say("rootci: could not run: %s" % e); sys.exit(2)
PY
)

# The runner goes over stdin; ssh joins its arguments into one shell line.
args=''
for a in "$remote" "$sha" "$branch" "$shards" "$procs" "$lock"; do args+=" $(printf %q "$a")"; done
rc=0
ssh -o BatchMode=yes -o ServerAliveInterval=30 "$host" "PATH=\$PATH:/usr/local/go/bin python3 -$args" <<<"$runner" || rc=$?
case $rc in
  0 | 1 | 3) exit "$rc" ;;
  *) echo "rootci: the run on $host did not finish (exit $rc)" >&2; exit 2 ;;
esac
