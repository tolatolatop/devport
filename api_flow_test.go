package main

import (
	"os"
	"strings"
	"testing"

	"github.com/tolatolatop/devport/internal/slave"
)

// Both modes use real HTTP requests, account authentication, Docker, and the
// DSH Web profile. Only make api-live can contact the paid model service.
func TestAPIFlow(t *testing.T) {
	mode := os.Getenv("DP_TEST_API")
	if mode != "offline" && mode != "live" {
		t.Skip("use make api-test or make api-live")
	}
	const model = "deepseek-flash"
	expected := "DEVPORT_OK_" + strings.ToUpper(random(4))
	question := "只回复以下字符串，不要使用标点、引号、解释或工具。" + expected
	key := random(24)
	if mode == "live" {
		key = readFlowKey(t)
	}
	adminPass := random(20)
	f := startFlow(t, mode, adminPass, key, question, expected)
	t.Log("1/7 GET /healthz 200 · 新建独立服务，模式", mode)

	// Bootstrap the site. Only the admin prepares the template and invite.
	admin := f.login("admin", adminPass)
	master := mode == "offline" && os.Getenv("DP_TEST_MASTER") == "1"
	if master {
		var cfg slave.Config
		decodeFlow(t, f.call(admin, "POST", "/api/slaves", object{"name": "flow-vm"}, 201), &cfg)
		runAgent(t, cfg)
		awaitCluster(t, "API flow VM", func() bool {
			var nodes []slaveView
			decodeFlow(t, f.call(admin, "GET", "/api/slaves", nil, 200), &nodes)
			return len(nodes) == 1 && nodes[0].Online && nodes[0].Resources.Docker
		})
	}
	const email = "flow@example.test"
	invitation := f.call(admin, "POST", "/api/invitations", object{"email": email}, 200)
	var invite struct{ Invite string }
	decodeFlow(t, invitation, &invite)
	var bootstrap struct{ Org Organization }
	decodeFlow(t, f.call(admin, "GET", "/api/organization", nil, 200), &bootstrap)
	template := bootstrap.Org.Templates["dsh-test"]
	template.Name, template.Version, template.ModelAPI, template.Network = "dsh-chat", 0, true, false
	f.call(admin, "PUT", "/api/templates/dsh-chat", template, 200)
	f.call(admin, "POST", "/api/logout", nil, 200)

	// The rest of the flow has only a new developer's credentials.
	password := random(20)
	var signup struct {
		User User
		Org  string
	}
	decodeFlow(t, f.call("", "POST", "/api/register", object{"invite": invite.Invite, "name": "flow", "email": email, "password": password}, 201), &signup)
	if signup.User.Admin || signup.User.Name != "flow" || signup.Org != defaultOrg {
		t.Fatal("unexpected registration role or organization")
	}
	t.Log("2/7 POST /api/register 201 · 用户自行注册，邀请已消费")
	user := f.login("flow", password)
	t.Cleanup(func() { f.call(user, "POST", "/api/logout", nil, 200) })
	var view struct{ Org Organization }
	decodeFlow(t, f.call(user, "GET", "/api/organization", nil, 200), &view)
	if view.Org.Members["flow"].Role != "developer" {
		t.Fatal("expected developer")
	}
	t.Log("3/7 POST /api/login 200 · 普通用户登录")

	var w Workspace
	decodeFlow(t, f.call(user, "POST", "/api/workspaces", object{"name": "api-flow", "template": "dsh-chat"}, 200), &w)
	if !idPattern.MatchString(w.ID) || w.Owner != "flow" || w.Name != "api-flow" || master && w.Slave != "flow-vm" {
		t.Fatal("unexpected workspace ownership")
	}
	base := "/api/workspaces/" + w.ID
	t.Cleanup(func() { f.cleanupWorkspace(user, base, w.Name) })
	running := f.wait(user, base, "running")
	if running.Template.Network || !running.Template.ModelAPI || running.Template.Kind != "dsh" {
		t.Fatal("expected an isolated DSH workspace")
	}
	t.Log("4/7 POST /api/workspaces 200 · starting → running，Docker 网络为 none")

	var cfg, checkCfg modelSession
	decodeFlow(t, f.call(user, "PUT", base+"/model", object{"model": model, "api_key": key}, 200), &cfg)
	if !cfg.Configured || cfg.Model != model || cfg.SessionID == "" || cfg.Expires <= now() {
		t.Fatal("model selection missing")
	}
	decodeFlow(t, f.call(user, "GET", base+"/model", nil, 200), &checkCfg)
	if !checkCfg.Configured || checkCfg.SessionID != cfg.SessionID || checkCfg.Model != model || checkCfg.Expires != cfg.Expires {
		t.Fatal("model selection not retained")
	}
	t.Log("5/7 PUT /model 200 · DeepSeek Harness 已选中", model)

	var reply struct {
		Role, Model, Message, Status string
		SessionID                    string `json:"session_id"`
		RequestID                    string `json:"request_id"`
	}
	decodeFlow(t, f.call(user, "POST", base+"/messages", object{"message": question}, 200), &reply)
	if reply.Status != "completed" || reply.Role != "assistant" || reply.Model != model || reply.SessionID != cfg.SessionID || reply.RequestID == "" || strings.TrimSpace(reply.Message) != expected {
		t.Fatal("response did not match the submitted session and random challenge")
	}
	t.Logf("6/7 POST /messages 200 · assistant 返回 %s，Harness 回合已完成", expected)
	f.call(user, "POST", base+"/stop", nil, 200)
	f.wait(user, base, "stopped")
	f.call(user, "POST", base+"/messages", object{"message": "after stop"}, 409)
	t.Log("7/7 POST /stop 200 · stopping → stopped，停止后发消息返回 409")
}
