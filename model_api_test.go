package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestWorkspaceModelScope(t *testing.T) {
	f := setup(t)
	owner := f.user("chat-owner", "developer")
	guest := f.user("collaborator", "developer")
	o, _ := f.a.org(defaultOrg)
	alpine := o.Templates["alpine"]
	alpine.ModelAPI = true
	f.call(f.admin, "PUT", "templates/alpine", alpine, 400)
	work := func(name string) Workspace {
		return f.running(parse[Workspace](f.call(owner, "POST", "workspaces", obj{"name": name, "template": "dsh-test"}, 200)))
	}
	disabled := work("disabled")
	tmpl := o.Templates["dsh-test"]
	tmpl.ModelAPI = true
	f.call(f.admin, "PUT", "templates/dsh-test", tmpl, 200)
	f.call(owner, "GET", "workspaces/"+disabled.ID+"/model", nil, 403)
	w := work("enabled")
	base := "workspaces/" + w.ID
	model, messages := base+"/model", base+"/messages"
	f.call("", "GET", model, nil, 401)
	f.call(guest, "GET", model, nil, 404)
	f.call(f.admin, "GET", model, nil, 403)
	f.call(owner, "HEAD", model, nil, 200)
	f.call(owner, "GET", model, nil, 200)
	f.call(owner, "POST", messages, obj{"message": "hello"}, 409)
	f.call(owner, "POST", messages, obj{"message": " "}, 400)
	f.call(owner, "POST", messages, obj{"message": strings.Repeat("a", 8193)}, 400)
	const choice = "deepseek-flash"
	secret := random(24)
	f.call(owner, "PUT", model, obj{"model": "another", "api_key": secret}, 400)
	f.call(owner, "PUT", model, obj{"model": choice, "api_key": "too short"}, 400)
	f.call(owner, "PUT", model, obj{"model": choice, "api_key": secret + "\r\n"}, 400)
	f.call(owner, "PUT", model, obj{"model": choice, "api_key": secret, "base_url": "https://invalid.example"}, 400)
	local := f.a.cfg.URL
	f.a.cfg.URL = parseURL("http://dev.example.test")
	f.call(owner, "PUT", model, obj{"model": choice, "api_key": secret}, 403)
	f.a.cfg.URL = local

	// Use an in-memory model without connecting to Docker in the unit suite.
	g := f.a.gateway(w)
	s := &modelSession{Configured: true, Model: choice, SessionID: "private", key: secret, login: digest(owner), Expires: now() + 120, history: []chatLine{{"user", "private text"}}}
	g.chat.Store(s)
	out := f.call(owner, "GET", model, nil, 200)
	if !parse[modelSession](out).Configured || strings.Contains(out, secret) || strings.Contains(out, "private text") {
		t.Fatal("missing model or leaked model credentials or history")
	}
	other := f.a.issue(w.Owner, 3600, "CLI")
	if parse[modelSession](f.call(other, "GET", model, nil, 200)).Configured {
		t.Fatal("different login could see the configured model")
	}
	f.call(other, "POST", messages, obj{"message": "hello"}, 409)
	f.call(other, "POST", "logout", nil, 200)
	if g.chat.Load() != s {
		t.Fatal("other login removed the model")
	}
	g.chatMu.Lock()
	f.call(owner, "POST", messages, obj{"message": "hello"}, 409)
	g.chatMu.Unlock()
	s.Expires = now()
	f.call(owner, "POST", messages, obj{"message": "hello"}, 409)
	if parse[modelSession](f.call(owner, "GET", model, nil, 200)).Configured {
		t.Fatal("expired model visible")
	}
	s.Expires = now() + 120
	f.call(owner, "PATCH", base, obj{"shares": obj{"collaborator": "connect"}}, 200)
	f.call(owner, "POST", messages, obj{"message": "hello"}, 403)
	f.call(guest, "POST", messages, obj{"message": "hello"}, 403)
	f.call(guest, "DELETE", model, nil, 403)
	f.call(owner, "PATCH", base, obj{"shares": obj{}}, 200)
	policy := o.Policy
	policy.NoShell = true
	f.call(f.admin, "PUT", "policy", policy, 200)
	f.call(owner, "GET", model, nil, 403)
	policy.NoShell = false
	policy.BrowserOnly = true
	f.call(f.admin, "PUT", "policy", policy, 200)
	f.call(owner, "GET", model, nil, 403)
	f.call(f.admin, "PUT", "policy", o.Policy, 200)
	f.call(owner, "DELETE", model, nil, 200)
	if g.chat.Load() != nil {
		t.Fatal("model was not cleared")
	}
	g.chat.Store(s)
	f.call(owner, "POST", "logout", nil, 200)
	if g.chat.Load() != nil {
		t.Fatal("logout kept the model")
	}
	owner = f.a.issue(w.Owner, 3600, "CLI")
	tmpl.ModelAPI = false
	tmpl.Version++
	f.call(f.admin, "PUT", "templates/dsh-test", tmpl, 200)
	f.call(owner, "GET", model, nil, 403)
	g.chat.Store(s)
	f.a.drop(w.ID)
	if g.chat.Load() != nil {
		t.Fatal("gateway kept a secret after being dropped")
	}
	f.call(owner, "POST", base+"/stop", nil, 200)
	f.call(owner, "GET", model, nil, 409)
}

func wantModelFailure(t *testing.T, code int, secret string, fn func()) {
	t.Helper()
	defer func() {
		e, ok := recover().(apiError)
		if !ok || e.Code != code || strings.Contains(e.Message, secret) {
			t.Fatalf("expected a sanitized failure with HTTP %d", code)
		}
	}()
	fn()
}

func TestModelProviderErrors(t *testing.T) {
	secret := random(24)
	s := &modelSession{key: secret, Model: "deepseek-flash"}
	for _, tc := range []struct {
		status, want int
		body         string
	}{
		{401, 502, secret}, {403, 502, secret}, {402, 502, secret}, {429, 429, secret}, {307, 502, secret}, {500, 502, secret},
		{200, 502, "not-json"},
		{200, 502, `{"choices":[{"message":{"role":"assistant","content":"partial"},"finish_reason":"length"}]}`},
		{200, 502, `{"choices":[{"message":{"role":"assistant","content":"` + secret + `"},"finish_reason":"stop"}]}`},
	} {
		calls := 0
		a := App{modelTransport: modelRoundTrip(func(r *http.Request) (*http.Response, error) {
			calls++
			if r.URL.String() != deepSeekURL || r.Header.Get("Authorization") != "Bearer "+secret {
				t.Error("unexpected destination or authorization")
			}
			return &http.Response{StatusCode: tc.status, Header: http.Header{"Location": []string{"https://other.example.test"}}, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		wantModelFailure(t, tc.want, secret, func() { a.complete(context.Background(), s, "hello") })
		if calls != 1 {
			t.Fatal("unexpected redirect or retry")
		}
	}
}

func TestModelRelayRequest(t *testing.T) {
	body := `{"model":"deepseek-flash","stream":true,"messages":[{"role":"system","content":"system"},{"role":"user","content":"hello"}]}`
	wire := fmt.Sprintf("POST /v1/chat/completions HTTP/1.1\r\nHost: 127.0.0.1:31809\r\nContent-Length: %d\r\n\r\n%s", len(body), body)
	check := func(req, model, text string) bool { return acceptsTurn(strings.NewReader(req), model, text) }
	const model = "deepseek-flash"
	if !check(wire, model, "hello") || check(wire, model, "system") || check(wire, "other", "hello") || check(strings.Replace(wire, "31809", "31909", 1), model, "hello") || check(strings.Replace(wire, "POST", "GET", 1), model, "hello") {
		t.Fatal("unexpected DSH request accepted, or valid request rejected")
	}
}

func TestModelSessionPage(t *testing.T) {
	const model = "deepseek-flash"
	page := func(raw string) sessionPage {
		var p sessionPage
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	raw := `{"records":[
		{"event":{"type":"user/message","data":{"source":{"kind":"user","rpcId":"prior"}}}},
		{"event":{"type":"assistant/message","data":{"message":{"source":{"provider":"devport","model":"deepseek-flash"},"content":[{"type":"text","text":"prior reply"}]}}}},
		{"event":{"type":"turn/end","data":{"reason":{"kind":"completed"}}}},
		{"event":{"type":"user/message","data":{"source":{"kind":"user","rpcId":"current"}}}},
		{"event":{"type":"user/message","data":{"source":{"kind":"runtime-context"}}}},
		{"event":{"type":"user/message","data":{"source":{"kind":"time-context"}}}},
		{"event":{"type":"unrelated","data":{"reason":"another shape"}}},
		{"event":{"type":"assistant/message","data":{"message":{"source":{"provider":"devport","model":"deepseek-flash"},"content":[{"type":"thinking","text":"ignore"},{"type":"text","text":"a"},{"type":"text","text":"b"}]}}}},
		{"event":{"type":"turn/end","data":{"reason":{"kind":"completed"}}}}
	]}`
	if v, ok := page(raw).answer("current", model); !ok || v != "ab" {
		t.Fatal("wrong completed turn")
	}
	if _, ok := page(raw).answer("missing", model); ok {
		t.Fatal("wrong request ID accepted")
	}
	if _, ok := page(strings.Replace(raw, `"rpcId":"current"`, `"unknown":true`, 1)).answer("current", model); ok {
		t.Fatal("unattributed turn accepted")
	}
	for _, invalid := range []string{strings.ReplaceAll(raw, "completed", "failed"), strings.ReplaceAll(raw, "devport", "other"), strings.ReplaceAll(raw, model, "other")} {
		wantModelFailure(t, 502, "private", func() { page(invalid).answer("current", model) })
	}
}
