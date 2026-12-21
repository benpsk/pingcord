package discordcmd

import (
	"context"
	"strings"
)

// maxChoices is Discord's limit for autocomplete results.
const maxChoices = 25

// autocomplete suggests GitHub logins for the focused "github" option (org
// members for link/ignore, ignored users for unignore) and repository names
// for the "repo" option.
func (h *Handler) autocomplete(ctx context.Context, in *interaction) []choice {
	if !h.isAuthorized(in) {
		return nil
	}
	sub, opts := in.subcommand()
	var query, field string
	for _, o := range opts {
		if o.Focused {
			query, field = strings.ToLower(o.stringValue()), o.Name
		}
	}

	if field == "repo" {
		if sub == "unwatch" {
			id := optionValue(opts, "user")
			if id == "" {
				return nil
			}
			watches, err := h.store.ListWatches(ctx)
			if err != nil {
				h.log.WarnContext(ctx, "autocomplete: listing watches failed", "error", err)
				return nil
			}
			var repos []string
			orgWide := false
			seen := map[string]bool{}
			for _, w := range watches {
				if w.DiscordID != id {
					continue
				}
				if w.Repo == "" {
					orgWide = true
					for _, name := range w.ExcludedRepos {
						seen[strings.ToLower(name)] = true
					}
				} else {
					repos = append(repos, w.Repo)
					seen[strings.ToLower(w.Repo)] = true
				}
			}
			if orgWide {
				for _, name := range h.candidateRepos(ctx) {
					if !seen[strings.ToLower(name)] {
						repos = append(repos, name)
					}
				}
			}
			return h.repositoryChoices(query, repos, orgWide)
		}
		return h.repositoryChoices(query, h.candidateRepos(ctx), true)
	}
	logins, err := h.candidateLogins(ctx, sub)
	if err != nil {
		h.log.WarnContext(ctx, "autocomplete lookup failed", "subcommand", sub, "error", err)
		return nil
	}
	return rankChoices(logins, query)
}

// orgWideChoice is offered first for the repo option while the query could
// still mean it (empty, "*", or the start of "whole org" or "org").
var orgWideChoice = choice{Name: "* (whole org)", Value: orgWideRepo}

func matchesOrgWide(query string) bool {
	return query == "" || query == orgWideRepo ||
		strings.HasPrefix("whole org", query) || strings.HasPrefix("org", query)
}

// candidateRepos returns the org's repos from GitHub (most recently pushed
// first), then repos seen in webhooks that GitHub didn't list. Either source
// may fail; the other still gives suggestions.
func (h *Handler) candidateRepos(ctx context.Context) []string {
	fromGitHub, err := h.dir.OrgRepos(ctx)
	if err != nil {
		h.log.WarnContext(ctx, "autocomplete: listing org repos failed", "error", err)
	}
	seen, err := h.store.ListRepos(ctx)
	if err != nil {
		h.log.WarnContext(ctx, "autocomplete: listing seen repos failed", "error", err)
	}

	out := make([]string, 0, len(fromGitHub)+len(seen))
	have := make(map[string]bool, cap(out))
	// Two loops rather than append(fromGitHub, seen...): fromGitHub is the
	// directory's cached slice and must not be written to.
	for _, list := range [][]string{fromGitHub, seen} {
		for _, name := range list {
			if key := strings.ToLower(name); !have[key] {
				have[key] = true
				out = append(out, name)
			}
		}
	}
	return out
}

func (h *Handler) candidateLogins(ctx context.Context, sub string) ([]string, error) {
	if sub == "unignore" {
		ignored, err := h.store.ListIgnored(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]string, len(ignored))
		for i, ig := range ignored {
			out[i] = ig.GitHubLogin
		}
		return out, nil
	}
	members, err := h.dir.OrgMembers(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]string, len(members))
	for i, m := range members {
		out[i] = m.Login
	}
	return out, nil
}

// rankChoices returns prefix matches first, then substring matches, keeping
// the original order within each group, capped at maxChoices.
func rankChoices(logins []string, query string) []choice {
	var prefix, contains []choice
	for _, l := range logins {
		lower := strings.ToLower(l)
		switch {
		case strings.HasPrefix(lower, query):
			prefix = append(prefix, choice{Name: l, Value: l})
		case strings.Contains(lower, query):
			contains = append(contains, choice{Name: l, Value: l})
		}
	}
	all := append(prefix, contains...)
	if len(all) > maxChoices {
		all = all[:maxChoices]
	}
	return all
}

// Discord replaces the entire option when a choice is picked. Include
// earlier selections in the value and keep each choice within 100 characters.
func (h *Handler) repositoryChoices(query string, candidates []string, orgWide bool) []choice {
	i := strings.LastIndex(query, ",") + 1
	var prefix string
	selected := map[string]bool{}
	if i > 0 {

		repos, msg := h.watchRepos(query[:i-1])
		if msg != "" || repos[0] == "" {
			return nil
		}
		for _, repo := range repos {
			selected[strings.ToLower(repo)] = true
		}
		prefix = strings.Join(repos, ",") + ","
	}
	term := strings.TrimSpace(query[i:])

	var available []string
	for _, name := range candidates {
		if len(selected) < 25 && !selected[strings.ToLower(name)] {
			available = append(available, name)
		}
	}
	choices := rankChoices(available, term)
	var out []choice
	if orgWide && i == 0 && matchesOrgWide(term) {
		out = append(out, orgWideChoice)
	}
	var names []string
	for _, c := range choices {
		names = append(names, c.Value)
		c.Value = prefix + c.Value
		if len(c.Value) <= 100 {
			out = append(out, c)
		}
	}
	// Never label a truncated result set as all matches.
	if term != "" && len(names) > 1 && len(names) < maxChoices && len(selected)+len(names) <= 25 {
		value := prefix + strings.Join(names, ",")
		label := "All matching: " + strings.Join(names, ", ")
		if len(value) <= 100 && len(label) <= 100 {
			out = append(out, choice{Name: label, Value: value})
		}
	}
	return out[:min(len(out), maxChoices)]
}
