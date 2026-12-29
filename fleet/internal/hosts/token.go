package hosts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// OperatorTokenEnv and OperatorTokenFile hold the operator's own token on the
// host: the only token that decides a project's gates.
const OperatorTokenEnv = "FLEET_OPERATOR_TOKEN"

func OperatorTokenFile() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".karmax", "fleet", "operator.token")
}

// OperatorToken is the operator's token from the environment, else from its
// file, which must be 0600; "" when there is neither. Set empty (a lead's
// desk) it is none: the file is not read.
func OperatorToken() (string, error) {
	if t, ok := os.LookupEnv(OperatorTokenEnv); ok {
		return strings.TrimSpace(t), nil
	}
	return ReadOperatorToken(OperatorTokenFile())
}

func ReadOperatorToken(file string) (string, error) {
	fi, err := os.Stat(file)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("operator token: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("operator token %s: not a regular file", file)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 && runtime.GOOS != "windows" { // there the mode says nothing of who may read it
		return "", fmt.Errorf("operator token %s is mode %04o: others may read it; chmod 600 it first", file, perm)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("operator token: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// envTokenFor: the environment has a token for the host of tailnet.
func envTokenFor(tailnet string) bool {
	return strings.TrimSpace(os.Getenv(OperatorTokenEnv)) != "" && strings.EqualFold(strings.TrimSpace(os.Getenv(OperatorTokenTailnetEnv)), tailnet)
}

// OperatorTokenTailnetEnv names the tailnet whose fleet FLEET_OPERATOR_TOKEN is for.
const OperatorTokenTailnetEnv = "FLEET_OPERATOR_TOKEN_TAILNET"

// TokenNote says why a token was not sent; each reason once.
var (
	TokenNote  = func(s string) { fmt.Fprintln(os.Stderr, "fleetctl: "+s) }
	TokenNoted sync.Map
)

func NoteToken(s string) {
	if _, said := TokenNoted.LoadOrStore(s, true); !said {
		TokenNote(s)
	}
}
