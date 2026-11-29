package store

import (
	"context"
	"testing"
	"time"

	"openpak/ps5-trophy/internal/fakeachievements"
)

func testSet(id string) Set {
	return Set{NpCommunicationID: id, Name: "Test " + id, Groups: []Group{{ID: "default", Trophies: []Trophy{
		{ID: 0, Type: Platinum, Name: "Plat"}, {ID: 1, Type: Bronze, Name: "One"}}}, {ID: "001", Trophies: []Trophy{{ID: 2, Type: Gold, Name: "Two"}}}}}
}

// instance is one "process": a fresh store (sets reloaded from disk) over the same core.
func instance(t *testing.T, fake *fakeachievements.Fake) *Achievements {
	t.Helper()
	a, conn, err := DialAchievements("passthrough:///bufnet", fake.Key, nil, fake.Serve(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := a.AddSet(testSet("NPWR55555_00")); err != nil {
		t.Fatal(err)
	}
	if err := a.AddSet(testSet("NPWR66666_00")); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestEarnedTrophiesLiveInTheCoreAndSurviveRestart(t *testing.T) {
	ctx := context.Background()
	fake := fakeachievements.New("0123456789abcdef0123456789abcdef")
	a := instance(t, fake)
	// AddSet synced catalogues to the achievements core.
	if fake.Catalogues["np:NPWR55555_00"] != 3 || fake.Catalogues["np:NPWR66666_00"] != 3 {
		t.Fatalf("catalogues not synced: %+v", fake.Catalogues)
	}

	first := time.Unix(1_800_000_000, 0)
	if err := a.Unlock(ctx, "acct-1", "NPWR55555_00", 1, first); err != nil {
		t.Fatal(err)
	}
	if err := a.Unlock(ctx, "acct-1", "NPWR55555_00", 2, first.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	// A repeat does not move the first earn time.
	if err := a.Unlock(ctx, "acct-1", "NPWR55555_00", 1, first.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if a.Unlock(ctx, "acct-1", "NPWR00000_99", 1, first) != ErrNoSet || a.Unlock(ctx, "acct-1", "NPWR55555_00", 9, first) != ErrNoTrophy {
		t.Fatal("unknown set or trophy accepted")
	}

	b := instance(t, fake) // restart: nothing but the core remembers
	e, err := b.Earnings(ctx, "acct-1", "NPWR55555_00")
	if err != nil || len(e) != 2 || !e[1].At.Equal(first) || e[1].Progress != 100 || !e[2].At.Equal(first.Add(time.Hour)) {
		t.Fatalf("%+v %v", e, err)
	}
	// Title isolation: querying another title must NOT bleed NPWR55555_00 earnings.
	other, err := b.Earnings(ctx, "acct-1", "NPWR66666_00")
	if err != nil || len(other) != 0 {
		t.Fatalf("title bleed: %+v %v", other, err)
	}
	if p, err := b.Played(ctx, "acct-1"); err != nil || len(p) != 1 || p[0] != "NPWR55555_00" {
		t.Fatal(p, err)
	}
	if e2, err := b.Earnings(ctx, "acct-2", "NPWR55555_00"); err != nil || len(e2) != 0 {
		t.Fatal("another account sees trophies", e2, err)
	}
	if p2, err := b.Played(ctx, "acct-2"); err != nil || len(p2) != 0 {
		t.Fatal("another account sees played", p2, err)
	}
}

func TestCoreDownIsAnErrorOnReadAndWrite(t *testing.T) {
	ctx := context.Background()
	fake := fakeachievements.New("0123456789abcdef0123456789abcdef")
	a := instance(t, fake)
	fake.Down = true
	if err := a.Unlock(ctx, "acct-1", "NPWR55555_00", 1, time.Now()); err == nil {
		t.Fatal("unlock reported success while the core was down")
	}
	if _, err := a.Earnings(ctx, "acct-1", "NPWR55555_00"); err == nil {
		t.Fatal("Earnings succeeded while the core was down")
	}
	if _, err := a.Played(ctx, "acct-1"); err == nil {
		t.Fatal("Played succeeded while the core was down")
	}
}
