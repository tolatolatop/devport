package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

func TestGitProviderAuthorization(t *testing.T) {
	f := setup(t)
	token := random(24)
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.PostFormValue("code_verifier") == "" {
			t.Error("missing PKCE verifier")
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(obj{"token_type": "Bearer", "access_token": token, "expires_in": 300})
	}))
	defer provider.Close()
	dir := t.TempDir()
	t.Setenv("DP_SECRET_KEY_FILE", filepath.Join(dir, "key"))
	t.Setenv("DP_GIT_PROVIDERS_FILE", filepath.Join(dir, "providers"))
	p := gitProvider{ID: "test", ClientID: "app", Host: "git.example.test", Authorize: provider.URL + "/auth", TokenURL: provider.URL + "/token"}
	p2 := p
	p2.ID = "internal"
	p2.Host = "git2.example.test"
	check(os.WriteFile(os.Getenv("DP_SECRET_KEY_FILE"), []byte(random(32)), 0600))
	check(os.WriteFile(os.Getenv("DP_GIT_PROVIDERS_FILE"), []byte(encode([]gitProvider{p, p2})), 0600))
	f.a.initGit()
	f.a.routes()
	web := f.a.issue("admin", 60, "Web")
	req := func(token, m, path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(m, f.a.cfg.URL.String()+path, nil)
		r.AddCookie(&http.Cookie{Name: sessionName, Value: token})
		r.Header.Set("Origin", f.a.cfg.URL.String())
		w := httptest.NewRecorder()
		f.a.ServeHTTP(w, r)
		return w
	}
	f.call(f.admin, "POST", "git/test", obj{}, 403)
	begin := req(web, "POST", "/api/git/test")
	if begin.Code != 200 {
		t.Fatal("cannot begin OAuth")
	}
	u, err := url.Parse(parse[map[string]string](begin.Body.String())["url"])
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("code_challenge_method") != "S256" {
		t.Fatal("PKCE not in use")
	}
	path := "/auth/git/test?code=once&state=" + u.Query().Get("state")
	if req(f.admin, "GET", path).Code != 403 {
		t.Fatal("state not session-bound")
	}
	if req(web, "GET", path).Code != 303 || req(web, "GET", path).Code != 403 {
		t.Fatal("state replay or exchange error")
	}
	var encrypted string
	f.a.one("SELECT payload FROM git_links WHERE username='admin'").into(&encrypted)
	if encrypted == "" || strings.Contains(encrypted, token) {
		t.Fatal("plaintext external token")
	}
	if value := f.a.gitToken(context.Background(), p, "admin"); !match(value, token) {
		t.Fatal("stored token mismatch")
	}
	f.a.exec("INSERT INTO git_links(username,provider,payload) VALUES('admin','internal',?)", encrypted)
	func() {
		defer func() {
			if _, ok := recover().(apiError); !ok {
				t.Fatal("expected rejection for a different provider")
			}
		}()
		f.a.gitToken(context.Background(), p2, "admin")
	}()
	list := f.call(f.admin, "GET", "git", nil, 200)
	if strings.Contains(list, token) || strings.Contains(list, encrypted) {
		t.Fatal("external token exposed")
	}
	if req(web, "DELETE", "/api/git/test").Code != 200 {
		t.Fatal("disconnect")
	}
	var count int
	f.a.one("SELECT count(*) FROM git_links WHERE provider='test'").into(&count)
	if count != 0 {
		t.Fatal("Git link survived disconnect")
	}
	refreshed := &oauth2.Token{AccessToken: random(16), RefreshToken: random(16), Expiry: time.Now().Add(-time.Hour)}
	if strings.Contains(f.a.encrypted(p, "admin", refreshed), refreshed.RefreshToken) {
		t.Fatal("refresh token plaintext")
	}
}

// Exercise the exact clone command with a local, disposable Git HTTP backend.
func TestPrivateGitClone(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git unavailable")
	}
	execPath, err := exec.Command(git, "--exec-path").Output()
	if err != nil {
		t.Skip("git exec-path")
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend missing")
	}
	dir := t.TempDir()
	src := filepath.Join(dir, "source")
	dst := filepath.Join(dir, "checkout")
	check(os.Mkdir(dst, 0700))
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0"}
	run := func(args ...string) {
		c := exec.Command(git, args...)
		c.Dir = dir
		c.Env = env
		if err := c.Run(); err != nil {
			t.Fatal(args, err)
		}
	}
	run("init", "-b", "main", src)
	check(os.WriteFile(filepath.Join(src, "ok"), []byte("verified"), 0600))
	run("-C", src, "add", "ok")
	run("-C", src, "-c", "user.name=Local Test", "-c", "user.email=test@example.test", "commit", "-m", "initial")
	run("clone", "--bare", src, "sample.git")
	handler := &cgi.Handler{Path: backend, Dir: dir, Env: []string{"GIT_PROJECT_ROOT=" + dir, "GIT_HTTP_EXPORT_ALL=1"}}
	fake := random(24)
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok || u != "testuser" || !match(p, fake) {
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(401)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer provider.Close()
	ca := filepath.Join(dir, "root.crt")
	check(os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: provider.Certificate().Raw}), 0600))
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c := exec.CommandContext(ctx, "sh", "-c", strings.Replace(cloneScript, "-C /workspace", "-C .", 1), "git", "testuser", provider.URL+"/sample.git")
	c.Dir = dst
	c.Env = append(env, "GIT_SSL_CAINFO="+ca)
	c.Stdin = strings.NewReader(fake + "\n")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("test clone failed %v, %s", err, strings.ReplaceAll(string(out), fake, "[redacted]"))
	}
	content, err := os.ReadFile(filepath.Join(dst, "sample", "ok"))
	if err != nil || string(content) != "verified" {
		t.Fatal("clone content")
	}
	data, err := os.ReadFile(filepath.Join(dst, "sample", ".git", "config"))
	if err != nil || strings.Contains(string(data), fake) {
		t.Fatal("credential in repository")
	}
}
