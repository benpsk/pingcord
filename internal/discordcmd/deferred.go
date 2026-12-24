package discordcmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/benpsk/pingcord/internal/discord"
)

const (
	slowTimeout = 30 * time.Second // for the command itself
	editTimeout = 10 * time.Second // for sending its reply
	editRetry   = time.Second
)

// isSlow reports whether a command may miss Discord's 3s deadline: the CI
// status asks GitHub about every repository.
func (h *Handler) isSlow(in *interaction) bool {
	sub, _ := in.subcommand()
	return sub == ciGroup+" status" && h.cfg.CI != nil && h.isAuthorized(in)
}

// deferredReply shows "thinking…" to the caller only.
func deferredReply() any {
	return struct {
		Type int            `json:"type"`
		Data map[string]int `json:"data"`
	}{responseDeferred, map[string]int{"flags": flagEphemeral}}
}

// replyLater runs the command in the background and fills in its reply.
func (h *Handler) replyLater(in *interaction) {
	h.background.Go(func() {
		ctx, cancel := context.WithTimeout(context.Background(), slowTimeout)
		defer cancel()
		content := h.command(ctx, in)

		editCtx, cancelEdit := context.WithTimeout(context.Background(), editTimeout)
		defer cancelEdit()
		if err := h.editReply(editCtx, in.Token, content); err != nil {
			h.log.Error("could not send a command's reply", "error", err)
		}
	})
}

// editReply replaces "thinking…". Discord answers 404 until it has processed
// the deferred response, so that is tried once more. Errors never include the
// URL, which embeds the interaction token.
func (h *Handler) editReply(ctx context.Context, token, content string) error {
	body, err := json.Marshal(discord.Message{Content: content, AllowedMentions: discord.AllowedMentions{Parse: []string{}}})
	if err != nil {
		return fmt.Errorf("encode reply: %w", err)
	}
	endpoint := h.cfg.APIBaseURL + "/webhooks/" + url.PathEscape(h.cfg.AppID) + "/" + url.PathEscape(token) + "/messages/@original"
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPatch, endpoint, bytes.NewReader(body))
		if err != nil {
			return errors.New("invalid Discord API URL")
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "DiscordBot (https://github.com/benpsk/pingcord, 1)")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			var ue *url.Error
			if errors.As(err, &ue) {
				err = ue.Err
			}
			return fmt.Errorf("edit reply: %w", err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode <= 299 {
			return nil
		}
		if resp.StatusCode != http.StatusNotFound || attempt > 0 {
			return fmt.Errorf("edit reply: discord returned %d", resp.StatusCode)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(editRetry):
		}
	}
}
