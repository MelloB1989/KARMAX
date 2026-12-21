package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// operatorTokenEnv and operatorTokenFile hold the operator's own token on the
// host: the only token that decides a project's gates.
const operatorTokenEnv = "FLEET_OPERATOR_TOKEN"

func operatorTokenFile() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".karmax", "fleet", "operator.token")
}

// operatorToken is the operator's token from the environment, else from its
// file, which must be 0600; "" when there is neither. Set empty (a lead's
// desk) it is none: the file is not read.
func operatorToken() (string, error) {
	if t, ok := os.LookupEnv(operatorTokenEnv); ok {
		return strings.TrimSpace(t), nil
	}
	return readOperatorToken(operatorTokenFile())
}

func readOperatorToken(file string) (string, error) {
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
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("operator token %s is mode %04o: others may read it; chmod 600 it first", file, perm)
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("operator token: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// asOperator is c with the operator's token, when this machine holds it, for
// the calls that decide approvals; c itself otherwise.
func (c *client) asOperator() (*client, error) {
	t, err := operatorToken()
	if err != nil || t == "" {
		return c, err
	}
	o := *c
	o.token = t
	return &o, nil
}
