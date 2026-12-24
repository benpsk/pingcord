# pingcord

**Ping the right developer in Discord when GitHub needs them, and nobody else.**

pingcord is a small self-hosted server that receives your GitHub organization's
webhooks and posts to one private Discord channel. Each message @pings **only**
the people the event concerns: whoever was @mentioned, asked to review,
assigned, or whose PR just got reviewed or commented on.

The team lead can still watch everything, and everyone else is only pinged when
they're needed.

```
@carol — bob commented on your PR and mentioned you
@dave — bob mentioned you via @acme/backend
┌──────────────────────────────────────────────────┐
│ bob                                              │
│ [acme/api] PR #42: Add login flow                │
│ LGTM, but @carol can you double-check the token  │
│ refresh? cc @acme/backend                        │
│ pull_request_review · submitted                  │
└──────────────────────────────────────────────────┘
```

## Features

- **Pings only the people involved.** Role-based pings (review requested,
  assigned, review or comment on your PR or issue) plus @user and @team
  mentions anywhere: PRs, issues, comments, reviews, discussions, commit
  comments, releases.
- **CI results.** A failed GitHub Actions run pings whoever started it;
  watchers choose failures, successes or both.
- **No config for event types.** The events you tick in GitHub's webhook
  settings decide what's on.
- **Low noise.** Mentions inside code, quotes and PR-template comments are
  ignored. You're never pinged for your own actions (except your own failed
  CI run). Edits only ping
  newly added mentions, bots are skipped, and each GitHub event produces one
  Discord message.
- **Survives renames.** Links use GitHub's and Discord's permanent numeric IDs,
  so username changes on either side don't break anything.
- **Managed from Discord.** Admin-only `/admin link`, `/admin unlinked` and so
  on, with autocomplete from your org's member list. No redeploys.
- **Optional CI switch.** Moves CI to Ubicloud when GitHub's free Actions
  minutes run out, and back when the month starts. See [CI switch](#ci-switch).
- **Small and self-contained.** One static Go binary plus SQLite. Runs under
  systemd (or Docker) behind Caddy for automatic HTTPS, with auto-deploy from
  GitHub Actions.

## How it works

```
GitHub org webhook ── POST /github/webhook ──────┐
                                                 ▼
Discord /admin ──── POST /discord/interactions ─▶ Caddy (HTTPS) ─▶ pingcord ─▶ Discord channel webhook
                                                                    │
                                                                    ├─ SQLite: links, ignored users, cache
                                                                    └─ GitHub API: org/team members, username → ID
```

## Telegram

pingcord can deliver to Telegram instead of Discord. Set
`NOTIFICATION_PROVIDER=telegram`; the default remains `discord`. One running
instance delivers to one platform. Telegram sends each selected person a private
message and keeps the same GitHub recipient selection, team expansion, watchers,
ignores, and bot/self filters.
No GitHub Actions workflow is needed to send notifications.

### Set up the bot

1. Open [@BotFather](https://t.me/BotFather), send `/newbot`, and save the token
   as `TELEGRAM_BOT_TOKEN`. Every team member, including admins, must open a
   private conversation with the bot and press **Start** before it can DM them.
   No Telegram group is needed.
2. Before registering a Telegram webhook, send `/start` privately to your bot,
   then run:

   ```sh
   curl "https://api.telegram.org/bot${TELEGRAM_BOT_TOKEN}/getUpdates"
   ```

   Find your `message.from.id` and set `ADMIN_TELEGRAM_IDS` to your positive
   numeric user ID. For multiple admins use a comma-separated list. These are
   user IDs, not usernames. `getUpdates` cannot be used while a Telegram webhook
   is registered; after setup, `/whoami` privately shows each person's user ID.
3. Configure the server with your existing GitHub settings plus:

   ```dotenv
   NOTIFICATION_PROVIDER=telegram
   TELEGRAM_BOT_TOKEN=123456789:your-token
   TELEGRAM_WEBHOOK_SECRET=your-random-secret
   ADMIN_TELEGRAM_IDS=123456789
   DB_PATH=/var/lib/pingcord/pingcord-telegram.db
   ```

   Generate the webhook secret with `openssl rand -hex 32`. For Docker use
   `/data/pingcord-telegram.db`. Discord settings are unnecessary in Telegram
   mode. **Use a new database when switching platforms**: an existing Discord
   database is protected against being reused as Telegram identities. Link users
   and recreate watches in the new database; your Discord database is preserved.
4. Deploy the updated binary and Caddy configuration, then register Telegram's
   webhook (export the variables below in your local shell first):

   ```sh
   curl --fail-with-body -X POST \
     "https://api.telegram.org/bot${TELEGRAM_BOT_TOKEN}/setWebhook" \
     --data-urlencode "url=https://YOUR_DOMAIN/telegram/webhook" \
     --data-urlencode "secret_token=${TELEGRAM_WEBHOOK_SECRET}" \
     --data-urlencode 'allowed_updates=["message"]' \
     --data-urlencode 'max_connections=1'
   ```

   Check that Telegram returns `"ok": true`. The secret authenticates incoming
   Telegram updates. GitHub continues posting to `/github/webhook` with its
   existing GitHub webhook secret and event selections. If using a different
   reverse proxy, expose `/telegram/webhook` alongside `/github/webhook`.
5. Send `/whoami` privately to the bot to verify connectivity. Admins manage
   links and watches in a **private conversation with the bot**:

   ```text
   /admin link 234567890 alice-dev
   /admin unlinked
   /admin list
   /admin watch 234567890 *
   /admin watch 234567890 api,web both
   /admin unwatch 234567890 api,web
   /admin ignore alice-dev
   /admin ignored
   /admin unignore alice-dev
   /admin unlink 234567890
   ```

   `/admin link` takes a Telegram user ID followed by a GitHub login. A watch is
   all activity in one repository, or `*` for the whole org; an optional last
   word picks the CI outcomes (`failure`, the default, `success` or `both`). `/start` and `/help` show command syntax; `/whoami` shows user and chat
   IDs. Only `ADMIN_TELEGRAM_IDS` can run admin commands. Group admin commands
   are ignored to keep account management private.

Each GitHub event produces a separate private message for each selected linked
user. Each person sees their own notification reasons and the event context.
Users who are not involved receive no GitHub notification. Watchers receive
private messages for the activity they watch. Context from GitHub is escaped;
no group mention settings are involved. Users can still mute or block the bot.

Admin commands, help, and `/whoami` work only in private conversations with the
bot. Audit messages go silently to the configured admins' private chats, not to
all linked users. Unlike Discord, these text commands have no field autocomplete.
`TELEGRAM_CHAT_ID` is no longer used; remove it from existing configurations.
Existing Telegram user links and watches can be kept when upgrading from group
mode; only a switch from Discord requires a separate database.

If a recipient has not started the bot or has blocked it, Telegram rejects their
DM. pingcord continues attempting the other recipients, reports a failed GitHub
delivery, and logs the failed user ID. Ask that person to start or unblock the
bot, then use **Redeliver** in GitHub. Redelivery can duplicate messages for
people who already received them; outbound messages are not an exactly-once
queue. Check Telegram's `getWebhookInfo` for inbound command delivery errors.
Recent command update IDs and results are cached in memory; after a restart, a
retried update may repeat an audit message.

## Who gets pinged

| GitHub activity | Pinged |
|---|---|
| `@alice` in a PR/issue body, comment, review, discussion, commit comment or release notes | alice |
| `@acme/backend` team mention | every member of the team |
| Review requested from a user or team | the reviewer, or every member of the team |
| Assigned to a PR or issue | the assignee |
| Review submitted on your PR | the PR author (approved / changes requested / commented) |
| Comment on your PR, issue or discussion | its author |
| Inline review comment | only people @mentioned in it (the author is pinged once by the review itself) |
| Release published | people @mentioned in the release notes (once, and never for drafts) |
| A GitHub Actions run fails (or times out) | whoever started it: the person who pushed or opened the PR, and whoever re-ran it |
| Anything a **watcher** watches | the watcher (see [Watchers](#watchers)) |

Never pinged: the person who triggered the event (except for their own failed
CI run), bots (configurable; runs started by bots notify nobody), users an
admin has ignored, and anyone without a link (they show up in `/admin unlinked`).
To keep things bounded, at most 25 @users and 5 @teams are resolved per event,
and only teams in `GITHUB_ORG` count. Deliveries from other orgs are ignored.

## Setup

You need a Linux server, a domain pointing at it, admin rights in your GitHub
org, and "Manage Server" in your Discord server. It takes about 20 minutes.

### 1. Discord

1. **Channel webhook.** Create a private channel for the team, then go to
   *Edit Channel → Integrations → Webhooks → New Webhook → Copy Webhook URL*.
   This is `DISCORD_WEBHOOK_URL`.
2. **Application.** In the [Discord Developer Portal](https://discord.com/developers/applications),
   choose *New Application*. From *General Information*, copy the
   **Application ID** (`DISCORD_APP_ID`) and **Public Key** (`DISCORD_PUBLIC_KEY`).
3. **Bot token.** Go to *Bot → Reset Token* and copy it (`DISCORD_BOT_TOKEN`). It's
   only used to register the `/admin` commands.
4. **Invite the app.** Go to *OAuth2 → URL Generator*, choose scopes `bot` and
   `applications.commands` with no bot permissions, open the generated URL and
   add the app to your server.
5. **IDs.** Turn on *User Settings → Advanced → Developer Mode*. Right-click your
   server and choose *Copy Server ID* (`DISCORD_GUILD_ID`). Right-click yourself
   and choose *Copy User ID* (`ADMIN_DISCORD_IDS`).

### 2. GitHub

1. **Token.** Go to *Settings → Developer settings → Fine-grained tokens → Generate new token*:
   - **Resource owner:** your organization
   - **Organization permissions → Members:** Read-only
   - **Repository access:** All repositories. This adds the mandatory
     *Metadata: Read-only*, so `/admin watch` can suggest private repos too. It
     can't read code, issues or anything else. With *Public repositories*
     only, the suggestions include just the public ones.

   Nothing else.

   This is `GITHUB_TOKEN`. Fine-grained tokens expire, and pingcord logs a warning
   14 days before expiry.
2. **Secret.** Run `openssl rand -hex 32`. This is `GITHUB_WEBHOOK_SECRET`.

### 3. Server

Follow [`deploy/README.md`](deploy/README.md). In short: install Caddy on the
host, put the values above in `/etc/pingcord/pingcord.env`, install the
systemd unit, add the deploy secrets to the repo's `production` environment,
and push to `main`. GitHub Actions builds and deploys pingcord from then on.

Check it with `journalctl -u pingcord -f`. You should see
`registered /admin slash commands` and `github token ok`.

Prefer Docker? `cp .env.example .env && docker compose up -d` runs the same
thing on `127.0.0.1:8090`; point your reverse proxy at it with
[`deploy/pingcord.caddy`](deploy/pingcord.caddy).

### 4. Connect the endpoints

1. **Discord.** In the Developer Portal, go to *General Information → Interactions
   Endpoint URL* and enter `https://YOUR_DOMAIN/discord/interactions`, then save.
   Discord sends a signed test request, and saving only succeeds if pingcord answers it.
2. **GitHub.** In your org, go to *Settings → Webhooks → Add webhook*:
   - **Payload URL:** `https://YOUR_DOMAIN/github/webhook`
   - **Content type:** `application/json`
   - **Secret:** your `GITHUB_WEBHOOK_SECRET`
   - **Events:** *Let me select individual events*, then tick **Issues, Issue
     comments, Pull requests, Pull request reviews, Pull request review
     comments**. Optionally also tick *Discussions, Discussion comments, Commit
     comments, Releases*. Tick **Workflow runs** for CI results.

   GitHub sends a `ping` event, which should show a green ✓ under *Recent Deliveries*.

### 5. Link your team

In Discord:

```
/admin unlinked                                  ← who still needs a link
/admin link  user:@Alice  github:alice-dev       ← github autocompletes from your org
```

That's it. The next time someone requests Alice's review, she gets pinged.

## Admin commands

Only members with *Manage Server* can see `/admin`, and pingcord also checks every
request against `ADMIN_DISCORD_IDS`. Replies are only visible to you, and every
change is posted to the channel as an audit line that doesn't ping anyone.

| Command | |
|---|---|
| `/admin link user github` | Link a Discord user to a GitHub account (replaces any existing link on either side) |
| `/admin unlink user` | Remove a link |
| `/admin list [page]` | Links and watches |
| `/admin unlinked [page]` | Org members without a link, excluding ignored users |
| `/admin ignored [page]` | Ignored GitHub users |
| `/admin ignore github` | Never ping this GitHub user |
| `/admin unignore github` | Undo `ignore` |
| `/admin watch user repo [ci]` | Ping someone for all activity in a repo (`*` = the whole org), and for the CI outcomes in `ci` (see below) |
| `/admin unwatch user repo` | Stop selected watches (`*` = the org-wide one) |

### Watchers

Everyone who is linked is pinged when they're **involved**: @mentioned, asked
to review, assigned, or their PR, issue or discussion gets a review or comment
(see [Who gets pinged](#who-gets-pinged)). That needs no setup.

A team lead may want to hear about everything, involved or not.
Both `watch` and `unwatch` accept comma-separated names such as `api,web,mobile` (up to 25 repos and 1500 characters). On Telegram, omit spaces between names. Each batch applies together. If a selected watch is missing, nothing is removed. Use `*` alone for the org-wide watch.

In Discord, search for a shared name and choose **All matching** when the selection fits in autocomplete. Only the listed repos are affected. For `unwatch`, select the user first to see their existing watches.

For `list`, `unlinked`, and `ignored`, pages start at 1. To see the next page, use `/admin list page:2` on Discord or `/admin list 2` on Telegram.

`/admin watch` makes a linked user a **watcher**: pinged for **all activity**
in one repo (`api` or `org/api`; it autocompletes from the org's repos) or,
with repo `*`, in the whole org. `repo` is required so an org-wide watch is
never created by accident. With `*` active, typing `sbop` in `unwatch` searches the current repository list. **All matching** removes explicit watches for the selected repos and excludes them from `*`. New repos, including future matches, stay covered. Involvement notifications still apply.

Use `list` to see exclusions. Watching a repo again clears its exclusion and sets an explicit watch. Removing `*` clears its exclusions and keeps explicit watches.

| Mode | How | Pinged for |
|---|---|---|
| Involved only | `/admin link` (the default) | mentions, review requests, assignments, reviews and comments on their own PRs, issues and discussions |
| All activity | `/admin watch user repo` | the above, plus PRs opened / ready for review / merged / closed / reopened, every submitted review, comments, issues opened / closed / reopened, discussions, published releases, and CI runs (see below) |

A person can have one org-wide watch and any number of per-repo watches; each
event pings them once.

#### CI runs

With **Workflow runs** ticked in the GitHub webhook, a finished GitHub Actions
run pings:

- **Involved:** when the run fails, whoever started it (the person who pushed
  or opened the PR, and whoever re-ran it), even though it's their own action.
  A run that passes pings them nothing.
- **Watchers:** according to the watch's optional `ci` option. Its names
  follow the run's conclusion on GitHub:

| `ci` | Shown in Discord as | Pinged when a run… |
|---|---|---|
| `failure` (default) | Failures only | fails, times out or can't start |
| `success` | Successes only | passes |
| `both` | Both | passes or fails |

```
/admin watch user:@ben repo:* ci:both
/admin watch user:@qa repo:shagan ci:success
```

Cancelled and skipped runs ping nobody. If someone watches the org and a repo
with different `ci` choices, the repo's choice decides for that repo.
Watching again replaces the `ci` choice (leaving it out means failures only).
GitHub doesn't name the PR's author in a run, so a failed run on someone
else's PR pings whoever pushed to it. Draft PRs, pushes, edits, labels, inline review
comments and bot activity never notify watchers, and nobody is notified about
their own actions. Unlinking someone removes their watches.

Watches made before this change had a level (`new-prs`, `prs` or `all`). The
upgrade turns each one into an all-activity watch on the same repo.

## CI switch

Optional, and Discord only. For organizations that use GitHub's free Actions
minutes first and [Ubicloud](https://www.ubicloud.com/) once they run out.

Workflows choose their machine from a repository variable:

```yaml
runs-on: ${{ vars.CI_RUNNER || 'ubuntu-latest' }}
```

pingcord sets `CI_RUNNER` in every repository of the organization that isn't
archived to use Ubicloud, and deletes it to use GitHub:

| When | What happens |
|---|---|
| GitHub refuses a run because the minutes are used up | CI moves to Ubicloud and the refused run restarts there. Its author isn't pinged |
| A new month starts (the 1st at 01:00 UTC, or when pingcord next starts) | CI moves back to GitHub |
| GitHub refuses a run on the 1st or 2nd | As above, and GitHub is tried again the next day at 01:00 UTC |
| `/admin ci github` or `/admin ci ubicloud` | CI moves now. The monthly return to GitHub still happens |

A repository whose workflows don't read `CI_RUNNER` is not affected.

Each switch is posted to the channel. A repository that can't be changed is
named there and retried every hour.

| Command | |
|---|---|
| `/admin ci status` | Where each repository's CI runs, and the next automatic switch |
| `/admin ci github` · `/admin ci ubicloud` | Switch every repository now |
| `/admin ci notify-add user` · `notify-remove user` · `notify-list` | Who is pinged about switches. With nobody chosen, the admins are |

**Set it up:**

1. Edit `GITHUB_TOKEN` on GitHub and add two *Repository permissions*:
   *Actions: Read and write* (restart runs) and *Variables: Read and write*.
   The token's value stays the same. An org owner may need to approve it.
2. Set `CI_SWITCH=true` and restart pingcord.
3. Tick **Workflow runs** in the GitHub webhook.
4. Run `/admin ci status`, then `/admin ci github` or `/admin ci ubicloud` for
   where CI should run now. This also proves the token can make changes.

Renew the token before it expires: without it CI can't move back to GitHub.
The month in which pingcord first starts with `CI_SWITCH=true` counts as already
switched, so step 4 decides where CI runs until the next one.

GitHub doesn't let fine-grained tokens read why it refused a job, so pingcord
goes by what such a job looks like: on an `ubuntu-*` machine, failed within a
minute, without a runner or a single step. A billing problem looks the same.
So can a job that an environment's rules don't allow to deploy. Refused Windows
and macOS jobs are normal failures, because Ubicloud can't run them.

## Configuration

All configuration is environment variables. pingcord validates everything at
startup and lists every problem it finds.

| Variable | Required | Description |
|---|:-:|---|
| `GITHUB_WEBHOOK_SECRET` | ✓ | Shared secret for webhook signatures (≥ 16 chars) |
| `GITHUB_TOKEN` | ✓ | Fine-grained PAT with org *Members: Read-only*, all repositories (*Metadata: Read-only*) |
| `GITHUB_ORG` | ✓ | Organization login |
| `NOTIFICATION_PROVIDER` | | `discord` (default) or `telegram` |
| `TELEGRAM_BOT_TOKEN` | Telegram | BotFather bot token |
| `TELEGRAM_WEBHOOK_SECRET` | Telegram | 16–256 letters, digits, underscores or hyphens |
| `ADMIN_TELEGRAM_IDS` | Telegram | Comma-separated positive admin user IDs; receive silent audit DMs |
| `DISCORD_WEBHOOK_URL` | Discord | Channel webhook for notifications |
| `DISCORD_APP_ID` | Discord | Discord application ID |
| `DISCORD_PUBLIC_KEY` | Discord | Application public key (verifies slash-command requests) |
| `DISCORD_BOT_TOKEN` | Discord | Used only to register `/admin` |
| `DISCORD_GUILD_ID` | Discord | Your Discord server ID |
| `ADMIN_DISCORD_IDS` | Discord | Comma-separated Discord user IDs allowed to use `/admin` |
| `CI_SWITCH` | | `true` turns on the [CI switch](#ci-switch) (default `false`). `GITHUB_TOKEN` then also needs *Actions* and *Variables: Read and write* |
| `CI_SWITCH_RUNNER` | | Ubicloud's runner label (default `ubicloud-standard-2`) |
| `LISTEN_ADDR` | | Listen address, e.g. `127.0.0.1:8090` (overrides `PORT`; set by the systemd unit) |
| `PORT` | | Listen port on all interfaces (default `8080`) |
| `DB_PATH` | | SQLite path (default `/data/pingcord.db`; the systemd unit uses `/var/lib/pingcord/pingcord.db`) |
| `IGNORE_BOTS` | | Skip bot actors and bot recipients (default `true`) |
| `LOG_LEVEL` | | `debug`, `info` (default), `warn`, `error` |
| `GITHUB_API_URL` | | GitHub Enterprise Server: `https://HOST/api/v3` (https required) |

## Security

- **GitHub requests:** every webhook must carry a valid HMAC-SHA256 signature.
- **Discord requests:** every interaction must carry a valid Ed25519 signature
  with a timestamp within 5 minutes.
- **Who can be pinged:** `allowed_mentions` is always set, so a message can only
  ping the users it lists, never `@everyone` or roles. Text quoted from GitHub is
  defanged and can't ping anyone.
- **GitHub token:** read-only: org members plus repository names
  (*Metadata*), no code. With the optional CI switch it can also
  change Actions variables, and restart, cancel or delete runs. The webhook URL and
  tokens never appear in logs or errors.
- **Process isolation:** under systemd it runs as a throwaway unprivileged
  user that can only write its own state directory, listening on loopback
  only. The Docker image is distroless and non-root, with a read-only root
  filesystem and all capabilities dropped.
- **Deploy secrets:** SSH credentials live in a GitHub environment's
  encrypted secrets, and the deploy user can run exactly two root commands.

Found a vulnerability? Please open a private security advisory on GitHub rather
than a public issue.

## Troubleshooting

| Symptom | Check |
|---|---|
| Discord won't save the Interactions Endpoint URL | Is the domain reachable over HTTPS? Is `DISCORD_PUBLIC_KEY` correct? Check `journalctl -u caddy` |
| `/admin` doesn't appear | Logs should show `registered /admin slash commands`; the app must be invited with `applications.commands`; you need *Manage Server* |
| GitHub deliveries show 401 | `GITHUB_WEBHOOK_SECRET` doesn't match the webhook's secret |
| GitHub deliveries show 415 | Set the webhook's content type to `application/json` |
| GitHub deliveries show 502 | Discord rejected the message, or a requested review team couldn't be looked up; see the logs, fix it, then click *Redeliver* in GitHub |
| GitHub deliveries show 503 | Too many deliveries arriving at once; click *Redeliver* |
| `/admin watch` doesn't suggest private repos | Logs show `github repos visible` with a count. Give the token *Repository access: All repositories*, then restart pingcord |
| Someone isn't pinged | `/admin unlinked`; logs list `unlinked` logins for each event |
| `GITHUB_TOKEN cannot read org members` | The token's resource owner must be the org, with *Members: Read-only*; org owners may need to approve fine-grained tokens |

## Development

```sh
make test         # go test -race ./...
make cover-check  # coverage, fails under 80%
make lint         # golangci-lint
make build        # ./bin/pingcord
```

Requires Go 1.26+ (`go.mod` pins the patched toolchain). See [`PLAN.md`](PLAN.md) for the design.

## License

[MIT](LICENSE)
