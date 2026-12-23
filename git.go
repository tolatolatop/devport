package main

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"golang.org/x/oauth2"
)

// Integrations are controlled by the operator. The browser only sees provider
// names, host names and link status, never the OAuth tokens or client secrets.
type gitProvider struct {
	ID        string   `json:"id"`
	Host      string   `json:"host"`
	Username  string   `json:"username"`
	ClientID  string   `json:"client_id"`
	Secret    string   `json:"client_secret"`
	Authorize string   `json:"authorize_url"`
	TokenURL  string   `json:"token_url"`
	Scopes    []string `json:"scopes"`
	oauth     oauth2.Config
}
type gitState struct{ Provider, Verifier, Session, Org string }

var repoPath = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_.-]*(/[a-zA-Z0-9_-][a-zA-Z0-9_.-]*)+$`)
var gitName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,80}$`)

func (a *App) initGit() {
	file := os.Getenv("DP_GIT_PROVIDERS_FILE")
	if file == "" {
		return
	}
	keyHex, err := os.ReadFile(os.Getenv("DP_SECRET_KEY_FILE"))
	check(err)
	key, err := hex.DecodeString(strings.TrimSpace(string(keyHex)))
	check(err)
	if len(key) != 32 {
		panic("expected a hex-encoded 32-byte DP_SECRET_KEY_FILE")
	}
	block, err := aes.NewCipher(key)
	check(err)
	a.seal, err = cipher.NewGCMWithRandomNonce(block)
	check(err)
	data, err := os.ReadFile(file)
	check(err)
	var providers []gitProvider
	check(json.Unmarshal(data, &providers))
	a.git = map[string]gitProvider{}
	for _, p := range providers {
		if p.Username == "" {
			p.Username = "oauth2"
		}
		if !slug.MatchString(p.ID) || !gitName.MatchString(p.Username) || p.ClientID == "" || a.git[p.ID].ID != "" {
			panic("invalid Git provider")
		}
		u, err := url.Parse("https://" + p.Host)
		if err != nil || u.Hostname() == "" || u.Host != p.Host || !gitName.MatchString(u.Hostname()) {
			panic("invalid Git host")
		}
		for _, endpoint := range []string{p.Authorize, p.TokenURL} {
			u, err := url.Parse(endpoint)
			if err != nil || u.Host == "" || u.User != nil || u.Scheme != "https" && !(u.Scheme == "http" && u.Hostname() == "127.0.0.1") {
				panic("OAuth provider requires HTTPS")
			}
		}
		p.oauth = oauth2.Config{ClientID: p.ClientID, ClientSecret: p.Secret, Endpoint: oauth2.Endpoint{AuthURL: p.Authorize, TokenURL: p.TokenURL}, Scopes: p.Scopes, RedirectURL: a.cfg.URL.String() + "/auth/git/" + p.ID}
		a.git[p.ID] = p
	}
}
func (p gitProvider) binding(name string) []byte {
	return []byte(encode([]string{name, p.ID, p.Host, p.ClientID, p.TokenURL}))
}
func (a *App) encrypted(p gitProvider, name string, t *oauth2.Token) string {
	return base64.StdEncoding.EncodeToString(a.seal.Seal(nil, nil, []byte(encode(t)), p.binding(name)))
}
func (a *App) gitToken(ctx context.Context, p gitProvider, name string) string {
	var protected string
	require(a.one("SELECT payload FROM git_links WHERE username=? AND provider=?", name, p.ID).into(&protected), 409, "请先在个人设置连接 Git 服务")
	ciphertext, err := base64.StdEncoding.DecodeString(protected)
	check(err)
	data, err := a.seal.Open(nil, nil, ciphertext, p.binding(name))
	require(err == nil, 409, "密钥或提供方已变更，请重新连接")
	old := parse[oauth2.Token](string(data))
	token, err := p.oauth.TokenSource(ctx, &old).Token()
	require(err == nil && token.Valid(), 409, "授权已过期，请重新连接 Git 服务")
	if token != &old {
		require(a.exec("UPDATE git_links SET payload=? WHERE username=? AND provider=? AND payload=?", a.encrypted(p, name, token), name, p.ID, protected) == 1, 409, "授权已变更，请重试")
	}
	require(!strings.ContainsAny(token.AccessToken, "\n\r\x00"), 400, "令牌格式无效")
	return token.AccessToken
}
func (a *App) gitRoutes() {
	a.get("git", func(i Identity, w http.ResponseWriter, r *http.Request) any {
		result := []map[string]any{}
		for _, p := range a.git {
			var n int
			linked := a.one("SELECT 1 FROM git_links WHERE username=? AND provider=?", i.Name, p.ID).into(&n)
			result = append(result, map[string]any{"id": p.ID, "host": p.Host, "linked": linked})
		}
		sort.Slice(result, func(x, y int) bool { return result[x]["id"].(string) < result[y]["id"].(string) })
		return result
	})
	if len(a.git) == 0 {
		return
	}
	a.mutate("POST", "git/{id}", func(q query, i Identity, r *http.Request) any {
		must(i.browser() && bearer(r) == "" && r.Header.Get("Origin") == a.cfg.URL.String())
		p, ok := a.git[r.PathValue("id")]
		found(ok)
		state := random(32)
		s := gitState{Provider: p.ID, Session: i.Session, Org: i.Org.Name, Verifier: oauth2.GenerateVerifier()}
		q.exec("INSERT INTO oidc_states(id,expires,data) VALUES(?,?,?)", digest("git/"+state), now()+300, encode(s))
		return map[string]string{"url": p.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(s.Verifier))}
	})
	a.mutate("DELETE", "git/{id}", func(q query, i Identity, r *http.Request) any {
		must(i.browser() && bearer(r) == "")
		p, ok := a.git[r.PathValue("id")]
		found(ok)
		q.exec("DELETE FROM git_links WHERE username=? AND provider=?", i.Name, p.ID)
		q.event(i, "git.unlink", p.ID, "")
		return true
	})
	a.mux.HandleFunc("GET /auth/git/{id}", a.gitCallback)
	a.mux.HandleFunc("POST /api/workspaces/{id}/clone", a.clone)
}
func (a *App) gitCallback(w http.ResponseWriter, r *http.Request) {
	p, ok := a.git[r.PathValue("id")]
	found(ok)
	stateHash := digest("git/" + r.URL.Query().Get("state"))
	var s gitState
	a.write(func(q query) {
		var data string
		must(q.one("SELECT data FROM oidc_states WHERE id=? AND expires>?", stateHash, now()).into(&data))
		s = parse[gitState](data)
		must(s.Provider == p.ID && match(s.Session, sessionID(r)))
		q.exec("DELETE FROM oidc_states WHERE id=?", stateHash)
	})
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	token, err := p.oauth.Exchange(ctx, r.URL.Query().Get("code"), oauth2.VerifierOption(s.Verifier))
	require(err == nil && token.Valid(), 400, "Git 服务授权失败")
	a.write(func(q query) {
		i, ok := q.session(s.Session, s.Org, remote(r))
		must(ok && i.browser())
		q.exec("INSERT INTO git_links(username,provider,payload) VALUES(?,?,?) ON CONFLICT(username,provider) DO UPDATE SET payload=excluded.payload", i.Name, p.ID, a.encrypted(p, i.Name, token))
		q.event(i, "git.link", p.ID, "")
	})
	http.Redirect(w, r, "/#profile", http.StatusSeeOther)
}

// The user explicitly authorizes a trusted workspace to receive a short-lived
// credential via stdin. It is never part of the clone URL, argv or Git config.
const cloneScript = `
set -eu
IFS= read -r DEVPORT_GIT_TOKEN
export DEVPORT_GIT_TOKEN GIT_TERMINAL_PROMPT=0 GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
export DEVPORT_GIT_USERNAME="$1"
exec git -C /workspace -c protocol.allow=never -c protocol.https.allow=always -c http.followRedirects=false -c credential.helper= -c 'credential.helper=!f() { if [ "$1" = get ]; then printf "username=%s\\npassword=%s\\n" "$DEVPORT_GIT_USERNAME" "$DEVPORT_GIT_TOKEN"; fi; }; f' clone --depth=1 -- "$2"
`

func (a *App) clone(w http.ResponseWriter, r *http.Request) {
	i := a.identity(a.query, r)
	must(i.browser() && bearer(r) == "" && r.Header.Get("Origin") == a.cfg.URL.String())
	in := read[struct {
		Provider, Repo string
		Approve        bool
	}](r)
	valid(in.Approve && len(in.Repo) < 240 && repoPath.MatchString(in.Repo) && !strings.Contains(in.Repo, ".."), "请输入仓库路径并确认授权")
	p, ok := a.git[in.Provider]
	found(ok)
	ws := a.authorized(i, r.PathValue("id"))
	must(ws.Owner == i.Name && len(ws.Shares) == 0 && canUse(i, ws) && !i.Org.Policy.NoShell && ws.Template.Network)
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	token := a.gitToken(ctx, p, i.Name)
	a.event(i, "git.clone", ws.ID, p.Host+"/"+in.Repo)
	e := a.engines[ws.Template.Region]
	found(e != nil)
	proc, err := e.Exec(ctx, ws.ID, []string{"sh", "-c", cloneScript, "git", p.Username, "https://" + p.Host + "/" + in.Repo}, false)
	require(err == nil, 502, "无法启动 Git")
	defer proc.Close()
	stop := context.AfterFunc(ctx, func() { proc.Close() })
	defer stop()
	_, err = io.WriteString(proc, token+"\n")
	require(err == nil, 502, "无法连接工作区")
	proc.CloseWrite()
	// Do not expose arbitrary tool diagnostics that could contain credentials.
	_, err = io.Copy(io.Discard, proc)
	require(err == nil, 502, "Git 传输失败")
	code, err := proc.ExitCode(ctx)
	require(err == nil && code == 0, 502, "克隆失败，请检查权限、网络、Git 安装和目录是否已存在")
	a.touch(ws.ID)
	respond(w, 200, true)
}
