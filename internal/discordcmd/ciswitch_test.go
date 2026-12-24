package discordcmd

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/benpsk/pingcord/internal/store"
)

func (f *fakeStore) AddCINotify(_ context.Context, id, _ string) error {
	if !slices.Contains(f.ciNotify, id) {
		f.ciNotify = append(f.ciNotify, id)
	}
	return f.err
}

func (f *fakeStore) RemoveCINotify(_ context.Context, id string) error {
	i := slices.Index(f.ciNotify, id)
	if i < 0 {
		return store.ErrNotFound
	}
	f.ciNotify = slices.Delete(f.ciNotify, i, i+1)
	return f.err
}

func (f *fakeStore) ListCINotify(context.Context) ([]string, error) { return f.ciNotify, f.err }

type fakeCI struct{ switched []string }

func (f *fakeCI) Switch(mode, by string)        { f.switched = append(f.switched, mode+" by "+by) }
func (f *fakeCI) Status(context.Context) string { return "all on GitHub" }

// ciCmd wraps /admin <sub> into the ci group, as Discord sends it.
func ciCmd(caller, sub string, opts ...string) string {
	return strings.Replace(command(typeApplicationCommand, caller, guildID, sub, opts...),
		`"options":[{`, `"options":[{"name":"ci","type":2,"options":[{`, 1) // closed below
}

func (hs *harness) ci(t *testing.T, caller, sub string, opts ...string) (int, response) {
	t.Helper()
	return hs.post(t, strings.Replace(ciCmd(caller, sub, opts...), "}],\n\t\t\"resolved\"", "}]}],\n\t\t\"resolved\"", 1))
}

func ciHarness(t *testing.T) (*harness, *fakeCI) {
	hs, ci := newHarness(t), &fakeCI{}
	hs.h.cfg.CI = ci
	return hs, ci
}

func TestCISwitchCommands(t *testing.T) {
	hs, ci := ciHarness(t)

	code, resp := hs.ci(t, adminID, "status")
	expectReply(t, code, resp, "all on GitHub")
	code, resp = hs.ci(t, adminID, "github")
	expectReply(t, code, resp, "Switching all repositories")
	hs.ci(t, adminID, "ubicloud")
	if want := []string{"github by " + adminID, "ubicloud by " + adminID}; !slices.Equal(ci.switched, want) {
		t.Fatalf("switched = %v, want %v", ci.switched, want)
	}
	code, resp = hs.ci(t, adminID, "nope")
	expectReply(t, code, resp, msgUnknown)

	code, resp = hs.ci(t, userID, "ubicloud")
	expectReply(t, code, resp, msgNotAdmin)
	if len(ci.switched) != 2 {
		t.Fatal("someone who isn't an admin switched CI")
	}
}

func TestCISwitchOff(t *testing.T) {
	hs := newHarness(t)
	code, resp := hs.ci(t, adminID, "github")
	expectReply(t, code, resp, "is off")
}

func TestCINotifyCommands(t *testing.T) {
	hs, _ := ciHarness(t)

	code, resp := hs.ci(t, adminID, "notify-list")
	expectReply(t, code, resp, "ping the admins")
	code, resp = hs.ci(t, adminID, "notify-add", "user", userID)
	expectReply(t, code, resp, "<@"+userID+"> will be pinged")
	code, resp = hs.ci(t, adminID, "notify-list")
	expectReply(t, code, resp, "<@"+userID+">")
	code, resp = hs.ci(t, adminID, "notify-remove", "user", userID)
	expectReply(t, code, resp, "won't be pinged")
	code, resp = hs.ci(t, adminID, "notify-remove", "user", userID)
	expectReply(t, code, resp, "isn't on the list")
	if len(hs.ann.sent) != 2 {
		t.Fatalf("audit lines = %d, want one per change", len(hs.ann.sent))
	}

	code, resp = hs.ci(t, adminID, "notify-add")
	expectReply(t, code, resp, "Missing `user`")
	code, resp = hs.ci(t, adminID, "notify-add", "user", "999999999999999999")
	expectReply(t, code, resp, "is a bot")
	for i := range maxCINotify {
		hs.store.ciNotify = append(hs.store.ciNotify, fmt.Sprint(i))
	}
	code, resp = hs.ci(t, adminID, "notify-add", "user", userID)
	expectReply(t, code, resp, "At most 20")

	hs.store.err = context.DeadlineExceeded
	code, resp = hs.ci(t, adminID, "notify-list")
	expectReply(t, code, resp, msgInternalErr)
}
