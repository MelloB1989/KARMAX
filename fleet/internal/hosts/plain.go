package hosts

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"strings"
	"syscall"
)

// notThere says in plain words why a host could not be reached, "" for
// anything else that went wrong.
func notThere(err error) string {
	var dns *net.DNSError
	switch {
	case errors.As(err, &dns):
		return "no machine is found under the name " + said(dns.Name)
	case errors.Is(err, syscall.ECONNREFUSED):
		return "nothing answers at that address: the machine is on, but the service there does not run, or has another port"
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTDOWN):
		return "there is no way to that machine: it is off, or one of the two is not online"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded):
		return "it did not answer in time"
	}
	return ""
}

// away is a request to the host at base that got no answer.
type away struct {
	base string
	err  error
}

func (a *away) Unwrap() error { return a.err }

func (a *away) Error() string {
	if Program == "fleetctl" {
		return fmt.Sprintf("fleetd unreachable at %s: %v", a.base, a.err)
	}
	why := notThere(a.err)
	if why == "" {
		err := a.err
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		why = said(err.Error())
	}
	return fmt.Sprintf("%s does not answer: %s", strings.TrimPrefix(a.base, "http://"), why)
}
