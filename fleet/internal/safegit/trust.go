package safegit

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Trust is what the operator trusted of a repo's config: each file's sha256,
// and its keys (file: key=value, the value hashed where it may hold a secret).
type Trust struct {
	Files map[string]string `json:"files"` // path under the common git dir → sha256
	Keys  []string          `json:"keys"`
}

// Snapshot is dir's repo (its common git dir) and its config as Trust records
// it; an error when the config has a key trust does not cover.
func Snapshot(dir string) (string, Trust, error) {
	_, common, err := locate(dir)
	if err != nil {
		return "", Trust{}, err
	}
	t, _, hard, err := snapshot(common, configFiles(common))
	if err == nil && hard != "" {
		err = &UnsafeRepoError{Repo: common, Reason: hard + ", which trust does not cover"}
	}
	return common, t, err
}

// snapshot reads files: their Trust, the first key that trust may let pass
// (soft) and the first it never does (hard), each as "<file> sets <key>".
func snapshot(common string, files []string) (t Trust, soft, hard string, err error) {
	t.Files, t.Keys = map[string]string{}, []string{}
	for _, f := range files {
		data, rerr := os.ReadFile(f)
		if rerr != nil {
			continue
		}
		rel, _ := filepath.Rel(common, f)
		sum := sha256.Sum256(data)
		t.Files[rel] = hex.EncodeToString(sum[:])
		kvs, cerr := configEntries(f)
		if cerr != nil {
			return t, "", "", fmt.Errorf("%s: unreadable config", rel)
		}
		for _, kv := range kvs {
			k := maskKey(kv[0])
			t.Keys = append(t.Keys, rel+": "+k+"="+mask(kv[0], kv[1]))
			switch classify(kv[0], kv[1]) {
			case hardKey:
				if hard == "" {
					hard = rel + " sets " + k
				}
			case softKey:
				if soft == "" {
					soft = rel + " sets " + k
				}
			}
		}
	}
	return t, soft, hard, nil
}

const (
	safeKey = iota
	softKey // refused unless the operator trusted the config
	hardKey // refused, trusted or not
)

// lfs is git-lfs's own filter, the one filter trust lets pass.
var lfs = map[string]string{
	"filter.lfs.clean": "git-lfs clean -- %f", "filter.lfs.smudge": "git-lfs smudge -- %f",
	"filter.lfs.process": "git-lfs filter-process",
}

// classify is how the gate treats a config key with its value.
func classify(key, value string) int {
	key = strings.ToLower(key)
	sec, rest, ok := strings.Cut(key, ".")
	if !ok {
		return safeKey
	}
	sub, name := "", rest
	if i := strings.LastIndexByte(rest, '.'); i >= 0 {
		sub, name = rest[:i], rest[i+1:]
	}
	in := func(names ...string) bool { return slices.Contains(names, name) }
	switch {
	case sec == "include" || sec == "includeif" || sec == "gpg" || sec == "alias":
		return hardKey
	case sec == "core" && in("fsmonitor", "hookspath", "sshcommand", "pager", "editor", "askpass"):
		return hardKey
	case sec == "sequence" && name == "editor":
		return hardKey
	case sub != "" && (name == "driver" || name == "textconv" || sec == "diff" && name == "command"):
		return hardKey
	case sec == "filter" && sub != "" && in("clean", "smudge", "process"):
		if want, ok := lfs[key]; ok && value == want {
			return softKey
		}
		return hardKey
	case sec == "credential" || sec == "uploadpack" || sec == "receive":
		return softKey
	case sec == "core" && in("gitproxy", "worktree", "alternaterefscommand"):
		return softKey
	case sec == "diff" && sub == "" && name == "external":
		return softKey
	case sec == "url" && sub != "" && in("insteadof", "pushinsteadof"):
		return softKey
	case sec == "http" && strings.Contains(name, "proxy"):
		return softKey
	case sec == "remote" && sub != "" && in("uploadpack", "receivepack", "proxy"):
		return softKey
	}
	return safeKey
}

// Dangerous is whether a config key, whatever its value, names a program git
// may run or sends git somewhere else.
func Dangerous(key string) bool { return classify(key, "") != safeKey }

// mask is a value fit to keep and show: hashed where it may hold a secret
// (a URL, a credential, a header).
func mask(key, value string) string {
	k := strings.ToLower(key)
	sec, _, _ := strings.Cut(k, ".")
	if sec == "url" || sec == "credential" || sec == "http" || strings.HasSuffix(k, "url") || strings.Contains(k, "header") {
		sum := sha256.Sum256([]byte(value))
		return "sha256:" + hex.EncodeToString(sum[:6])
	}
	return value
}

// maskKey is a key fit to show: the URL in a url, credential or http
// subsection hashed, as it may hold a token.
func maskKey(key string) string {
	sec, rest, ok := strings.Cut(key, ".")
	i := strings.LastIndexByte(rest, '.')
	if !ok || i < 0 || !slices.Contains([]string{"url", "credential", "http"}, strings.ToLower(sec)) {
		return key
	}
	sum := sha256.Sum256([]byte(rest[:i]))
	return sec + ".<sha256:" + hex.EncodeToString(sum[:6]) + ">" + rest[i:]
}

// diffKeys is what changed from old to cur, as -key and +key, ten at most.
func diffKeys(old, cur []string) string {
	var d []string
	for _, k := range old {
		if !slices.Contains(cur, k) {
			d = append(d, "-"+k)
		}
	}
	for _, k := range cur {
		if !slices.Contains(old, k) {
			d = append(d, "+"+k)
		}
	}
	if len(d) == 0 {
		return "(no key changed; the files did)"
	}
	if len(d) > 10 {
		d = append(d[:10], fmt.Sprintf("… %d more", len(d)-10))
	}
	return strings.Join(d, ", ")
}

// repoName is the name a repo goes by under the code root: its work tree's.
func repoName(common string) string {
	if filepath.Base(common) == ".git" {
		return filepath.Base(filepath.Dir(common))
	}
	return strings.TrimSuffix(filepath.Base(common), ".git")
}
