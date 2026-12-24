package git_test

import (
	"errors"
	"os/exec"
	"testing"

	"webtyp.com/git"
)

func TestRepoOfGitHubURL(t *testing.T) {
	for url, want := range map[string]string{
		"git@github.com:acme/shop.git\n":   "acme/shop",
		"https://github.com/acme/shop":     "acme/shop",
		"https://github.com/acme/shop.git": "acme/shop",
	} {
		got, err := git.RepoOfGitHubURL(url)
		if err != nil || got != want {
			t.Errorf("RepoOfGitHubURL(%q) = %q, %v; want %q", url, got, err, want)
		}
	}
	for _, url := range []string{"", "https://gitlab.com/acme/shop", "https://github.com/acme", "https://github.com/acme/shop/extra"} {
		if _, err := git.RepoOfGitHubURL(url); !errors.Is(err, git.ErrNoGitHubOrigin) {
			t.Errorf("RepoOfGitHubURL(%q) err = %v, want ErrNoGitHubOrigin", url, err)
		}
	}
}

func TestOriginRepo_ReadsTheOriginRemote(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"remote", "add", "origin", "git@github.com:acme/shop.git"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	if got, err := git.OriginRepo(dir); err != nil || got != "acme/shop" {
		t.Fatalf("OriginRepo = %q, %v; want acme/shop", got, err)
	}
	if _, err := git.OriginRepo(t.TempDir()); !errors.Is(err, git.ErrNoGitHubOrigin) {
		t.Fatalf("a folder without origin: err = %v, want ErrNoGitHubOrigin", err)
	}
}
