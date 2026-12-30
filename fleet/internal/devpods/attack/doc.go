// Package attack is the devpods attacker (P4, docs/DEVPODS.md, PLAN.md). It
// tries to reach a made-up secret inside a victim devpod from every vantage a
// non-owner has, and asserts it cannot. Each attempt pairs with a control that
// makes the same attempt succeed once its guard is gone, so a passing attempt
// is a guard at work, not a probe that can never fire.
//
// The whole suite is gated behind DEVPODS_ATTACK=1 and needs real docker; with
// the switch off every attempt skips, so the package compiles and `go test`
// stays green before the pod and broker code is joined. See PLAN.md for the
// full catalogue of attempts and what each is expected to find today.
package attack
