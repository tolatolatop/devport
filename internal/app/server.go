package app

import (
	"context"
	"crypto/cipher"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tolatolatop/devport/internal/engine"
	"golang.org/x/crypto/ssh"
)

type config struct {
	Mode                    string
	Dir                     string
	URL                     *url.URL
	AppHost                 string
	Listen, TLSCert, TLSKey string
	Workers                 int
	SessionHours            int
	Node                    string
	SCIM, Metrics           string
}
type App struct {
	git  map[string]gitProvider
	seal cipher.AEAD
	*Store
	cfg            config
	engines        map[string]*engine.Engine
	fleet          *fleet
	logs           *diagnostics
	mux            *http.ServeMux
	oidc           *SSO
	sshKey         ssh.Signer
	ready          chan struct{}
	rateMu         sync.Mutex
	failures       map[string][]time.Time
	hashes         chan struct{}
	gateways       sync.Map
	modelTransport http.RoundTripper
	requests       atomic.Int64
	ctx            context.Context
}
type apiError struct {
	Code    int
	Message string
}

func (e apiError) Error() string { return e.Message }
func fail(code int, msg string)  { panic(apiError{code, msg}) }
func require(ok bool, code int, msg string) {
	if !ok {
		fail(code, msg)
	}
}
func must(ok bool)              { require(ok, 403, "没有执行此操作的权限") }
func valid(ok bool, msg string) { require(ok, 400, msg) }
func found(ok bool)             { require(ok, 404, "找不到该资源") }
func respond(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}
func read[T any](r *http.Request) T {
	var v T
	if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/scim+json") {
		fail(415, "请使用 JSON")
	}
	d := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 256<<10))
	d.DisallowUnknownFields()
	if d.Decode(&v) != nil || d.Decode(&struct{}{}) != io.EOF {
		fail(400, "JSON 格式或字段不正确")
	}
	return v
}
func remote(r *http.Request) string { h, _, _ := net.SplitHostPort(r.RemoteAddr); return h }
func bearer(r *http.Request) string {
	if v, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		return v
	}
	return ""
}
func match(a, b string) bool {
	return a != "" && b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

const sessionName = "dp_session"

func cookieValue(r *http.Request, key string) string {
	if c, err := r.Cookie(key); err == nil {
		return c.Value
	}
	return ""
}
func (a *App) setCookie(w http.ResponseWriter, name, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: seconds, HttpOnly: true, Secure: a.cfg.URL.Scheme == "https", SameSite: http.SameSiteLaxMode})
}
func sessionID(r *http.Request) string {
	raw := bearer(r)
	if raw == "" {
		raw = cookieValue(r, sessionName)
	}
	if len(raw) != 64 {
		fail(401, "请先登录")
	}
	return digest(raw)
}
func (a *App) identity(q query, r *http.Request) Identity {
	org := r.Header.Get("X-Organization")
	if org == "" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		org = r.URL.Query().Get("org")
	}
	if org == "" {
		org = defaultOrg
	}
	i, ok := q.session(sessionID(r), org, remote(r))
	if !ok {
		var v int
		if q.one("SELECT 1 FROM sessions WHERE token=? AND expires>?", sessionID(r), now()).into(&v) {
			fail(403, "无法访问此组织，请切换组织")
		}
		fail(401, "登录已过期")
	}
	return i
}
func (a *App) regions() []string {
	if a.fleet != nil {
		out := []string{"auto"}
		for _, rec := range a.slaveRecords() {
			out = append(out, rec.Name)
		}
		return out
	}
	out := []string{}
	for k := range a.engines {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

type endpoint func(Identity, http.ResponseWriter, *http.Request) any

func (a *App) get(route string, f endpoint) {
	a.mux.HandleFunc("GET /api/"+route, func(w http.ResponseWriter, r *http.Request) {
		resp := f(a.identity(a.query, r), w, r)
		if resp != nil {
			respond(w, 200, resp)
		}
	})
}

type mutation func(query, Identity, *http.Request) any

func (a *App) mutate(method, route string, f mutation) {
	a.mux.HandleFunc(method+" /api/"+route, func(w http.ResponseWriter, r *http.Request) {
		// Read bounded request bodies before reserving the single writer.
		buf, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 256<<10))
		if err != nil {
			fail(413, "请求过大")
		}
		r.Body = io.NopCloser(strings.NewReader(string(buf)))
		var result any
		a.write(func(q query) { result = f(q, a.identity(q, r), r) })
		respond(w, 200, result)
	})
}
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.requests.Add(1)
	start := time.Now()
	defer func() {
		if x := recover(); x != nil {
			if x == http.ErrAbortHandler {
				panic(x)
			}
			if e, ok := x.(apiError); ok {
				level := "warn"
				if e.Code >= 500 {
					level = "error"
				}
				a.diagnose(level, "HTTP", "%s · HTTP %d %s · %s · %d ms", r.Pattern, e.Code, http.StatusText(e.Code), remote(r), time.Since(start).Milliseconds())
				respond(w, e.Code, map[string]any{"error": e.Message})
				return
			}
			a.diagnose("error", "HTTP", "%s · 内部异常 %T · %s", r.Pattern, x, remote(r))
			log.Printf("request failed (%T) %s", x, debug.Stack())
			respond(w, 500, map[string]string{"error": "服务内部错误"})
		}
	}()
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	if a.cfg.Mode == "worker" {
		http.NotFound(w, r)
		return
	}
	if !strings.EqualFold(r.Host, a.cfg.URL.Host) {
		a.serveApp(w, r)
		return
	}
	if a.cfg.Mode == "proxy" && r.URL.Path != "/healthz" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Referrer-Policy", "strict-origin")
	w.Header().Set("X-Frame-Options", "DENY")
	w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	if origin := r.Header.Get("Origin"); origin != "" && origin != a.cfg.URL.String() {
		fail(403, "来源不匹配")
	}
	if r.Method != "GET" && r.Method != "HEAD" && bearer(r) == "" && r.Header.Get("Origin") != a.cfg.URL.String() && r.Header.Get("X-DevPlatform") != "1" {
		fail(403, "请求缺少来源验证")
	}
	a.mux.ServeHTTP(w, r)
}
func (a *App) routes() {
	a.mux = http.NewServeMux()
	a.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if a.db.PingContext(ctx) != nil {
			fail(503, "数据库不可用")
		}
		respond(w, 200, map[string]any{"status": "ok"})
	})
	a.mux.HandleFunc("GET /api/public", func(w http.ResponseWriter, r *http.Request) {
		respond(w, 200, map[string]any{"session": cookieValue(r, sessionName) != "", "brand": a.setting("brand", "DevPort"), "banner": a.setting("banner", ""), "oidc": a.oidc != nil})
	})
	if a.fleet != nil {
		a.logs = &diagnostics{}
		a.get("system/logs", a.systemLogs)
		a.diagnose("info", "系统", "master 初始化完成 · %s · 构建并发 %d · 内置 TLS %t", a.cfg.Node, a.cfg.Workers, a.cfg.TLSCert != "")
		a.slaveRoutes()
	}
	a.authRoutes()
	a.registrationRoutes()
	a.modelRoutes()
	a.adminRoutes()
	a.enterpriseRoutes()
	a.workspaceRoutes()
	a.notificationRoutes()
	a.accessRoutes()
	a.metricsRoutes()
	a.identityRoutes()
	a.gitRoutes()
	a.staticRoutes()
}
func env(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}
func (a *App) background(label string, fn func()) {
	defer func() {
		if x := recover(); x != nil {
			a.diagnose("error", "系统", "后台任务 %s 异常 %T", label, x)
			log.Printf("%s failed (%T) %s", label, x, debug.Stack())
		}
	}()
	fn()
}
func (a *App) serve(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
		a.exec("DELETE FROM nodes WHERE name=?", a.cfg.Node)
	}()
	if a.cfg.Mode == "worker" {
		log.Printf("DevPort worker · %s · %d workers", a.cfg.Node, a.cfg.Workers)
		a.startWorkers(ctx, &wg)
		<-ctx.Done()
		return nil
	}
	server := &http.Server{Addr: a.cfg.Listen, Handler: a, ReadHeaderTimeout: 8 * time.Second, IdleTimeout: 90 * time.Second, MaxHeaderBytes: 64 << 10, BaseContext: func(net.Listener) context.Context { return ctx }}
	if a.logs != nil {
		server.ErrorLog = log.New(serverLog{a}, "", 0)
	}
	listener, err := net.Listen("tcp", a.cfg.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	a.diagnose("info", "系统", "开始监听 %s · 对外地址 %s", listener.Addr(), a.cfg.URL.Host)
	a.startWorkers(ctx, &wg)
	done := make(chan error, 1)
	go func() {
		if a.cfg.TLSCert != "" {
			done <- server.ServeTLS(listener, a.cfg.TLSCert, a.cfg.TLSKey)
		} else {
			done <- server.Serve(listener)
		}
	}()
	log.Printf("DevPort %s · %s · %s", a.cfg.URL, a.cfg.Node, a.cfg.Mode)
	select {
	case err = <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			return err
		}
	case <-ctx.Done():
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		err = server.Shutdown(shutdown)
	}
	return err
}
func parseURL(raw string) *url.URL {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") {
		panic(fmt.Errorf("DP_URL 必须是完整的站点 origin"))
	}
	return u
}
