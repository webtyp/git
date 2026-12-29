package git

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"webtyp.com/command"
)

// floatingMajorAliasPattern matches ONLY a bare "vN" tag — the GitHub Actions
// convention consumers pin against via `uses: owner/repo@v1` — never a real
// release tag, malformed or not. It otherwise outranks every "v0.x.y" release
// under plain version:refname sort (1 > 0), even though the alias has no
// release of its own behind it. Deliberately narrow: GetLatestTag must still
// surface a malformed tag like "v1.0.abc" so callers such as GenerateNextTag
// can reject it loudly, instead of quietly treating the repo as untagged.
var floatingMajorAliasPattern = regexp.MustCompile(`^v[0-9]+$`)

// ErrDirtyWorkTree is returned by Pull when the working tree has uncommitted changes.
var ErrDirtyWorkTree = errors.New("cannot pull: working tree has uncommitted changes")

func isNonFastForwardError(output string) bool {
	return strings.Contains(output, "non-fast-forward") ||
		strings.Contains(output, "[rejected]")
}

// Git handler for Git operations
type Git struct {
	rootDir     string
	shouldWrite func() bool
	log         func(...any)
	authRetrier GitHubAuthenticator
}

// NewGit creates a new Git handler and verifies git is available
func NewGit() (*Git, error) {
	// Verify git installation
	if _, err := command.Run("git", "--version"); err != nil {
		return nil, fmt.Errorf("git is not installed or not in PATH: %w", err)
	}

	return &Git{
		rootDir:     "",
		shouldWrite: func() bool { return false },
		log:         func(...any) {}, // default no-op
	}, nil
}

// run executes a command in the handler's root directory
func (g *Git) run(name string, args ...string) (string, error) {
	if g.rootDir != "" && g.rootDir != "." {
		return command.RunInDir(g.rootDir, name, args...)
	}
	return command.Run(name, args...)
}

// runSilent executes a command silently in the handler's root directory
func (g *Git) runSilent(name string, args ...string) (string, error) {
	if g.rootDir != "" && g.rootDir != "." {
		return command.RunInDir(g.rootDir, name, args...)
	}
	return command.Run(name, args...)
}

// SetRootDir sets the root directory for git operations
func (g *Git) SetRootDir(path string) {
	g.rootDir = path
}

// SetShouldWrite sets a function that determines if Git write operations
// (like updating .gitignore) should be allowed.
func (g *Git) SetShouldWrite(f func() bool) {
	g.shouldWrite = f
}

func (g *Git) ObjectsToPublish(_ PublishContext) (PublishAction, string) {
	dirty, err := WorkTreeDirtyBeyond(g, publishAllowedDirtyFiles...)
	if err != nil || !dirty {
		return ActionNone, "" // error or clean: no objection
	}
	return ActionDepsOnly, ObjectionDirtyTree
}

// SetLog sets the logger function
func (g *Git) SetLog(fn func(...any)) {
	if fn != nil {
		g.log = fn
	}
}

// SetAuthRetrier injects an authenticator to use for auto-recovery on access errors
func (g *Git) SetAuthRetrier(a GitHubAuthenticator) {
	g.authRetrier = a
}

// CheckRemoteAccess verifies connectivity to the remote repository.
// If an auth error is detected and an authRetrier is configured, it triggers
// the Device Flow auth automatically and retries once.
func (g *Git) CheckRemoteAccess() error {
	_, err := g.runSilent("git", "ls-remote", "origin")
	if err == nil {
		return nil
	}

	isAuthErr := strings.Contains(err.Error(), "Authentication failed") ||
		strings.Contains(err.Error(), "Could not read from remote repository")

	if isAuthErr && g.authRetrier != nil {
		g.log("🔑 Access denied. Restarting authentication...")
		if authErr := g.authRetrier.EnsureGitHubAuth(); authErr != nil {
			return fmt.Errorf("❌ authentication failed: %w", authErr)
		}
		// Retry once after successful re-auth
		if _, retryErr := g.runSilent("git", "ls-remote", "origin"); retryErr != nil {
			return fmt.Errorf("❌ remote access denied after re-authentication: %w", retryErr)
		}
		return nil
	}

	if isAuthErr {
		return fmt.Errorf("❌ Authentication failed. Please check your git credentials or use 'git push' manually to authenticate")
	}
	if strings.Contains(err.Error(), "Could not resolve host") {
		return fmt.Errorf("❌ Network error. Please check your internet connection")
	}
	if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "does not exist") {
		return fmt.Errorf("❌ Remote 'origin' not found. Please add a remote using 'git remote add origin <url>'")
	}
	return fmt.Errorf("❌ checking remote access failed: %w", err)
}

// PushResult contains the results of a Git push operation
type PushResult struct {
	Summary string // Human-readable summary of operations performed
	Tag     string // The tag that was created and pushed
}

// Push executes the complete push workflow (add, commit, tag, push)
// Returns a PushResult and error if any.
func (g *Git) Push(message, tag string) (PushResult, error) {
	// Validate message
	if err := ValidateCommitMessage(message); err != nil {
		return PushResult{}, err
	}
	message = FormatCommitMessage(message)

	summary := []string{}

	// 0. Verify remote access before doing anything destructive
	if err := g.CheckRemoteAccess(); err != nil {
		return PushResult{}, err
	}

	// 1. Git add
	if err := g.Add(); err != nil {
		return PushResult{}, fmt.Errorf("git add failed: %w", err)
	}

	// 2. Determine tag (provided or generated)
	finalTag := tag
	if finalTag == "" {
		generatedTag, err := g.GenerateNextTag()
		if err != nil {
			return PushResult{}, fmt.Errorf("failed to generate tag: %w", err)
		}
		finalTag = generatedTag
	}

	// 3. Validate tag is greater than latest
	latestTag, err := g.GetLatestTag()
	if err == nil && latestTag != "" {
		if CompareVersions(finalTag, latestTag) <= 0 {
			return PushResult{}, fmt.Errorf("tag %s is not greater than latest tag %s", finalTag, latestTag)
		}
	}

	// 4. Commit (only if there are changes)
	committed, err := g.Commit(message)
	if err != nil {
		return PushResult{}, fmt.Errorf("git commit failed: %w", err)
	}

	// If no changes were committed, check if HEAD is already tagged or has unpushed tags.
	// When HEAD has no tag, fall through to create and push the new tag.
	if !committed {
		// Check for local tags not yet on remote (partial failure recovery)
		pendingTag, err := g.getUnpushedTag()
		if err == nil && pendingTag != "" {
			if err := g.pushTag(pendingTag); err != nil {
				return PushResult{}, fmt.Errorf("push workflow failed: %w", err)
			}
			return PushResult{Summary: fmt.Sprintf("✅ Tag: %s, ✅ Pushed ok", pendingTag), Tag: pendingTag}, nil
		}

		// Only skip tagging when HEAD already carries a tag.
		if _, tagErr := g.run("git", "describe", "--tags", "--exact-match", "HEAD"); tagErr == nil {
			if ahead, err := g.IsAheadOfRemote(); err == nil && ahead {
				pulled, err := g.PushWithoutTags()
				if err != nil {
					return PushResult{}, fmt.Errorf("push failed: %w", err)
				}
				summary := "✅ Pushed existing commits"
				if pulled {
					summary = "🔄 Pulled remote changes, " + summary
				}
				return PushResult{Summary: summary, Tag: ""}, nil
			}
			return PushResult{Summary: "No changes to commit", Tag: ""}, nil
		}
	}

	// 5. Create tag - if exists, keep incrementing until we find available one
	maxAttempts := 100 // Prevent infinite loop
	attempt := 0
	for attempt < maxAttempts {
		created, err := g.CreateTag(finalTag)
		if err == nil && created {
			// Success
			summary = append(summary, fmt.Sprintf("✅ Tag: %s", finalTag))
			break
		}

		// Tag exists, increment from current finalTag
		g.log("Tag", finalTag, "already exists, trying next")
		nextTag, err := g.IncrementTag(finalTag)
		if err != nil {
			return PushResult{}, fmt.Errorf("failed to increment tag: %w", err)
		}
		finalTag = nextTag
		attempt++
	}

	if attempt >= maxAttempts {
		return PushResult{}, fmt.Errorf("could not find available tag after %d attempts", maxAttempts)
	}

	// 5. Push commits and tag
	pulled, err := g.PushWithTags(finalTag)
	if err != nil {
		return PushResult{}, fmt.Errorf("push failed: %w", err)
	}

	if pulled {
		summary = append(summary, "🔄 Pulled remote changes")
	}
	summary = append(summary, "✅ Pushed ok")

	return PushResult{Summary: strings.Join(summary, ", "), Tag: finalTag}, nil
}

// Add adds all changes to staging
func (g *Git) Add() error {
	_, err := g.run("git", "add", ".")
	return err
}

// HasChanges checks if there are staged changes
func (g *Git) HasChanges() (bool, error) {
	// Check if HEAD exists
	_, err := g.runSilent("git", "rev-parse", "HEAD")
	if err != nil {
		// No HEAD (fresh repo). Check if there are any files staged for initial commit.
		out, err := g.runSilent("git", "status", "--porcelain")
		if err != nil {
			return false, err
		}
		if len(out) > 0 {
			return true, nil
		}
		return false, nil
	}

	// Use Silent to avoid spamming logs for checks
	// CRITICAL: We use --cached to only check what IS STAGED.
	// This prevents git commit from failing with "nothing to commit" when
	// there are unstaged changes.
	_, err = g.runSilent("git", "diff-index", "--quiet", "--cached", "HEAD", "--")

	if err != nil {
		// If command fails (exit code 1), it means there are changes
		return true, nil
	}

	return false, nil
}

// Commit creates a commit with the given message
// Returns true if a commit was created
func (g *Git) Commit(message string) (bool, error) {
	hasChanges, err := g.HasChanges()
	if err != nil {
		return false, err
	}

	if !hasChanges {
		return false, nil
	}

	_, err = g.run("git", "commit", "-m", message)
	if err != nil {
		return false, err
	}
	return true, nil
}

// CommitPaths adds specific paths and creates a commit.
// It returns true if a commit was created, false if no changes in those paths.
// This is safer than Add() + Commit() as it only touches specific files.
func (g *Git) CommitPaths(message string, paths ...string) (bool, error) {
	if len(paths) == 0 {
		return false, nil
	}

	// 1. Add only specific paths
	args := append([]string{"add"}, paths...)
	if _, err := g.run("git", args...); err != nil {
		return false, fmt.Errorf("git add paths failed: %w", err)
	}

	// 2. Commit (only if there are staged changes)
	return g.Commit(message)
}

// StatusPorcelain returns the output of git status --porcelain
func (g *Git) StatusPorcelain() (string, error) {
	out, err := g.runSilent("git", "status", "--porcelain")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// DiffShortStat returns the output of git diff HEAD --shortstat
func (g *Git) DiffShortStat() (string, error) {
	// git diff HEAD --shortstat shows changes vs HEAD (staged or unstaged)
	out, err := g.runSilent("git", "diff", "HEAD", "--shortstat")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

// GetLatestTag gets the latest release tag (vMAJOR.MINOR.PATCH).
func (g *Git) GetLatestTag() (string, error) {
	// Use version:refname sort to get the highest semver tag, not just
	// the closest reachable tag from HEAD (which git describe does).
	output, err := g.runSilent("git", "tag", "-l", "--sort=-version:refname")
	if err != nil || output == "" {
		return "", nil
	}

	// Skip a floating major-version alias — it sorts above every "v0.x.y" tag
	// but is not itself a release.
	for _, line := range strings.Split(output, "\n") {
		if !floatingMajorAliasPattern.MatchString(line) {
			return line, nil
		}
	}
	return "", nil
}

// CreateTag creates a new tag
func (g *Git) CreateTag(tag string) (bool, error) {
	exists, err := g.TagExists(tag)
	if err != nil {
		return false, err
	}

	if exists {
		return false, fmt.Errorf("tag %s already exists", tag)
	}

	_, err = g.run("git", "tag", tag)
	return true, err
}

// GenerateNextTag calculates the next semantic version
func (g *Git) GenerateNextTag() (string, error) {
	latestTag, err := g.GetLatestTag()
	if err != nil {
		return "", err
	}

	if latestTag == "" {
		return "v0.0.1", nil
	}

	parts := strings.Split(latestTag, ".")
	if len(parts) < 3 {
		return "", fmt.Errorf("invalid tag format: %s", latestTag)
	}

	lastNumStr := parts[len(parts)-1]
	lastNum, err := strconv.Atoi(lastNumStr)
	if err != nil {
		return "", fmt.Errorf("invalid tag number: %s", lastNumStr)
	}

	parts[len(parts)-1] = strconv.Itoa(lastNum + 1)
	newTag := strings.Join(parts, ".")

	return newTag, nil
}

// IncrementTag increments a specific tag (e.g., v0.0.12 -> v0.0.13)
func (g *Git) IncrementTag(tag string) (string, error) {
	if tag == "" {
		return "v0.0.1", nil
	}

	parts := strings.Split(tag, ".")
	if len(parts) < 3 {
		return "", fmt.Errorf("invalid tag format: %s", tag)
	}

	lastNumStr := parts[len(parts)-1]
	lastNum, err := strconv.Atoi(lastNumStr)
	if err != nil {
		return "", fmt.Errorf("invalid tag number: %s", lastNumStr)
	}

	parts[len(parts)-1] = strconv.Itoa(lastNum + 1)
	newTag := strings.Join(parts, ".")

	return newTag, nil
}

// getUnpushedTag returns the version tag of HEAD that is not on origin yet: a push that stopped halfway left it. An
// older local tag is not one: publishing it would leave HEAD behind and report a version nobody asked for.
// Returns ("", nil) when there is none.
func (g *Git) getUnpushedTag() (string, error) {
	atHead, err := g.runSilent("git", "tag", "--points-at", "HEAD", "--sort=-version:refname")
	if err != nil || atHead == "" {
		return "", nil
	}
	remote, _ := g.runSilent("git", "ls-remote", "--tags", "origin")
	pushed := make(map[string]bool)
	for _, field := range strings.Fields(remote) {
		pushed[strings.TrimPrefix(field, "refs/tags/")] = true
	}
	for _, tag := range strings.Fields(atHead) {
		if !pushed[tag] {
			return tag, nil
		}
	}
	return "", nil
}

// TagExists checks if a tag exists
func (g *Git) TagExists(tag string) (bool, error) {
	_, err := g.runSilent("git", "rev-parse", tag)
	if err != nil {
		return false, nil
	}
	return true, nil
}

// getCurrentBranch gets the current branch
func (g *Git) getCurrentBranch() (string, error) {
	output, err := g.runSilent("git", "symbolic-ref", "--short", "HEAD")
	if err != nil {
		return "", fmt.Errorf("failed to get current branch: %w", err)
	}
	return output, nil
}

// HasUpstream checks if the branch has upstream
func (g *Git) HasUpstream() (bool, error) {
	_, err := g.runSilent("git", "rev-parse", "--symbolic-full-name", "--abbrev-ref", "@{u}")
	if err != nil {
		return false, nil
	}
	return true, nil
}

// setUpstream configures upstream
func (g *Git) setUpstream(branch string) error {
	_, err := g.run("git", "push", "--set-upstream", "origin", branch)
	if err != nil {
		return fmt.Errorf("failed to set upstream: %w", err)
	}
	return nil
}

// Fetch fetches refs from remote without touching the working tree.
func (g *Git) Fetch() error {
	_, err := g.run("git", "fetch")
	return err
}

// Pull updates the working copy from upstream.
// Returns ErrDirtyWorkTree if the working tree has uncommitted changes.
func (g *Git) Pull() error {
	status, err := g.StatusPorcelain()
	if err != nil {
		return err
	}
	if status != "" {
		return ErrDirtyWorkTree
	}
	_, err = g.run("git", "pull")
	return err
}

// isRepoPresent reports whether rootDir itself already contains a .git entry.
// It must not use "git rev-parse --is-inside-work-tree": that walks up to
// parent directories, so an empty rootDir nested inside an unrelated repo
// would be misreported as already cloned.
func (g *Git) isRepoPresent() bool {
	dir := g.rootDir
	if dir == "" {
		dir = "."
	}
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

// Clone clones repoURL into the working copy. If the destination already
// contains a repository, it is NOT an error: it does nothing and returns
// alreadyPresent == true, so an unattended publisher can call Clone unconditionally at startup.
func (g *Git) Clone(repoURL string) (alreadyPresent bool, err error) {
	if g.isRepoPresent() {
		return true, nil
	}

	var cloneErr error
	if g.rootDir != "" && g.rootDir != "." {
		_, cloneErr = command.Run("git", "clone", repoURL, g.rootDir)
	} else {
		_, cloneErr = command.Run("git", "clone", repoURL, ".")
	}

	if cloneErr != nil {
		return false, fmt.Errorf("git clone failed: %w", cloneErr)
	}

	return false, nil
}

// pushTag pushes a specific tag
func (g *Git) pushTag(tag string) error {
	_, err := g.run("git", "push", "origin", tag)
	if err != nil {
		return fmt.Errorf("failed to push tag %s: %w", tag, err)
	}
	return nil
}

// autoPullRebase pulls changes from remote using rebase
func (g *Git) autoPullRebase() error {
	branch, err := g.getCurrentBranch()
	if err != nil {
		return err
	}
	_, err = g.run("git", "pull", "origin", branch, "--rebase")
	if err != nil {
		return fmt.Errorf("auto-rebase failed after non-fast-forward push rejection.\n"+
			"Please resolve conflicts manually, then retry gopush.\nError: %w", err)
	}
	return nil
}

// pushWithAutoRebase attempts to push and pulls/retries if it fails due to non-fast-forward
func (g *Git) pushWithAutoRebase(args ...string) (bool, error) {
	output, pushErr := g.run("git", append([]string{"push"}, args...)...)
	if pushErr == nil {
		return false, nil
	}

	if !isNonFastForwardError(output) && !isNonFastForwardError(pushErr.Error()) {
		return false, pushErr
	}

	// Auto-recover: pull --rebase then retry once
	if pullErr := g.autoPullRebase(); pullErr != nil {
		return false, pullErr
	}

	_, retryErr := g.run("git", append([]string{"push"}, args...)...)
	if retryErr != nil {
		return true, fmt.Errorf("push failed after auto-rebase: %w", retryErr)
	}
	return true, nil
}

// PushWithTags pushes commits and tag
func (g *Git) PushWithTags(tag string) (bool, error) {
	branch, err := g.getCurrentBranch()
	if err != nil {
		return false, err
	}

	hasUpstream, err := g.HasUpstream()
	if err != nil {
		return false, err
	}

	var pulled bool
	var pushErr error
	if !hasUpstream {
		pushErr = g.setUpstream(branch) // pushes the branch; the tag goes next
	} else {
		pulled, pushErr = g.pushWithAutoRebase()
	}
	sshURL := ""
	if pushErr != nil && isWorkflowScopeRejection(pushErr) {
		// C23: the commit changes .github/workflows and the HTTPS credential (gh's OAuth token) lacks the workflow
		// scope, which `gh auth login` never asks for. The person's SSH key has no such limit: same commit, same repo.
		sshURL, pushErr = g.pushBranchOverSSH(branch)
	}
	if pushErr != nil {
		return pulled, fmt.Errorf("git push failed: %w", pushErr)
	}

	if sshURL != "" {
		// pushed after the branch, never with it: GitHub starts no run for a tag pushed together with its workflow
		if _, err := g.run("git", "push", sshURL, tag); err != nil {
			return pulled, fmt.Errorf("failed to push tag %s: %w", tag, err)
		}
		return pulled, nil
	}
	if err := g.pushTag(tag); err != nil {
		return pulled, err
	}

	return pulled, nil
}

// workflowScopeRejection is how GitHub refuses an HTTPS push that changes .github/workflows with an OAuth token
// lacking the workflow scope.
const workflowScopeRejection = "without `workflow` scope"

func isWorkflowScopeRejection(err error) bool {
	return strings.Contains(err.Error(), workflowScopeRejection)
}

// pushBranchOverSSH pushes HEAD to branch of origin's github.com repository over SSH and returns that URL.
func (g *Git) pushBranchOverSSH(branch string) (string, error) {
	origin, err := g.runSilent("git", "config", "--get", "remote.origin.url")
	if err != nil {
		return "", err
	}
	repo, err := RepoOfGitHubURL(origin)
	if err != nil {
		return "", err
	}
	url := githubSSHPrefix + repo + gitSuffix
	g.log("origin refused a workflow change over HTTPS (the gh token has no workflow scope): pushing over SSH", url)
	if _, err := g.run("git", "push", url, "HEAD:refs/heads/"+branch); err != nil {
		return "", fmt.Errorf("push over SSH: %w", err)
	}
	_, _ = g.runSilent("git", "fetch", "origin", branch) // refresh origin/<branch>; the push already succeeded
	return url, nil
}

// GetConfigUserName gets the git user.name
func (g *Git) GetConfigUserName() (string, error) {
	name, err := g.runSilent("git", "config", "user.name")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(name), nil
}

// GetConfigUserEmail gets the git user.email
func (g *Git) GetConfigUserEmail() (string, error) {
	email, err := g.runSilent("git", "config", "user.email")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(email), nil
}

// IsAheadOfRemote checks if local branch is ahead of remote
func (g *Git) IsAheadOfRemote() (bool, error) {
	// Get current branch
	branch, err := g.runSilent("git", "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return false, err
	}

	// Check if ahead of origin
	out, err := g.runSilent("git", "rev-list", "--count", fmt.Sprintf("origin/%s..HEAD", branch))
	if err != nil {
		// If origin/<branch> doesn't exist, we're not ahead
		return false, nil
	}

	count := strings.TrimSpace(out)
	if count == "0" || count == "" {
		return false, nil
	}

	return true, nil
}

// HasPendingChanges returns true if there are uncommitted or unpushed changes.
// Used by CodeJob to ensure the file is visible to Jules before dispatching.
// It ignores changes to .env and .gitignore files.
func (g *Git) HasPendingChanges() (bool, error) {
	// Uncommitted changes (staged or unstaged)
	out, err := g.runSilent("git", "status", "--porcelain")
	if err != nil {
		return false, err
	}

	lines := strings.Split(strings.TrimSpace(out), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// Ignore .env and .gitignore changes
		if strings.HasSuffix(line, ".env") || strings.HasSuffix(line, ".gitignore") {
			continue
		}
		// Found a change that is not ignored
		return true, nil
	}

	// Unpushed commits
	return g.IsAheadOfRemote()
}

// PushWithoutTags pushes commits without pushing tags
func (g *Git) PushWithoutTags() (bool, error) {
	return g.pushWithAutoRebase()
}

// SetUserConfig sets git user name and email
func (g *Git) SetUserConfig(name, email string) error {
	if _, err := g.run("git", "config", "user.name", name); err != nil {
		return err
	}
	if _, err := g.run("git", "config", "user.email", email); err != nil {
		return err
	}
	return nil
}

// InitRepo initializes a new git repository
func (g *Git) InitRepo(dir string) error {
	if _, err := command.Run("git", "init", dir); err != nil {
		return err
	}

	if _, err := command.RunInDir(dir, "git", "branch", "-M", "main"); err != nil {
		// On fresh init with no commits, this might fail, but git init usually sets up a default branch.
		// Newer git versions use init.defaultBranch.
		// If it fails, it might mean there are no commits yet so HEAD doesn't point anywhere meaningful.
		// We can ignore or handle.
		// Actually "git branch -M main" works even with no commits in recent git.
		// Let's assume it works or is not critical if we are on a version that defaults to master.
		return err
	}
	return nil
}
