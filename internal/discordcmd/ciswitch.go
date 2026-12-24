package discordcmd

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/benpsk/pingcord/internal/ciswitch"
	"github.com/benpsk/pingcord/internal/store"
)

// maxCINotify keeps a CI switch message well inside Discord's length limit.
const maxCINotify = 20

// CISwitch moves CI between GitHub and Ubicloud.
type CISwitch interface {
	Switch(mode, by string) // in the background; posts the result to the channel
	Status(ctx context.Context) string
}

// ciCommand runs /admin ci <sub>.
func (h *Handler) ciCommand(ctx context.Context, in *interaction, admin, sub string, opts []option) string {
	if h.cfg.CI == nil {
		return "The CI switch is off. Set `CI_SWITCH=true` to use it; see the README."
	}
	switch sub {
	case "status":
		return h.cfg.CI.Status(ctx)
	case ciswitch.GitHub, ciswitch.Ubicloud:
		h.cfg.CI.Switch(sub, admin)
		return "Switching all repositories. I'll post in the channel when it's done."
	case "notify-list":
		return h.ciNotifyList(ctx)
	case "notify-add", "notify-remove":
		user := optionValue(opts, "user")
		if user == "" {
			return "Missing `user` option."
		}
		if sub == "notify-add" {
			return h.ciNotifyAdd(ctx, in, admin, user)
		}
		return h.ciNotifyRemove(ctx, admin, user)
	}
	return msgUnknown
}

func (h *Handler) ciNotifyList(ctx context.Context) string {
	ids, err := h.store.ListCINotify(ctx)
	if err != nil {
		return h.internal(ctx, "list ci notify", err)
	}
	if len(ids) == 0 {
		return "Nobody is chosen, so CI switches ping the admins. Use `/admin ci notify-add` to choose people."
	}
	return "**Pinged about CI switches**\n• <@" + strings.Join(ids, ">\n• <@") + ">"
}

func (h *Handler) ciNotifyAdd(ctx context.Context, in *interaction, admin, user string) string {
	if in.Data.Resolved.Users[user].Bot {
		return "That Discord account is a bot; choose a person instead."
	}
	ids, err := h.store.ListCINotify(ctx)
	if err != nil {
		return h.internal(ctx, "list ci notify", err)
	}
	if len(ids) >= maxCINotify {
		return fmt.Sprintf("At most %d people can be pinged about CI switches.", maxCINotify)
	}
	if err := h.store.AddCINotify(ctx, user, admin); err != nil {
		return h.internal(ctx, "add ci notify", err)
	}
	h.announce(fmt.Sprintf("🔔 <@%s> set pingcord to ping <@%s> about CI switches", admin, user))
	return fmt.Sprintf("<@%s> will be pinged about CI switches.", user)
}

func (h *Handler) ciNotifyRemove(ctx context.Context, admin, user string) string {
	err := h.store.RemoveCINotify(ctx, user)
	if errors.Is(err, store.ErrNotFound) {
		return fmt.Sprintf("<@%s> isn't on the list.", user)
	}
	if err != nil {
		return h.internal(ctx, "remove ci notify", err)
	}
	h.announce(fmt.Sprintf("🔕 <@%s> stopped pings to <@%s> about CI switches", admin, user))
	return fmt.Sprintf("<@%s> won't be pinged about CI switches.", user)
}
