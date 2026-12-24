package git

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// ReleaseTagsRule is the ruleset every webtyp repository carries (D42): only administrators create, move or delete
// version tags (refs/tags/v*.*.*). Each such tag is a release that servers install on their own (D40/D41), so
// anyone else with write access could otherwise publish one. Moving action tags such as v1 stay outside the pattern.
// The free plan has no organization rulesets, so the rule lives in each repository and is born with it (CreateRepo).
const ReleaseTagsRule = "release-tags-admin-only"

const (
	releaseTagsPattern = "refs/tags/v*.*.*"
	ownerOrganization  = "Organization"
	actorOrgAdmin      = "OrganizationAdmin"
	actorRepoRole      = "RepositoryRole"
	orgAdminActorID    = 1 // organization administrators
	repoAdminRoleID    = 5 // the repository admin role (a personal account's own repositories)
	visibilityPrivate  = "private"
)

// ErrRuleNotEnforceable: GitHub's free plan does not enforce rulesets on private repositories.
var ErrRuleNotEnforceable = errors.New("git: rulesets are not enforced on private repositories of the free plan")

// releaseTagsRuleset is the ruleset body for an owner of ownerType ("Organization" or "User").
func releaseTagsRuleset(ownerType string) ([]byte, error) {
	bypass := map[string]any{"actor_id": repoAdminRoleID, "actor_type": actorRepoRole, "bypass_mode": "always"}
	if ownerType == ownerOrganization {
		bypass = map[string]any{"actor_id": orgAdminActorID, "actor_type": actorOrgAdmin, "bypass_mode": "always"}
	}
	return json.Marshal(map[string]any{
		"name":          ReleaseTagsRule,
		"target":        "tag",
		"enforcement":   "active",
		"conditions":    map[string]any{"ref_name": map[string]any{"include": []string{releaseTagsPattern}, "exclude": []string{}}},
		"rules":         []map[string]string{{"type": "creation"}, {"type": "update"}, {"type": "deletion"}},
		"bypass_actors": []map[string]any{bypass},
	})
}

// EnsureReleaseTagsRule gives repo ("owner/name") the ReleaseTagsRule when it lacks it and reports whether it had to.
// gopush calls it on every publish, so a repository created outside gonew, or whose rule was removed, gets it back.
// A private repository answers ErrRuleNotEnforceable: there is nothing to enforce on the free plan.
// Example: created, err := gh.EnsureReleaseTagsRule("acme/shop")
func (gh *GitHub) EnsureReleaseTagsRule(repo string) (bool, error) {
	run := gh.getSecretRunner()
	info, err := run.RunSilent("gh", "api", "repos/"+repo, "--jq", `.owner.type + " " + .visibility`)
	if err != nil {
		return false, err
	}
	ownerType, visibility, _ := strings.Cut(strings.TrimSpace(info), " ")
	if visibility == visibilityPrivate {
		return false, ErrRuleNotEnforceable
	}
	names, err := run.RunSilent("gh", "api", "repos/"+repo+"/rulesets", "--jq", ".[].name")
	if err != nil {
		return false, err
	}
	for _, n := range strings.Split(names, "\n") {
		if strings.TrimSpace(n) == ReleaseTagsRule {
			return false, nil
		}
	}
	body, err := releaseTagsRuleset(ownerType)
	if err != nil {
		return false, err
	}
	if _, err := run.RunWithStdin(string(body), "gh", "api", "-X", "POST", "repos/"+repo+"/rulesets", "--input", "-"); err != nil {
		return false, fmt.Errorf("creating the %s ruleset on %s: %w", ReleaseTagsRule, repo, err)
	}
	return true, nil
}
