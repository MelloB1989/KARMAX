package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestPairCodeIsSingleUse(t *testing.T) {
	s := newTestStore(t)
	code, _, err := s.CreatePairCode("test phone", 10*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	d, token, err := s.RedeemPairCode(strings.ToLower(code[:4])+"-"+code[4:], "", "ios")
	if err != nil {
		t.Fatalf("first redeem: %v", err)
	}
	if d.Name != "test phone" || !strings.HasPrefix(token, DeviceTokenPrefix) {
		t.Fatalf("device %+v token %q", d, token)
	}
	if _, _, err := s.RedeemPairCode(code, "", "ios"); !errors.Is(err, ErrPairCodeInvalid) {
		t.Fatalf("second redeem of one code: err = %v, want ErrPairCodeInvalid", err)
	}
	if got, ok, err := s.DeviceByToken(token); err != nil || !ok || got.ID != d.ID {
		t.Fatalf("DeviceByToken: %+v %v %v", got, ok, err)
	}
}

func TestPairCodeExpires(t *testing.T) {
	s := newTestStore(t)
	code, _, err := s.CreatePairCode("", time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if _, _, err := s.RedeemPairCode(code, "", "ios"); !errors.Is(err, ErrPairCodeInvalid) {
		t.Fatalf("expired code: err = %v, want ErrPairCodeInvalid", err)
	}
	if _, _, err := s.RedeemPairCode("NOSUCHCODE", "", "ios"); !errors.Is(err, ErrPairCodeInvalid) {
		t.Fatalf("unknown code: err = %v", err)
	}
}

func TestTokensAreStoredHashed(t *testing.T) {
	s := newTestStore(t)
	code, _, _ := s.CreatePairCode("", time.Minute)
	_, token, err := s.RedeemPairCode(code, "p", "ios")
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.queryRow(`SELECT COUNT(*) FROM devices WHERE token_hash = ? OR token_hash = ?`, token, code).Scan(&n); err != nil {
		t.Fatal(err)
	}
	var m int
	_ = s.queryRow(`SELECT COUNT(*) FROM device_pair_codes WHERE code_hash = ?`, code).Scan(&m)
	if n != 0 || m != 0 {
		t.Fatal("a token or code is stored in the clear")
	}
}

func TestRevokedDeviceIsRefusedAndLosesItsPushTokens(t *testing.T) {
	s := newTestStore(t)
	code, _, _ := s.CreatePairCode("", time.Minute)
	d, token, err := s.RedeemPairCode(code, "p", "ios")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterDevicePushToken("ExponentPushToken[x]", "ios", d.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.RevokeDevice(d.ID[:8]); err != nil || !ok {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	if _, ok, _ := s.DeviceByToken(token); ok {
		t.Fatal("a revoked device's token still resolves")
	}
	if toks, _ := s.ListAllPushTokens(); len(toks) != 0 {
		t.Fatalf("revoked device's push tokens kept: %+v", toks)
	}
}

func TestDeadPushTokenIsSkippedUntilReRegistered(t *testing.T) {
	s := newTestStore(t)
	_ = s.RegisterPushToken("tok", "ios")
	if err := s.MarkPushTokenDead("tok"); err != nil {
		t.Fatal(err)
	}
	if toks, _ := s.ListPushTokens(); len(toks) != 0 {
		t.Fatal("a dead token is still listed as live")
	}
	_ = s.RegisterPushToken("tok", "ios")
	if toks, _ := s.ListPushTokens(); len(toks) != 1 {
		t.Fatal("re-registering did not revive the token")
	}
}

func TestLocationsStoreCapAndReturnLatest(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, ok, err := s.LatestLocation(ctx); err != nil || ok {
		t.Fatalf("empty store: ok=%v err=%v", ok, err)
	}

	base := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	// Out of order on purpose: latest is by when the fix was taken.
	for _, i := range []int{3, 0, 4, 1, 2} {
		l := Location{Lat: 10 + float64(i), Lon: 20, AccuracyM: 30, At: base.Add(time.Duration(i) * time.Minute), Device: "phone"}
		if err := s.SaveLocation(ctx, l); err != nil {
			t.Fatal(err)
		}
	}
	// A resent point is stored once.
	_ = s.SaveLocation(ctx, Location{Lat: 14, Lon: 20, At: base.Add(4 * time.Minute), Device: "phone"})

	got, ok, err := s.LatestLocation(ctx)
	if err != nil || !ok || got.Lat != 14 || !got.At.Equal(base.Add(4*time.Minute)) || got.Device != "phone" {
		t.Fatalf("latest = %+v ok=%v err=%v", got, ok, err)
	}
	if n, _ := s.CountLocations(ctx); n != 5 {
		t.Fatalf("count = %d, want 5 (dedupe)", n)
	}

	// Cap at three: the two oldest go.
	if _, err := s.PruneLocations(ctx, base.Add(-time.Hour), 3); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountLocations(ctx); n != 3 {
		t.Fatalf("after cap count = %d, want 3", n)
	}

	// Retention older than everything: only the latest survives.
	if _, err := s.PruneLocations(ctx, base.Add(time.Hour), 0); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.CountLocations(ctx); n != 1 {
		t.Fatalf("after retention count = %d, want 1", n)
	}
	if got, ok, _ := s.LatestLocation(ctx); !ok || got.Lat != 14 {
		t.Fatalf("latest lost to pruning: %+v", got)
	}
}

func TestStaleDeviceActionsExpireAndPendingDrainsOldestFirst(t *testing.T) {
	s := newTestStore(t)
	now := time.Now()
	for i, id := range []string{"a1", "a2", "a3"} {
		if err := s.CreateDeviceAction(StoredDeviceAction{ID: id, AgentID: "x", Kind: "reminder", Payload: "{}"}); err != nil {
			t.Fatal(err)
		}
		at := now.Add(time.Duration(i-3) * time.Hour)
		if id == "a1" {
			at = now.Add(-30 * 24 * time.Hour) // weeks old
		}
		if _, err := s.exec(`UPDATE device_actions SET created_at = ? WHERE id = ?`, at, id); err != nil {
			t.Fatal(err)
		}
	}
	n, err := s.ExpireDeviceActions(time.Now().Add(-24 * time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("expired %d (%v), want 1", n, err)
	}
	pending, err := s.PendingDeviceActions(1)
	if err != nil || len(pending) != 1 || pending[0].ID != "a2" {
		t.Fatalf("pending = %+v, %v; want just a2 (oldest live, capped at 1)", pending, err)
	}
	all, _ := s.ListDeviceActions("expired", 10)
	if len(all) != 1 || all[0].ID != "a1" {
		t.Fatalf("expired list = %+v", all)
	}
}
