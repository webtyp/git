package git

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	gitmod "webtyp.com/git"
)

// C23: GitHub refuses an HTTPS push that changes .github/workflows when the credential (gh's OAuth token) lacks the
// workflow scope. gopush then pushes the same branch and, after it, the tag over SSH, which has no such limit.
func TestPushWithTags_WorkflowChangeRefusedOverHTTPSGoesOverSSH(t *testing.T) {
	base := t.TempDir()
	httpsBare, sshBare, work := filepath.Join(base, "https.git"), filepath.Join(base, "ssh.git"), filepath.Join(base, "work")
	git := func(dir string, args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	for _, d := range []string{httpsBare, sshBare} {
		if out, err := exec.Command("git", "init", "-q", "--bare", "-b", "main", d).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	if out, err := exec.Command("git", "init", "-q", "-b", "main", work).CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	git(work, "config", "user.email", "t@example.com")
	git(work, "config", "user.name", "t")
	git(work, "config", "url."+httpsBare+".insteadOf", "https://github.com/acme/shop.git")
	git(work, "config", "url."+sshBare+".insteadOf", "git@github.com:acme/shop.git")
	git(work, "remote", "add", "origin", "https://github.com/acme/shop.git")
	os.WriteFile(filepath.Join(work, "a.txt"), []byte("a"), 0o644)
	git(work, "add", ".")
	git(work, "commit", "-qm", "first")
	git(work, "push", "-q", "-u", "origin", "main")

	hook := filepath.Join(httpsBare, "hooks", "pre-receive")
	os.WriteFile(hook, []byte("#!/bin/sh\necho \"refusing to allow an OAuth App to create or update workflow \\`.github/workflows/release.yml\\` without \\`workflow\\` scope\" >&2\nexit 1\n"), 0o755)
	os.MkdirAll(filepath.Join(work, ".github", "workflows"), 0o755)
	os.WriteFile(filepath.Join(work, ".github", "workflows", "release.yml"), []byte("name: Release\n"), 0o644)
	git(work, "add", ".")
	git(work, "commit", "-qm", "release workflow")
	git(work, "tag", "v0.0.2")

	g, err := gitmod.NewGit()
	if err != nil {
		t.Fatal(err)
	}
	g.SetRootDir(work)
	if _, err := g.PushWithTags("v0.0.2"); err != nil {
		t.Fatal(err)
	}
	head := git(work, "rev-parse", "HEAD")
	if got := git(sshBare, "rev-parse", "main"); got != head {
		t.Fatalf("branch over SSH: got %s, want %s", got, head)
	}
	if got := git(sshBare, "rev-parse", "v0.0.2^{commit}"); got != head {
		t.Fatalf("tag over SSH: got %s, want %s", got, head)
	}
}
