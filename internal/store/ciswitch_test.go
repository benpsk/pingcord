package store

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

func TestCISwitchState(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	if _, err := s.CISwitch(ctx); !errors.Is(err, ErrNotFound) {
		t.Fatalf("empty state: err = %v, want ErrNotFound", err)
	}
	for _, want := range []CISwitch{
		{ResetMonth: "2026-12"},
		{Mode: "ubicloud", ResetMonth: "2027-01", RetryAt: time.Date(2027, 1, 2, 1, 0, 0, 0, time.UTC), Pending: true},
		{Mode: "github", ResetMonth: "2027-01"},
	} {
		if err := s.SaveCISwitch(ctx, want); err != nil {
			t.Fatal(err)
		}
		if got, err := s.CISwitch(ctx); err != nil || got != want {
			t.Fatalf("state = %+v, %v; want %+v", got, err, want)
		}
	}
	if err := s.SaveCISwitch(ctx, CISwitch{Mode: "moon"}); err == nil {
		t.Fatal("an unknown mode was saved")
	}
}

func TestCINotify(t *testing.T) {
	s, _ := newTestStore(t)
	ctx := context.Background()
	for _, id := range []string{"2", "1", "2"} {
		if err := s.AddCINotify(ctx, id, "9"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AddCINotify(ctx, "", "9"); err == nil {
		t.Fatal("an empty user was added")
	}
	if ids, err := s.ListCINotify(ctx); err != nil || len(ids) != 2 {
		t.Fatalf("ids = %v, %v", ids, err)
	}
	if err := s.RemoveCINotify(ctx, "2"); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveCINotify(ctx, "2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second remove: %v", err)
	}
	if ids, _ := s.ListCINotify(ctx); !slices.Equal(ids, []string{"1"}) {
		t.Fatalf("ids = %v", ids)
	}
}
