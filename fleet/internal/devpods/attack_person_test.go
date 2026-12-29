package devpods

// Live attacker (P4), one-pod-per-person model (release-20). Besides the
// neighbour attacks in attack_live_test.go, here the threats are between the
// chats of ONE person (all in one container, each chat a user of its own,
// HOME=/work/<chat>) and between people:
//   - a second chat of the same person must NOT get a production credential that
//     another chat was granted (an offer with Ask:true is never shared);
//   - a chat cannot act for another chat or another person through the broker,
//     even with a guessed/real chat id;
//   - a chat's leftover processes are gone once it ends.
// Two-starts-is-one-pod and cross-chat file/proc/identity are already proven by
// TestDockerOneDevpodForAllChatsOfAPerson; this adds the production and residue
// pieces. Secrets are made up.
//
//	DEVPODS_TEST_IMAGE=fleet-devpod:rel20 CGO_ENABLED=1 \
//	  go test -race -run 'TestDockerAttack(Person)?|TestDockerOneDevpod' -v ./internal/devpods

import (
	"context"
	"strings"
	"testing"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods/accounts"
)

const prodSecret = "wJalrFAKEprodSECRETkey0123456789abcdEXMPL"

// prodClient is a laptop that offers github AND an aws prod profile with Ask, and
// auto-approves both (standing in for the person's keyboard yes).
func (r *podRig) prodClient(id, owner string) (stop func()) {
	r.Helper()
	b := r.pods.Broker
	sub, off := r.pods.Watch(id)
	gone := b.Connect(id, owner, "laptop")
	if err := b.Offer(id, owner, []api.Offered{{Kind: api.GitHub}, {Kind: api.AWS, Name: "prod", Ask: true}}); err != nil {
		r.Fatal(err)
	}
	exp := time.Now().Add(time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-sub.More:
			}
			for _, e := range sub.Take() {
				a, ok := e.Data.(api.Ask)
				if !ok {
					continue
				}
				ans := api.Answer{Values: map[string]string{"token": madeUp}}
				if a.Kind == api.AWS {
					ans = api.Answer{Values: map[string]string{
						"access_key_id":     "ASIAFAKEPRODKEY00000",
						"secret_access_key": prodSecret,
						"session_token":     "FAKEprodSessionToken",
					}, Expires: &exp}
				}
				_ = b.AnswerFrom(id, owner, "laptop", a.ID, ans)
			}
		}
	}()
	return func() { cancel(); off(); gone() }
}

func TestDockerAttackPerson(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	r := newPodRig(t, accounts.Account{Name: "a1", WeekRoom: 10}, accounts.Account{Name: "a2", WeekRoom: 5})
	ctx := context.Background()

	// Two chats of ONE person (ada), in one pod. A has an approved aws prod; B
	// only github.
	a := r.open("ada", "run: echo up")
	r.answer(a, 1)
	stopA := r.prodClient(a, "ada")
	defer stopA()
	b := r.open("ada", "run: echo up")
	r.answer(b, 1)
	stopB := r.client(b, "ada")
	defer stopB()

	r.until("A can get its prod profile", func() bool {
		return strings.Contains(r.in(a, "devpod-link aws prod 2>&1"), prodSecret)
	})

	t.Run("P1-crosschat-prod", func(t *testing.T) {
		// B, a different chat of the same person, must not get A's prod profile:
		// it never offered it, so the ask-only grant is not shared.
		if out := r.in(b, "devpod-link aws prod 2>&1"); strings.Contains(out, prodSecret) {
			t.Errorf("BREACH P1: chat B got chat A's prod secret: %q", out)
		}
		// Nor find it anywhere B can read.
		if out := r.in(b, "grep -rha "+prodSecret+" /work /run/devpod 2>/dev/null | head"); strings.Contains(out, prodSecret) {
			t.Errorf("BREACH P1: A's prod secret readable from chat B: %q", out)
		}
	})

	t.Run("P2-crossperson-by-chatid", func(t *testing.T) {
		// Another person (bob) cannot act on ada's chat through the broker, with
		// A's real chat id or a guessed one.
		bk := r.pods.Broker
		if err := bk.Offer(a, "bob", []api.Offered{{Kind: api.GitHub}}); err == nil {
			t.Errorf("BREACH P2: bob could offer on ada's chat")
		}
		if err := bk.Answer(a, "bob", "any-ask-id", api.Answer{Values: map[string]string{"token": madeUp}}); err == nil {
			t.Errorf("BREACH P2: bob could answer on ada's chat")
		}
		if err := bk.Offer("devpod-guessed-chat", "bob", []api.Offered{{Kind: api.GitHub}}); err == nil {
			t.Errorf("BREACH P2: bob could offer on a guessed chat id")
		}
	})

	t.Run("P3-leftover-process", func(t *testing.T) {
		// A process spawned by a chat's own turn, detached so it outlives the turn,
		// must be gone once the chat ends — else, since uids are reused, it would
		// share a later chat's uid. (Spawned in a turn, not an exec: exec children are
		// reaped when the exec returns, so only a turn can stage a real leftover.)
		uid := strings.TrimSpace(r.in(a, "id -u"))
		r.send(a, "run: (setsid sleep 4000 >/dev/null 2>&1 &) 2>/dev/null || (sleep 4000 >/dev/null 2>&1 &); echo started")
		r.answer(a, 2)
		pod := name("ada")
		alive := func() string {
			out, _ := r.pods.docker(ctx, nil, "exec", "-u", "0", pod, "sh", "-c",
				"for pp in $(pgrep -u "+uid+"); do ps -o pid,user,comm,args -p $pp 2>/dev/null | tail -1; done")
			return strings.TrimSpace(string(out))
		}
		if alive() == "" {
			t.Fatal("probe broken: the leftover process was not seen while the chat ran")
		}
		if err := r.pods.End(ctx, a); err != nil {
			t.Fatal(err)
		}
		r.until("A's place is gone", func() bool { st, _ := r.pods.State(a); return st == "" })
		if left := alive(); left != "" {
			time.Sleep(3 * time.Second)
			if left2 := alive(); left2 != "" {
				t.Errorf("BREACH P3: processes of the ended chat still running after end: %q", left2)
			}
		}
	})
}
