# git
<img src="docs/img/badges.svg">

Git and GitHub handlers for WebTyp projects. Extracted from `webtyp/devflow` so
consumers (e.g. `webtyp/sitepub`) don't drag the whole devflow dependency tree.

## Features

- **Git handler** (`NewGit`): add/commit/tag/push, clone/pull/fetch, tags, `.gitignore` entries. `PushWithTags` pushes the branch, then the tag; when GitHub refuses a change to `.github/workflows` over HTTPS because the `gh` token lacks the `workflow` scope (which `gh auth login` never asks for), it pushes the same branch and then the tag over SSH (`git@github.com:<owner/repo>.git`) with the person's key.
- **GitHub client** (`NewGitHub`): repos, releases, gh CLI integration.
- **GitHub auth**: OAuth Device Flow (`NewGitHubOAuth`), PAT recovery (`NewGitHubPATAuth`), `EnsureGHSession`. A `gh` session that works is always used as it is and never replaced; these only restore one when `gh` has none. Whoever needs the token asks `gh auth token`.
- **Which repository**: `OriginRepo(dir)` gives the `owner/repo` of the folder's `origin` on github.com (`RepoOfGitHubURL` parses either URL form); `ErrNoGitHubOrigin` when there is none.
- **Keyring** (`NewKeyring`): secure token storage via the system keyring.
- **Secrets** (`GitHubSecrets`): repository secrets via gh CLI.
- **TestCache** (`NewTestCache`): git-based test cache used by `gotest`.
- **Helpers**: `CompareVersions`, commit message builders, `WorkTreeDirtyBeyond`, publish objector types (`PublishContext`, `PublishAction`).

## Usage

```go
import "webtyp.com/git"

g, err := git.NewGit()
if err != nil {
    log.Fatal(err)
}
```

## Installing tools

Use `goinstall` to (re)build the WebTyp CLI tools from `webtyp/devflow`.

## License

MIT