package devpods

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// Kind answers a request for one kind of access on the person's machine; o is
// the entry as it was offered. An Answer with Refuse gives the model that
// reason. The text of an error is shown to the person alone, as an
// EventProblem, and must have no value in it.
type Kind func(ctx context.Context, o Offered) (Answer, error)

var builtIn = map[string]Kind{GitHub: GitHubToken, AWS: AWSKeys}

// GitHubToken is the token of the person's gh.
func GitHubToken(ctx context.Context, _ Offered) (Answer, error) {
	out, err := Run(ctx, "gh", "auth", "token")
	if err != nil {
		return Answer{}, err
	}
	token := strings.TrimSpace(string(out))
	if token == "" || strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return Answer{}, errors.New("gh gave no token: is it signed in (gh auth login)?")
	}
	return Answer{Values: map[string]string{"token": token}}, nil
}

// AWSKeys are short-lived keys of a profile of the person's aws.
func AWSKeys(ctx context.Context, o Offered) (Answer, error) {
	return awsProcess(ctx, "aws", "configure", "export-credentials", "--profile", o.Name, "--format", "process")
}

// AWSFrom is AWSKeys by another command, which prints what AWS's
// credential_process does. command gets the profile's name.
func AWSFrom(command func(profile string) []string) Kind {
	return func(ctx context.Context, o Offered) (Answer, error) {
		argv := command(o.Name)
		if len(argv) == 0 {
			return Answer{}, errors.New("no command is set for AWS")
		}
		return awsProcess(ctx, argv[0], argv[1:]...)
	}
}

func awsProcess(ctx context.Context, name string, args ...string) (Answer, error) {
	out, err := Run(ctx, name, args...)
	if err != nil {
		return Answer{}, err
	}
	var k struct {
		AccessKeyId, SecretAccessKey, SessionToken string
		Expiration                                 time.Time
	}
	if json.Unmarshal(out, &k) != nil || k.AccessKeyId == "" || k.SecretAccessKey == "" {
		return Answer{}, fmt.Errorf("%s gave no AWS keys", name) // never its output
	}
	if k.SessionToken == "" || k.Expiration.IsZero() {
		return Answer{}, errors.New("the keys of this profile do not expire, and such keys are never handed over")
	}
	if !k.Expiration.After(time.Now()) {
		return Answer{}, errors.New("the keys of this profile have expired: sign in again")
	}
	return Answer{Expires: &k.Expiration, Values: map[string]string{
		"access_key_id": k.AccessKeyId, "secret_access_key": k.SecretAccessKey, "session_token": k.SessionToken}}, nil
}

const (
	runWait = 30 * time.Second
	mostOut = 64 << 10
)

// Run runs a command for a Kind, without a shell and for 30 seconds at the
// most, and returns what it prints. An error never has any of that in it.
func Run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, runWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = time.Second // for what it started and left behind
	var out capped
	cmd.Stdout = &out
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		return nil, fmt.Errorf("%s did not answer in time", name)
	case errors.Is(err, exec.ErrNotFound):
		return nil, fmt.Errorf("%s is not installed", name)
	case errors.As(err, &exit):
		return nil, fmt.Errorf("%s failed (%s): try it in a terminal, you may have to sign in again", name, exit.ProcessState)
	case err != nil:
		return nil, fmt.Errorf("%s could not be run", name)
	}
	return out.b.Bytes(), nil
}

// capped keeps what a command prints, up to a size.
type capped struct{ b bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if c.b.Len()+len(p) > mostOut {
		return 0, errors.New("too much output")
	}
	return c.b.Write(p)
}
