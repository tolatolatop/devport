package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tolatolatop/devport/internal/engine"
)

const grantCookie = "dp_app"

var appPrefix = regexp.MustCompile(`^w([a-f0-9]{24})-([1-9][0-9]{0,4})$`)

type gateway struct {
	backend   engine.Runtime
	tunnel    *engine.Tunnel
	transport *http.Transport
	mu        sync.Mutex
	dsh       string
	chatMu    sync.Mutex
	chat      atomic.Pointer[modelSession]
	touched   atomic.Int64
	build     int
}

func (a *App) gateway(w Workspace) *gateway {
	return a.gatewayFor(w, a.requireBackend(w))
}
func (a *App) gatewayFor(w Workspace, e engine.Runtime) *gateway {
	if v, ok := a.gateways.Load(w.ID); ok {
		g := v.(*gateway)
		if g.build == w.Build && g.backend == e {
			g.touched.Store(now())
			return g
		}
		a.drop(w.ID)
	}
	g := &gateway{backend: e, tunnel: engine.NewTunnel(e, w.ID), build: w.Build}
	g.touched.Store(now())
	g.transport = &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		_, port, _ := net.SplitHostPort(address)
		p, _ := strconv.Atoi(port)
		return g.tunnel.Dial(ctx, p)
	}, MaxIdleConnsPerHost: 8, MaxConnsPerHost: 64, IdleConnTimeout: 45 * time.Second, ResponseHeaderTimeout: 90 * time.Second}
	actual, _ := a.gateways.LoadOrStore(w.ID, g)
	return actual.(*gateway)
}
func (a *App) drop(id string) {
	if v, ok := a.gateways.LoadAndDelete(id); ok {
		g := v.(*gateway)
		g.chat.Store(nil)
		g.transport.CloseIdleConnections()
		g.tunnel.Close()
	}
}
func (g *gateway) cookie(ctx context.Context, e engine.Runtime, id string) (string, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.dsh != "" {
		return g.dsh, nil
	}
	t, err := e.DSHToken(ctx, id)
	if err != nil {
		return "", err
	}
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:3080/?token="+url.QueryEscape(t), nil)
	res, err := g.transport.RoundTrip(req)
	if err != nil {
		return "", errors.New("DSH 未就绪")
	}
	defer res.Body.Close()
	if res.StatusCode != 303 || len(res.Cookies()) == 0 {
		return "", errors.New("DSH 登录失败")
	}
	cookie := res.Cookies()[0]
	g.dsh = cookie.Name + "=" + cookie.Value
	return g.dsh, nil
}
func (a *App) appURL(id string, port int) string {
	return fmt.Sprintf("%s://w%s-%d.%s", a.cfg.URL.Scheme, id, port, a.cfg.AppHost)
}
func (i Identity) browser() bool  { return i.Method == "Web" || i.Method == "OIDC" }
func (p Policy) extraPorts() bool { return !p.NoPorts && !p.NoShell && !p.BrowserOnly }
func (a *App) grant(q query, i Identity, r *http.Request) any {
	w := q.authorized(i, r.PathValue("id"))
	must(canUse(i, w))
	if i.Org.Policy.BrowserOnly {
		must(i.browser() && bearer(r) == "" && r.Header.Get("Origin") == a.cfg.URL.String())
	}
	in := read[struct{ Port int }](r)
	port := in.Port
	if port == 0 {
		port = w.Template.Port
	}
	valid(port >= 1 && port <= 65535, "工作区没有默认应用，请指定端口")
	if port != w.Template.Port {
		must(i.Org.Policy.extraPorts())
	}
	t := random(32)
	q.exec("INSERT INTO grants(token,session_id,workspace,port,expires,kind) VALUES(?,?,?,?,?,?)", digest(t), i.Session, w.ID, port, now()+30, "ticket")
	q.event(i, "app.open", w.ID, strconv.Itoa(port))
	return map[string]string{"url": a.appURL(w.ID, port) + "/_devport/connect", "ticket": t}
}
func (a *App) exchange(rw http.ResponseWriter, r *http.Request, id string, port int) {
	must(r.Method == "POST" && r.Header.Get("Origin") == a.cfg.URL.String())
	r.Body = http.MaxBytesReader(rw, r.Body, 4096)
	ticket := r.PostFormValue("ticket")
	require(len(ticket) == 64, 401, "应用票据无效")
	t := random(32)
	a.write(func(q query) {
		require(q.exec("UPDATE grants SET token=?,kind='app',expires=? WHERE token=? AND workspace=? AND port=? AND expires>? AND kind='ticket'", digest(t), now()+8*3600, digest(ticket), id, port, now()) == 1, 401, "应用票据无效或过期")
	})
	a.setCookie(rw, grantCookie, t, 8*3600)
	http.Redirect(rw, r, "/", http.StatusSeeOther)
}
func (q query) appIdentity(hash, id string, port int, ip string) (Identity, Workspace, bool) {
	// A single snapshot keeps grants, session revocation, organization policy
	// and the current workspace build consistent on every proxied request.
	var user, org, workspace string
	i := Identity{IP: ip}
	ts := now()
	if !q.one(`SELECT g.session_id,s.expires,s.label,u.data,o.data,w.data
		FROM grants g JOIN sessions s ON s.token=g.session_id
		JOIN users u ON u.name=s.username JOIN workspaces w ON w.id=g.workspace
		JOIN orgs o ON o.name=w.org
		WHERE g.token=? AND g.workspace=? AND g.port=? AND g.kind='app'
		AND g.expires>? AND s.expires>? AND w.status='running'`, hash, id, port, ts, ts).
		into(&i.Session, &i.Expiry, &i.Method, &user, &org, &workspace) || !i.load(user, org) {
		return Identity{}, Workspace{}, false
	}
	w := parse[Workspace](workspace)
	return i, w, canUse(i, w) && (!i.Org.Policy.BrowserOnly || i.browser()) && (port == w.Template.Port || i.Org.Policy.extraPorts())
}
func (a *App) touch(id string) {
	a.write(func(q query) {
		w, ok := q.ws(id)
		if ok && w.Status == "running" && w.Active < now()-15 {
			w.Active = now()
			q.save(w)
		}
	})
}

// Re-check long-lived streams so logout, suspension and role changes take effect
// even on a socket opened before the change.
func (a *App) watch(parent context.Context, id string, allowed func() bool, active bool) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	go func() {
		defer cancel()
		a.background("stream", func() {
			tick := time.NewTicker(10 * time.Second)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if !allowed() {
						return
					}
					if active {
						a.touch(id)
					}
					if x, ok := a.gateways.Load(id); ok {
						x.(*gateway).touched.Store(now())
					}
				}
			}
		})
	}()
	return ctx, cancel
}
func (a *App) serveApp(rw http.ResponseWriter, r *http.Request) {
	host, ok := strings.CutSuffix(strings.ToLower(r.Host), "."+a.cfg.AppHost)
	m := appPrefix.FindStringSubmatch(host)
	require(ok && m != nil, 421, "站点地址不匹配")
	id := m[1]
	port, _ := strconv.Atoi(m[2])
	valid(port <= 65535, "无效端口")
	if r.URL.Path == "/_devport/connect" {
		a.exchange(rw, r, id, port)
		return
	}
	origin := a.appURL(id, port)
	if s := r.Header.Get("Origin"); s != "" && s != origin {
		fail(403, "应用来源不匹配")
	}
	upgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
	if upgrade || r.Method != "GET" && r.Method != "HEAD" {
		must(r.Header.Get("Origin") == origin)
	}
	hash := digest(cookieValue(r, grantCookie))
	i, w, ok := a.appIdentity(hash, id, port, remote(r))
	require(ok, 401, "请从控制台重新打开工作区应用")
	if w.Active < now()-15 {
		a.touch(w.ID)
	}
	g := a.gateway(w)
	backend := "127.0.0.1:" + strconv.Itoa(port)
	dsh := w.Template.Kind == "dsh" && port == 3080
	var session string
	if dsh {
		var err error
		session, err = g.cookie(r.Context(), g.backend, id)
		require(err == nil, 503, "DSH 登录尚未就绪，请稍后重试")
	}
	if upgrade {
		ctx, cancel := a.watch(r.Context(), id, func() bool {
			_, cur, ok := a.appIdentity(hash, id, port, i.IP)
			return ok && cur.Build == w.Build
		}, true)
		defer cancel()
		r = r.WithContext(ctx)
	}
	proxy := httputil.ReverseProxy{Transport: g.transport, ErrorLog: log.New(io.Discard, "", 0),
		Rewrite: func(p *httputil.ProxyRequest) {
			out := p.Out
			out.URL.Scheme = "http"
			out.URL.Host = backend
			out.Host = backend
			out.Header.Del("Cookie")
			out.Header.Del("X-Organization")
			out.Header.Del("X-DevPlatform")
			if out.Header.Get("Origin") != "" {
				out.Header.Set("Origin", "http://"+backend)
			}
			if dsh {
				out.Header.Set("Cookie", session)
			} else {
				for _, c := range p.In.Cookies() {
					if c.Name != grantCookie && c.Name != sessionName {
						out.AddCookie(c)
					}
				}
			}
		},
		ModifyResponse: func(res *http.Response) error {
			cookies := res.Cookies()
			res.Header.Del("Set-Cookie")
			res.Header.Del("Clear-Site-Data")
			if !dsh {
				for _, c := range cookies {
					if c.Name != grantCookie && c.Name != sessionName {
						c.Domain = ""
						res.Header.Add("Set-Cookie", c.String())
					}
				}
			}
			if dest := res.Header.Get("Location"); strings.HasPrefix(dest, "http://"+backend+"/") {
				res.Header.Set("Location", origin+strings.TrimPrefix(dest, "http://"+backend))
			}
			if dsh && res.StatusCode == 401 {
				g.mu.Lock()
				g.dsh = ""
				g.mu.Unlock()
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "工作区应用暂时不可用", http.StatusBadGateway)
		},
	}
	proxy.ServeHTTP(rw, r)
}
