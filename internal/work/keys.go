package work

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"time"
)

// PRRef is a pull request or issue, by repository ("owner/name") and number.
// The login that saw it is left out on purpose: every login's notice about
// one PR is the same work.
func PRRef(repo string, number int) Ref {
	return Ref{Kind: RefPR, Key: fmt.Sprintf("%s#%d", strings.ToLower(strings.TrimSpace(repo)), number)}
}

// BranchRef is a branch of the repository a command ran in. It reports false
// when the branch does not identify work: default, protected, detached, or
// when the default branch is not known.
func BranchRef(repo, branch, defaultBranch string, protected bool) (Ref, bool) {
	repo, branch = strings.ToLower(strings.TrimSpace(repo)), strings.TrimSpace(branch)
	defaultBranch = strings.TrimSpace(defaultBranch)
	if repo == "" || branch == "" || branch == "HEAD" || defaultBranch == "" || branch == defaultBranch || protected {
		return Ref{}, false
	}
	return Ref{Kind: RefBranch, Key: repo + "@" + branch}, true
}

// Keys of the boundary map. The first part names the level, so an account and
// a chat with one id stay apart.
func AccountKey(source, account string) string { return mapKey("account", source, account) }
func OwnerKey(host, owner string) string       { return mapKey("owner", host, owner) }

// DirKey is a directory; it also covers the directories below it.
func DirKey(directory string) string {
	d := strings.TrimRight(strings.TrimSpace(directory), "/")
	if d == "" {
		return ""
	}
	return "dir:" + d
}

// ChatKey is a conversation, by its bus.Conversation key.
func ChatKey(conversation string) string {
	if c := strings.TrimSpace(conversation); c != "" {
		return "chat:" + c
	}
	return ""
}

func mapKey(level, a, b string) string {
	a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if b == "" {
		return ""
	}
	return level + ":" + a + ":" + b
}

// RemoteOwner is the map key of a git remote's repository owner, "" when the
// remote is not one.
func RemoteOwner(remote string) string {
	host, repo := splitRemote(remote)
	owner, _, ok := strings.Cut(repo, "/")
	if !ok {
		return ""
	}
	return OwnerKey(host, owner)
}

// RemoteRepo is a git remote's "owner/name", "" when it is not one.
func RemoteRepo(remote string) string {
	_, repo := splitRemote(remote)
	if strings.Count(repo, "/") == 0 {
		return ""
	}
	return repo
}

var reRemote = regexp.MustCompile(`^(?:[a-z+]+://)?(?:[^@/]+@)?([^:/]+)(?::\d+/|[:/])/*(.+?)(?:\.git)?/*$`)

func splitRemote(remote string) (host, repo string) {
	m := reRemote.FindStringSubmatch(strings.TrimSpace(remote))
	if m == nil {
		return "", ""
	}
	return strings.ToLower(m[1]), strings.ToLower(m[2])
}

// SelfBoundary holds the faults of KARMAX itself, and SelfAccount is where
// they arrive. The account always leads there: it cannot be mapped, and only a
// checker's events may name it (Options.Checker).
const SelfBoundary = "self"

var SelfAccount = AccountKey("karmax", "self")

// maxName bounds the names other systems give: sessions, chats, accounts.
const maxName = 190

const maxDir = 1000

// short is a name that fits. A longer one keeps its start and is told apart
// by a hash, so the same name is always the same short one.
func short(s string) string {
	if s = strings.TrimSpace(s); len(s) <= maxName {
		return s
	}
	return strings.ToValidUTF8(s[:150], "") + "~" + hashOf(s)
}

const islandPrefix = "island-"

// IsIsland reports whether a boundary stands for "unknown".
func IsIsland(boundary string) bool { return strings.HasPrefix(boundary, islandPrefix) }

func islandOf(key string) string { return islandPrefix + hashOf(key)[:16] }

// hashOf is short enough to be part of a state key and an index.
func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:16])
}

var reBoundary = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)

// checkBoundary refuses a name that cannot be a state key's first segment, or
// that means something else there.
func checkBoundary(b string) error {
	if !reBoundary.MatchString(b) || b == mapBoundary {
		return fmt.Errorf("%w: boundary %q: use up to 63 of a-z, 0-9, - and _, not %q", ErrInvalid, b, mapBoundary)
	}
	return nil
}

// mapBoundary holds the map's rows, which belong to no company.
const mapBoundary = "shared"

func itemKey(boundary, id string) string { return boundary + "/item/" + id }
func noteKey(boundary, id string) string { return boundary + "/note/" + id }
func refKey(boundary, kind, hash string) string {
	return boundary + "/ref/" + kind + "/" + hash
}
func sessionKey(boundary, id string) string { return boundary + "/session/" + hashOf(id) }
func mapRowKey(hash string) string          { return mapBoundary + "/map/" + hash }

var reRefKind = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

func cleanRef(r Ref) (Ref, error) {
	r.Kind, r.Key = strings.TrimSpace(r.Kind), strings.TrimSpace(r.Key)
	if r.Kind == RefPR {
		r.Key = strings.ToLower(r.Key)
	}
	if !reRefKind.MatchString(r.Kind) || r.Key == "" || len(r.Key) > 1024 {
		return r, fmt.Errorf("%w: ref %s:%s", ErrInvalid, r.Kind, r.Key)
	}
	return r, nil
}

const crockford = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"

// newID is prefix plus a ULID: 48 bits of milliseconds, then 80 random bits,
// so ids sort by creation time.
func newID(prefix string, at time.Time) string {
	var b [16]byte
	ms := uint64(at.UnixMilli())
	for i := 0; i < 6; i++ {
		b[i] = byte(ms >> (40 - 8*i))
	}
	_, _ = rand.Read(b[6:])
	var out [26]byte
	// 128 bits in 26 digits of 5 bits, the first holding only 3.
	acc, bits, o := uint64(0), 2, 0
	for _, c := range b {
		acc = acc<<8 | uint64(c)
		bits += 8
		for bits >= 5 {
			bits -= 5
			out[o] = crockford[acc>>bits&31]
			o++
		}
	}
	return prefix + string(out[:])
}

// clip makes s one line of at most n characters.
func clip(s string, n int) string {
	return clipText(strings.Join(strings.Fields(s), " "), n)
}

func clipText(s string, n int) string {
	s = strings.ToValidUTF8(strings.TrimSpace(s), "")
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}
