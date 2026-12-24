package git

import (
	"errors"
	"strings"

	"webtyp.com/command"
)

const (
	githubSSHPrefix   = "git@github.com:"
	githubHTTPSPrefix = "https://github.com/"
	gitSuffix         = ".git"
)

// ErrNoGitHubOrigin: the folder has no `origin` remote on github.com, so there is no owner/repo to name.
var ErrNoGitHubOrigin = errors.New("git: the origin remote is not a github.com repository")

// OriginRepo returns the "owner/repo" of the github.com repository the folder's `origin` remote points to, from
// either URL form (git@github.com:owner/repo.git or https://github.com/owner/repo).
// Example: repo, err := git.OriginRepo(".") // "acme/shop"
func OriginRepo(dir string) (string, error) {
	cmd := command.Exec("git", "config", "--get", "remote.origin.url")
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		return "", ErrNoGitHubOrigin
	}
	return RepoOfGitHubURL(string(out))
}

// RepoOfGitHubURL returns the "owner/repo" of a github.com remote URL (SSH or HTTPS form, with or without .git).
// Example: git.RepoOfGitHubURL("git@github.com:acme/shop.git") // "acme/shop", nil
func RepoOfGitHubURL(url string) (string, error) {
	url = strings.TrimSuffix(strings.TrimSpace(url), gitSuffix)
	for _, prefix := range []string{githubSSHPrefix, githubHTTPSPrefix} {
		if repo, ok := strings.CutPrefix(url, prefix); ok {
			if owner, name, ok := strings.Cut(repo, "/"); ok && owner != "" && name != "" && !strings.Contains(name, "/") {
				return repo, nil
			}
		}
	}
	return "", ErrNoGitHubOrigin
}
