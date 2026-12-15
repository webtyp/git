package git

import (
	"bufio"
	"crypto/md5"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"webtyp.com/command"
)

// TestCache provides git-based test caching to avoid re-running tests
// when the code hasn't changed since the last successful test run.
type TestCache struct {
	CacheDir string
	RootDir  string
}

// NewTestCache creates a new TestCache instance
func NewTestCache(rootDir string) *TestCache {
	return &TestCache{
		CacheDir: filepath.Join(os.TempDir(), "gotest-cache"),
		RootDir:  rootDir,
	}
}

// GetCacheKey returns a unique key for the current module based on its path
func (tc *TestCache) GetCacheKey() (string, error) {
	moduleName, err := getModuleName(tc.RootDir)
	if err != nil {
		return "", err
	}
	// Hash the module name to create a safe filename
	hash := fmt.Sprintf("%x", md5.Sum([]byte(moduleName)))
	return hash[:16], nil
}

// GetCachePath returns the full path to the cache file
func (tc *TestCache) GetCachePath() (string, error) {
	key, err := tc.GetCacheKey()
	if err != nil {
		return "", err
	}
	return filepath.Join(tc.CacheDir, key), nil
}

// GetGitState returns the state of the code under test: the commit, the uncommitted changes and the content of the
// untracked files of the module, and the same for every module its go.mod replaces with a local folder (that code is
// compiled into the tests too). Two equal states mean the same code.
func (tc *TestCache) GetGitState() (string, error) {
	seen := map[string]bool{}
	return tc.stateOf(tc.RootDir, seen)
}

// stateOf is the state of the module in dir and, after it, of each module it replaces locally; seen stops a folder
// from being read twice (a tests/ module that replaces its parent, which replaces a sibling).
func (tc *TestCache) stateOf(dir string, seen map[string]bool) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	if seen[abs] {
		return "", nil
	}
	seen[abs] = true

	commitHash, err := command.RunInDir(abs, "git", "rev-parse", "HEAD")
	if err != nil {
		return "", fmt.Errorf("failed to get commit hash: %w", err)
	}
	commitHash = strings.TrimSpace(commitHash)

	diff, err := command.RunInDir(abs, "git", "diff", "HEAD")
	if err != nil {
		diff = ""
	}

	// Untracked files are not in git diff HEAD: their names and their content count.
	untrackedRaw, err := command.RunInDir(abs, "git", "ls-files", "--others", "--exclude-standard")
	if err != nil {
		untrackedRaw = ""
	}
	var untracked []string
	for _, f := range strings.Split(untrackedRaw, "\n") {
		if f = strings.TrimSpace(f); f != "" {
			untracked = append(untracked, f)
		}
	}
	sort.Strings(untracked)
	sum := md5.New()
	sum.Write([]byte(diff))
	for _, f := range untracked {
		sum.Write([]byte("\x00" + f + "\x00"))
		if content, err := os.ReadFile(filepath.Join(abs, f)); err == nil {
			sum.Write(content)
		}
	}
	state := commitHash + ":" + fmt.Sprintf("%x", sum.Sum(nil))[:8]

	for _, replaced := range localReplaces(abs) {
		sub, err := tc.stateOf(replaced, seen)
		if err != nil {
			return "", err
		}
		if sub != "" {
			state += " " + sub
		}
	}
	return state, nil
}

// localReplaces lists the folders the go.mod in dir replaces modules with («replace x => ../x», alone or in a
// block), as absolute paths, in the order written.
func localReplaces(dir string) []string {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return nil
	}
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		_, target, ok := strings.Cut(line, "=>")
		if !ok {
			continue
		}
		fields := strings.Fields(target)
		if len(fields) == 0 {
			continue
		}
		path := fields[0]
		if !strings.HasPrefix(path, "./") && !strings.HasPrefix(path, "../") && !filepath.IsAbs(path) {
			continue // a replace by another module version, not a folder
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(dir, path)
		}
		out = append(out, path)
	}
	return out
}

// SaveCache saves the current git state and test message
func (tc *TestCache) SaveCache(message string) error {
	state, err := tc.GetGitState()
	if err != nil {
		return err
	}

	cachePath, err := tc.GetCachePath()
	if err != nil {
		return err
	}

	// Ensure cache directory exists
	if err := os.MkdirAll(tc.CacheDir, 0755); err != nil {
		return err
	}

	// Store state and message separated by newline
	content := state + "\n" + message
	return os.WriteFile(cachePath, []byte(content), 0644)
}

// IsCacheValid checks if tests were already run successfully with the current code
func (tc *TestCache) IsCacheValid() bool {
	currentState, err := tc.GetGitState()
	if err != nil {
		return false
	}

	cachePath, err := tc.GetCachePath()
	if err != nil {
		return false
	}

	cachedData, err := os.ReadFile(cachePath)
	if err != nil {
		return false // No cache exists
	}

	// First line is the state
	lines := strings.SplitN(string(cachedData), "\n", 2)
	if len(lines) < 1 {
		return false
	}

	return strings.TrimSpace(lines[0]) == currentState
}

// GetCachedMessage returns the cached test output message
func (tc *TestCache) GetCachedMessage() string {
	cachePath, err := tc.GetCachePath()
	if err != nil {
		return ""
	}

	cachedData, err := os.ReadFile(cachePath)
	if err != nil {
		return ""
	}

	// Second line is the message
	lines := strings.SplitN(string(cachedData), "\n", 2)
	if len(lines) < 2 {
		return ""
	}

	return lines[1]
}

// InvalidateCache removes the cache file
func (tc *TestCache) InvalidateCache() error {
	cachePath, err := tc.GetCachePath()
	if err != nil {
		return err
	}
	return os.Remove(cachePath)
}

// getModuleName reads the module path declared in the go.mod of dir.
func getModuleName(dir string) (string, error) {
	if dir == "" {
		dir = "."
	}
	f, err := os.Open(filepath.Join(dir, "go.mod"))
	if err != nil {
		return "", err
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if strings.HasPrefix(line, "module ") {
			return strings.TrimPrefix(line, "module "), nil
		}
	}
	return "", fmt.Errorf("module name not found in go.mod")
}
