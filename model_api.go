package main

import (
	"context"
	"net"
	"net/http"
	"strings"
	"time"
)

// Model access is deliberately local to one API replica, login session and
// workspace build. No provider credentials are serialized into database rows.
type modelSession struct {
	Configured bool   `json:"configured"`
	Model      string `json:"model"`
	SessionID  string `json:"session_id"`
	Expires    int64  `json:"expires"`
	key, login string
	history    []chatLine
}

type modelConfigRequest struct {
	Model string `json:"model"`
	Key   string `json:"api_key"`
}

type modelMessageRequest struct {
	Message string `json:"message"`
}

type chatLine struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

const modelLifetime = 2 * time.Minute

func (a *App) modelRoutes() {
	a.mux.HandleFunc("PUT /api/workspaces/{id}/model", a.modelAPI)
	a.mux.HandleFunc("GET /api/workspaces/{id}/model", a.modelAPI)
	a.mux.HandleFunc("DELETE /api/workspaces/{id}/model", a.modelAPI)
	a.mux.HandleFunc("POST /api/workspaces/{id}/messages", a.modelAPI)
}

func (a *App) forgetModels(login string) {
	a.gateways.Range(func(_, value any) bool {
		g := value.(*gateway)
		if s := g.chat.Load(); s != nil && s.login == login {
			g.chat.CompareAndSwap(s, nil)
		}
		return true
	})
}

func modelAllowed(i Identity, w Workspace) bool {
	t, ok := i.Org.Templates[w.Template.Name]
	return ok && !t.Disabled && t.ModelAPI && w.Template.ModelAPI && w.Template.Kind == "dsh" &&
		!i.Org.Policy.NoShell && w.Owner == i.Name && len(w.Shares) == 0 && i.allowed(t) && canUse(i, w)
}

func validModelKey(key string) bool {
	if len(key) < 16 || len(key) > 256 {
		return false
	}
	for _, r := range key {
		if r < '!' || r > '~' {
			return false
		}
	}
	return true
}

func (a *App) modelAPI(rw http.ResponseWriter, r *http.Request) {
	i := a.identity(a.query, r)
	w := a.authorized(i, r.PathValue("id"))
	must(i.Name == w.Owner && w.Template.Kind == "dsh")
	require(w.Status == "running", 409, "请先启动工作区")
	if i.Org.Policy.BrowserOnly {
		must(i.browser() && bearer(r) == "" && r.Header.Get("Origin") == a.cfg.URL.String())
	}
	if r.Method != http.MethodDelete {
		must(modelAllowed(i, w))
	}
	var setup modelConfigRequest
	var input modelMessageRequest
	switch r.Method {
	case http.MethodPut:
		host := a.cfg.URL.Hostname()
		require(a.cfg.URL.Scheme == "https" || host == "localhost" || net.ParseIP(host).IsLoopback(), 403, "请使用 HTTPS 或本机回环地址配置模型")
		setup = read[modelConfigRequest](r)
		valid(setup.Model == "deepseek-flash" || setup.Model == "deepseek-v4-pro", "请选择支持的 DeepSeek 模型")
		valid(validModelKey(setup.Key), "请提供有效的模型密钥")
	case http.MethodPost:
		input = read[modelMessageRequest](r)
		valid(strings.TrimSpace(input.Message) != "" && len(input.Message) <= 8192, "消息长度需为 1 至 8192 字节")
	}
	g := a.gateway(w)
	require(g.chatMu.TryLock(), 409, "该工作区已有模型操作在执行")
	defer g.chatMu.Unlock()
	cur := g.chat.Load()
	switch r.Method {
	case http.MethodDelete:
		g.chat.Store(nil)
		a.event(i, "model.remove", w.ID, "")
		respond(rw, http.StatusOK, true)
		return
	case http.MethodGet, http.MethodHead:
		if cur == nil || cur.login != i.Session || cur.Expires <= now() {
			respond(rw, http.StatusOK, map[string]bool{"configured": false})
		} else {
			respond(rw, http.StatusOK, cur)
		}
		return
	case http.MethodPost:
		require(cur != nil && cur.login == i.Session && cur.Expires > now(), 409, "请先在当前登录会话中配置模型")
	}
	checkAccess := func() bool {
		user, ok := a.session(i.Session, w.Org, i.IP)
		ws, exists := a.ws(w.ID)
		return ok && exists && ws.Build == w.Build && user.Org.Policy.BrowserOnly == i.Org.Policy.BrowserOnly && modelAllowed(user, ws)
	}
	must(checkAccess())
	ctx, stop := a.watch(r.Context(), w.ID, checkAccess, true)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	a.touch(w.ID)
	engine := a.engines[w.Template.Region]
	require(engine != nil, 503, "工作区区域不可用")
	cookie, err := g.cookie(ctx, engine, w.ID)
	require(err == nil, 502, "无法登录工作区应用")
	client := dshClient{transport: g.transport, cookie: cookie}
	if r.Method == http.MethodPut {
		id := client.configure(ctx, setup.Model)
		must(checkAccess())
		cur = &modelSession{Configured: true, Model: setup.Model, SessionID: id, Expires: time.Now().Add(modelLifetime).Unix(), key: setup.Key, login: i.Session}
		g.chat.Store(cur)
		// Avoid retaining a replaced key in the timer's closure.
		time.AfterFunc(modelLifetime, func() {
			if s := g.chat.Load(); s != nil && s.Expires <= now() {
				g.chat.CompareAndSwap(s, nil)
			}
		})
		a.event(i, "model.configure", w.ID, setup.Model)
		respond(rw, http.StatusOK, cur)
		return
	}
	expiry, end := context.WithDeadline(ctx, time.Unix(cur.Expires, 0))
	defer end()
	requestID := "dp-" + random(12)
	a.event(i, "model.message", w.ID, cur.Model+" "+requestID)
	answer := a.modelTurn(expiry, engine, w.ID, client, cur, requestID, input.Message, func() bool { return g.chat.Load() == cur && checkAccess() })
	must(g.chat.Load() == cur && checkAccess())
	cur.history = append(cur.history, chatLine{"user", input.Message}, chatLine{"assistant", answer})
	if len(cur.history) > 10 {
		cur.history = append([]chatLine(nil), cur.history[len(cur.history)-10:]...)
	}
	a.event(i, "model.completed", w.ID, requestID)
	respond(rw, http.StatusOK, map[string]any{"model": cur.Model, "session_id": cur.SessionID, "request_id": requestID, "role": "assistant", "message": answer, "status": "completed"})
}
