package git_test

import (
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"webtyp.com/git"
)

// fakeGitHub answers the Device Flow endpoints at the HTTP edge and records the scope asked for.
type fakeGitHub struct{ scope string }

func (f *fakeGitHub) RoundTrip(r *http.Request) (*http.Response, error) {
	body, _ := io.ReadAll(r.Body)
	form, _ := url.ParseQuery(string(body))
	reply := func(s string) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(s)), Header: http.Header{}}, nil
	}
	switch r.URL.Path {
	case "/login/device/code":
		f.scope = form.Get("scope")
		return reply(`{"device_code":"dc","user_code":"ABCD-1234","verification_uri":"https://github.com/login/device","expires_in":60,"interval":1}`)
	case "/login/oauth/access_token":
		return reply(`{"access_token":"gho_packages","token_type":"bearer","scope":"write:packages"}`)
	}
	return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
}

// D38: the token to push images comes from webtyp's own Device Flow (write:packages) and lands in the keyring;
// the gh session is never asked for it nor changed.
func TestPackagesToken_DeviceFlowSavesItWithoutTouchingGh(t *testing.T) {
	withMockGH(t)
	headlessEnv(t)
	t.Setenv("PATH", t.TempDir()) // no browser in tests
	loginLog := filepath.Join(t.TempDir(), "logins")
	t.Setenv(mockLoginLogEnv, loginLog)

	gh := &fakeGitHub{}
	store := memStore{}
	auth := git.NewGitHubOAuth()
	auth.SetStore(store)
	auth.SetHTTPClient(&http.Client{Transport: gh})
	logs := captureLog(auth)

	tok, err := auth.PackagesToken()
	if err != nil {
		t.Fatal(err)
	}
	if tok != "gho_packages" || gh.scope != "write:packages" {
		t.Fatalf("token %q, scope asked %q", tok, gh.scope)
	}
	if saved, _ := store.Get(git.PackagesTokenKey); saved != "gho_packages" {
		t.Fatalf("token not saved under %s: %q", git.PackagesTokenKey, saved)
	}
	if !strings.Contains(logs.String(), "ABCD-1234") {
		t.Fatalf("the person was not shown the code: %q", logs.String())
	}
	if _, err := os.Stat(loginLog); err == nil {
		t.Fatal("gh auth login ran: the packages token must never touch the gh session")
	}

	auth.SetTokenValidator(func(string) git.TokenValidationResult { return git.TokenValid })
	gh.scope = ""
	if again, err := auth.PackagesToken(); err != nil || again != "gho_packages" || gh.scope != "" {
		t.Fatalf("a saved valid token must be reused without a new Device Flow: %q %v scope=%q", again, err, gh.scope)
	}
}
