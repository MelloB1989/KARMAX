// Package accounts says which of the fleet's Claude accounts a new devpod
// gets, so that no single one carries them all (docs/DEVPODS.md).
package accounts

import (
	"cmp"
	"slices"
)

// PerAccount is how many devpods one account runs at most when nothing else is set.
const PerAccount = 2

// Account is one of the fleet's accounts as it is now.
type Account struct {
	Name     string
	WeekRoom float64 // what is left of its week, in percent a day (fleetapi.WeekRoom)

	// Any of these keeps it from a new devpod.
	Reserved, Limited, SignedOut, SetAside bool
}

func (a Account) usable() bool {
	return a.Name != "" && !a.Reserved && !a.Limited && !a.SignedOut && !a.SetAside
}

// Only is the accounts that are named, for a fleet that gives devpods accounts
// of their own; without names it is all of them.
func Only(all []Account, names []string) []Account {
	if len(names) == 0 {
		return all
	}
	var out []Account
	for _, a := range all {
		if slices.Contains(names, a.Name) {
			out = append(out, a)
		}
	}
	return out
}

// Pick is the account that a new devpod gets: of the usable ones with fewer than
// perAccount devpods the one with the most weekly room, and of equals the one
// with the fewest devpods. When none is free, account is "" and place is the
// chat's place in the queue, 1 for the next.
//
// open has the devpods of each account by its name, those that are only being
// made too, and under "" the chats that wait already. The caller holds its lock
// from before Pick until it has counted the new devpod, or two starts at one
// moment see the same room.
func Pick(accounts []Account, open map[string]int, perAccount int) (account string, place int) {
	if perAccount < 1 {
		perAccount = PerAccount
	}
	var best *Account
	for i := range accounts {
		a := &accounts[i]
		if !a.usable() || open[a.Name] >= perAccount {
			continue
		}
		if best == nil || cmp.Or(cmp.Compare(a.WeekRoom, best.WeekRoom),
			cmp.Compare(open[best.Name], open[a.Name]), cmp.Compare(best.Name, a.Name)) > 0 {
			best = a
		}
	}
	if best == nil {
		return "", open[""] + 1
	}
	return best.Name, 0
}
