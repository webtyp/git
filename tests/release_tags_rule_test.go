package git_test

import (
	"errors"
	"strings"
	"testing"

	"webtyp.com/git"
)

// ruleRunner answers gh api like GitHub for one repository and records the ruleset body it is sent.
type ruleRunner struct {
	info, names, posted string
}

func (r *ruleRunner) Run(name string, args ...string) (string, error) { return r.RunSilent(name, args...) }
func (r *ruleRunner) RunSilent(name string, args ...string) (string, error) {
	if strings.HasSuffix(args[1], "/rulesets") {
		return r.names, nil
	}
	return r.info, nil
}
func (r *ruleRunner) RunWithStdin(input, name string, args ...string) (string, error) {
	r.posted = input
	return "{}", nil
}

// D42: every public repository carries the rule that only administrators create, move or delete version tags;
// gopush gives it back when it is missing, and a private repository of the free plan is reported, not failed on.
func TestEnsureReleaseTagsRule(t *testing.T) {
	org := &ruleRunner{info: "Organization public\n"}
	if created, err := (&git.GitHub{SecretRunner: org}).EnsureReleaseTagsRule("acme/shop"); err != nil || !created {
		t.Fatalf("got %v %v", created, err)
	}
	for _, want := range []string{`"name":"` + git.ReleaseTagsRule + `"`, `"target":"tag"`, `refs/tags/v*.*.*`, `"actor_type":"OrganizationAdmin"`, `"type":"creation"`, `"type":"update"`, `"type":"deletion"`} {
		if !strings.Contains(org.posted, want) {
			t.Errorf("ruleset lacks %s: %s", want, org.posted)
		}
	}
	user := &ruleRunner{info: "User public\n"}
	(&git.GitHub{SecretRunner: user}).EnsureReleaseTagsRule("someone/tool")
	if !strings.Contains(user.posted, `"actor_type":"RepositoryRole"`) {
		t.Errorf("a personal repository's bypass is its admin role: %s", user.posted)
	}
	has := &ruleRunner{info: "Organization public\n", names: "other\n" + git.ReleaseTagsRule + "\n"}
	if created, err := (&git.GitHub{SecretRunner: has}).EnsureReleaseTagsRule("acme/shop"); err != nil || created || has.posted != "" {
		t.Fatalf("a repository with the rule is left alone: %v %v %q", created, err, has.posted)
	}
	private := &ruleRunner{info: "Organization private\n"}
	if _, err := (&git.GitHub{SecretRunner: private}).EnsureReleaseTagsRule("acme/secret"); !errors.Is(err, git.ErrRuleNotEnforceable) || private.posted != "" {
		t.Fatalf("got %v, posted %q", err, private.posted)
	}
}
