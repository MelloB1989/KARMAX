package devpods

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// oneMachine is docker with the devpods it runs, their marks and the logins they were given.
type oneMachine struct {
	mu    sync.Mutex
	runs  map[string]string // container → its owner
	marks map[string]string
	given map[string][]string
	away  bool
}

func (d *oneMachine) Run(_ context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	all := strings.Join(argv, " ")
	if d.away {
		return nil, errors.New("the machine does not answer")
	}
	on := ""
	for c := range d.runs {
		if slices.Contains(argv, c) {
			on = c
		}
	}
	switch {
	case strings.Contains(all, " run -d "):
		c := argv[slices.Index(argv, "--name")+1]
		for _, a := range argv {
			if o, ok := strings.CutPrefix(a, owner+"="); ok {
				d.runs[c] = o
			}
		}
	case strings.Contains(all, " rm -f "):
		delete(d.runs, on)
		delete(d.marks, on)
	case strings.Contains(all, " ps -a "):
		var out []string
		for _, o := range d.runs {
			out = append(out, `{"Labels":"`+label+`=1,`+owner+`=`+o+`","State":"running","Size":"1MB"}`)
		}
		return []byte(strings.Join(out, "\n")), nil
	case strings.Contains(all, "network inspect -f"):
		return []byte("devpods0 false"), nil
	case strings.Contains(all, " exec ") && on == "":
		return nil, errors.New("No such container")
	case strings.Contains(all, "login set"):
		b, _ := io.ReadAll(stdin)
		d.given[d.runs[on]] = append(d.given[d.runs[on]], string(b))
	case strings.Contains(all, "/run/devpod/account.part"):
		d.marks[on] = argv[len(argv)-1]
	case strings.Contains(all, "cat /run/devpod/account"):
		return []byte(d.marks[on]), nil
	case strings.Contains(all, insideScript):
		return []byte("10101 whole c-" + d.runs[on] + "\n"), nil
	}
	return nil, nil
}

func (d *oneMachine) Stream(ctx context.Context, _ []string, _ io.Reader, _ io.Writer) (target.Result, error) {
	<-ctx.Done()
	return target.Result{}, ctx.Err()
}

func (d *oneMachine) last(owner string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if g := d.given[owner]; len(g) > 0 {
		return g[len(g)-1]
	}
	return ""
}

type ownRig struct {
	*Manager
	t      *testing.T
	d      *oneMachine
	tokens map[string]string // login → token, "" for one that cannot be opened
	is     map[string]Own
	now    time.Time
}

func newOwnRig(t *testing.T, d *oneMachine, rooms ...accounts.Account) *ownRig {
	r := &ownRig{t: t, d: d, tokens: map[string]string{}, is: map[string]Own{}, now: time.Now()}
	r.Manager = &Manager{Config: Config{Exec: []string{"docker"}, Image: "i", Max: 9, PerAccount: 1, CPU: 1, CPUShare: 1, MemGB: 1, Processes: 64, DiskGB: 5}, Docker: d,
		Awake: func(context.Context) bool { return !d.away }, Rooms: func() []accounts.Account { return rooms },
		Login: func(a string) string {
			if who := OwnerOf(a); who != "" {
				return r.tokens[who]
			}
			return "login of " + a
		},
		Own:  func(login string) Own { return r.is[login] },
		Live: func(string) bool { return true }, Changed: func() {}, Broker: access.New(time.Now, nil), Log: t.Logf}
	return r
}

func newOneMachine() *oneMachine {
	return &oneMachine{runs: map[string]string{}, marks: map[string]string{}, given: map[string][]string{}}
}

// steps is a while of the manager's, with all that it begins done.
func (r *ownRig) steps() {
	r.t.Helper()
	for range 6 {
		r.now = r.now.Add(time.Minute)
		r.step(context.Background(), r.now)
		r.wg.Wait()
	}
}

func (r *ownRig) on(owner, account string) {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.pods[owner]
	if p == nil || p.account != account || p.state != devpods.Running {
		r.t.Fatalf("%s: %+v, want it to run on %q", owner, p, account)
	}
}

func TestAPersonsOwnTokenComesFirst(t *testing.T) {
	d := newOneMachine()
	r := newOwnRig(t, d, accounts.Account{Name: "a1", WeekRoom: 9})
	r.tokens["asha"], r.is["asha"] = "token 1", OwnYes
	for _, who := range []string{"bela", "carl", "Asha"} { // one account for one devpod: carl waits, and asha behind him does not
		r.Need("c-"+strings.ToLower(who), who, r.now)
		r.now = r.now.Add(time.Second)
		r.steps()
	}
	r.on("bela", "a1")
	r.on("asha", OwnAccount("Asha"))
	if place, _ := r.Place("c-carl"); place != 1 || d.last("asha") != "token 1" || d.last("bela") != "login of a1" || d.last("carl") != "" {
		t.Errorf("place %d, logins %v", place, d.given)
	}

	r.tokens["asha"] = "token 2" // replaced
	r.Renew("ASHA")
	r.steps()
	if r.on("asha", OwnAccount("asha")); d.last("asha") != "token 2" {
		t.Errorf("logins %v", d.given["asha"])
	}

	// Its limit is hit, and an account of the fleet's is free by now.
	if _, err := r.Destroy(context.Background(), "bela"); err != nil {
		t.Fatal(err)
	}
	if err := r.End(context.Background(), "c-carl"); err != nil {
		t.Fatal(err)
	}
	r.Limited("c-asha", r.now.Add(time.Hour))
	r.Need("c-asha", "asha", r.now)
	r.steps()
	r.on("asha", "a1")
	r.mu.Lock()
	r.limited[OwnAccount("asha")] = r.now // some time later it can be used again
	r.mu.Unlock()
	r.steps()
	r.on("asha", OwnAccount("asha"))
	r.Limited("c-asha", r.now.Add(time.Hour))
	r.Need("c-asha", "asha", r.now)
	r.steps()
	r.on("asha", "a1")

	// A fleetd that is started anew knows that a turn may still run on it.
	r = newOwnRig(t, d, accounts.Account{Name: "a1", WeekRoom: 9})
	r.is["asha"] = OwnUnknown
	r.steps()
	r.on("asha", "a1")
	if len(d.runs) != 1 {
		t.Fatalf("runs %v", d.runs)
	}
	r.is["asha"] = OwnNone
	r.steps()
	if len(d.runs) != 0 {
		t.Errorf("the token is gone, and what had it runs: %v", d.runs)
	}
}

func TestATokenThatIsNoMoreEndsItsDevpodAlone(t *testing.T) {
	d := newOneMachine()
	r := newOwnRig(t, d, accounts.Account{Name: "a1", WeekRoom: 9})
	r.tokens["asha"], r.is["asha"] = "token 1", OwnYes
	r.Need("c-asha", "asha", r.now)
	r.Need("c-bela", "bela", r.now)
	r.steps()
	r.on("asha", OwnAccount("asha"))

	d.away = true // the machine does not answer: it is ended when it does
	r.is["asha"] = OwnNone
	if _, err := r.EndOwn(context.Background(), "Asha"); err == nil {
		t.Error("ended on a machine that is away")
	}
	r.steps()
	d.away = false
	if len(d.runs) != 2 {
		t.Fatalf("runs %v", d.runs)
	}
	r.steps()
	r.on("bela", "a1")
	if len(d.runs) != 1 {
		t.Errorf("runs %v", d.runs)
	}
	if chats, err := r.EndOwn(context.Background(), "bela"); err != nil || chats != nil {
		t.Errorf("one without a token was ended: %v %v", chats, err)
	}

	// A new fleetd leaves those alone who never had a token.
	r = newOwnRig(t, d, accounts.Account{Name: "a1", WeekRoom: 9})
	r.steps()
	r.on("bela", "a1")
}

func TestATokenThatIsRefusedOrCannotBeOpened(t *testing.T) {
	d := newOneMachine()
	r := newOwnRig(t, d, accounts.Account{Name: "a1", WeekRoom: 9}, accounts.Account{Name: "a2", WeekRoom: 8})
	r.tokens["asha"], r.is["asha"], r.is["bela"] = "token 1", OwnYes, OwnYes
	var doubted []string
	r.Doubt = func(login string) { doubted = append(doubted, login) }
	r.Need("c-asha", "asha", r.now)
	r.Need("c-bela", "bela", r.now) // hers cannot be opened
	r.steps()
	r.on("asha", OwnAccount("asha"))
	r.on("bela", "a1")

	r.failed("c-asha")
	r.failed("c-bela")
	if !slices.Equal(doubted, []string{"asha"}) {
		t.Errorf("doubted %v", doubted)
	}
	r.is["asha"] = OwnNo
	r.steps()
	r.on("asha", "a2")
	r.is["asha"], r.tokens["asha"] = OwnYes, "token 2"
	r.Renew("asha")
	r.steps()
	if r.on("asha", OwnAccount("asha")); d.last("asha") != "token 2" {
		t.Errorf("logins %v", d.given)
	}
}
