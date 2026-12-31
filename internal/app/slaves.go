package app

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/coder/websocket"
	"github.com/tolatolatop/devport/internal/deploy"
	"github.com/tolatolatop/devport/internal/slave"
)

type slaveView struct {
	slaveRecord
	allocation
	Online    bool            `json:"online"`
	Busy      bool            `json:"busy"`
	LastSeen  int64           `json:"last_seen"`
	Resources slave.Resources `json:"resources"`
}

func (a *App) slaveList() []slaveView {
	used := a.allocations("")
	list := []slaveView{}
	for _, r := range a.slaveRecords() {
		n, busy := a.fleet.get(r.Name)
		list = append(list, slaveView{slaveRecord: r, allocation: used[r.Name], Online: n.online(), Busy: busy, LastSeen: n.seen, Resources: n.resources})
	}
	return list
}

func (a *App) slaveRoutes() {
	a.get("slaves", func(i Identity, w http.ResponseWriter, r *http.Request) any {
		must(i.Admin)
		return a.slaveList()
	})
	a.get("slaves/watch", a.watchSlaves)
	a.mux.HandleFunc("GET /api/slaves/{name}/{op}", func(w http.ResponseWriter, r *http.Request) {
		found(r.PathValue("op") == "verify" || r.PathValue("op") == "connect")
		a.slaveConnect(w, r)
	})
	a.mux.HandleFunc("POST /api/slaves", a.enrollSlave)
	a.mux.HandleFunc("POST /api/slaves/{name}/rotate", a.rotateSlave)
	a.mux.HandleFunc("POST /api/slaves/{name}/deploy", a.deploySlave)
	a.mux.HandleFunc("POST /api/slaves/{name}/uninstall", a.removeSlave)
	a.mux.HandleFunc("DELETE /api/slaves/{name}", a.removeSlave)
	a.mutate("PATCH", "slaves/{name}", func(q query, i Identity, r *http.Request) any {
		must(i.Admin)
		rec, ok := q.slaveRecord(r.PathValue("name"))
		found(ok)
		in := read[struct{ Draining *bool }](r)
		valid(in.Draining != nil, "请指定是否暂停分配")
		rec.Draining = *in.Draining
		q.exec("UPDATE slaves SET data=? WHERE name=?", encode(rec), rec.Name)
		q.event(i, "slave.draining", rec.Name, encode(rec.Draining))
		return rec
	})
}

func (a *App) watchSlaves(i Identity, w http.ResponseWriter, r *http.Request) any {
	must(i.Admin)
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return nil
	}
	defer ws.CloseNow()
	ctx := ws.CloseRead(r.Context())
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		user, ok := a.session(i.Session, i.Org.Name, i.IP)
		if !ok || !user.Admin {
			return nil
		}
		data := encode(a.slaveList())
		write, cancel := context.WithTimeout(ctx, 3*time.Second)
		err = ws.Write(write, websocket.MessageText, []byte(data))
		cancel()
		if err != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-a.ctx.Done():
			return nil
		case <-tick.C:
		}
	}
}

func (a *App) slaveAdmin(r *http.Request) Identity {
	i := a.identity(a.query, r)
	must(i.Admin)
	require(slave.SecureOrigin(a.cfg.URL), 403, "请通过 HTTPS 或本机回环地址管理节点凭据")
	return i
}

func (a *App) slaveConfig(name string) slave.Config {
	valid(slave.ValidName(name), "节点名需为小写字母开头的 1–40 个小写字母、数字或连字符，保留 local 和 auto")
	return slave.Config{Master: a.cfg.URL.String(), Instance: a.Instance, Name: name, Token: random(32)}
}

func (a *App) enrollSlave(w http.ResponseWriter, r *http.Request) {
	i := a.slaveAdmin(r)
	in := read[struct{ Name string }](r)
	cfg := a.slaveConfig(in.Name)
	defer a.fleet.reserve(cfg.Name)()
	a.write(func(q query) {
		_, exists := q.slaveRecord(cfg.Name)
		require(!exists, 409, "节点名已存在")
		rec := slaveRecord{Name: cfg.Name, Created: now()}
		q.exec("INSERT INTO slaves(name,token_hash,pending_hash,data) VALUES(?,?,'',?)", rec.Name, digest(cfg.Token), encode(rec))
		q.event(i, "slave.enroll", rec.Name, "")
	})
	// The only response containing this token. Store the returned JSON as a
	// mode-0600 config on the VM when SSH installation is not available.
	respond(w, 201, cfg)
}

// A lost manual config must be recoverable without deleting workspaces or
// leaving a stolen token valid. The replacement is shown exactly once.
func (a *App) rotateSlave(w http.ResponseWriter, r *http.Request) {
	i := a.slaveAdmin(r)
	cfg := a.slaveConfig(r.PathValue("name"))
	valid(read[struct{ Confirm string }](r).Confirm == cfg.Name, "请准确输入节点名")
	defer a.fleet.reserve(cfg.Name)()
	a.write(func(q query) {
		rec, ok := q.slaveRecord(cfg.Name)
		found(ok)
		require(rec.SSH == nil, 409, "通过 SSH 重新部署可更新此节点的凭据")
		q.exec("UPDATE slaves SET token_hash=?,pending_hash='' WHERE name=?", digest(cfg.Token), cfg.Name)
		q.event(i, "slave.rotate", cfg.Name, "")
	})
	a.fleet.revoke(cfg.Name, "")
	respond(w, 200, cfg)
}

func (a *App) deploySlave(w http.ResponseWriter, r *http.Request) {
	i := a.slaveAdmin(r)
	cfg := a.slaveConfig(r.PathValue("name"))
	in := read[struct {
		deploy.Target
		deploy.Credentials
	}](r)
	defer a.fleet.reserve(cfg.Name)()
	auth, err := in.Auth()
	if err != nil {
		fail(400, err.Error())
	}
	hash := digest(cfg.Token)
	var current, previous string
	var existed bool
	a.write(func(q query) {
		old, exists := q.slaveRecord(cfg.Name)
		if exists {
			require(old.SSH != nil, 409, "手动注册的节点不支持 SSH 覆盖")
			if in.Target == (deploy.Target{}) {
				in.Target = *old.SSH
			}
		}
		if in.Port == 0 {
			in.Port = 22
		}
		in.Host = strings.ToLower(in.Host)
		valid(in.Target.Valid(), "请检查目标主机、SSH 端口、用户和 SHA256 主机指纹")
		for _, other := range q.slaveRecords() {
			if other.Name != cfg.Name && other.SSH != nil {
				require(other.SSH.Host != in.Host || other.SSH.Port != in.Port, 409, "该 SSH 地址已绑定到其他节点")
			}
		}
		if exists {
			require(*old.SSH == in.Target, 409, "重新部署必须使用已绑定的主机和指纹")
			existed = q.one("SELECT token_hash,pending_hash FROM slaves WHERE name=?", cfg.Name).into(&current, &previous)
			q.exec("UPDATE slaves SET pending_hash=? WHERE name=?", hash, cfg.Name)
		} else {
			rec := slaveRecord{Name: cfg.Name, SSH: &in.Target, Created: now()}
			q.exec("INSERT INTO slaves(name,token_hash,pending_hash,data) VALUES(?,'',?,?)", rec.Name, hash, encode(rec))
		}
		q.event(i, "slave.deploy.request", cfg.Name, in.Host)
	})
	a.diagnose("info", "SSH", "%s · 开始部署 · %s:%d", cfg.Name, in.Host, in.Port)
	if err := deploy.Run(r.Context(), in.Target, auth, cfg, false); err != nil {
		a.diagnose("error", "SSH", "%s · 部署未完成 · %s", cfg.Name, err)
		if errors.Is(err, deploy.ErrUnconfirmed) {
			// Do not strand a VM that installed the new key before losing
			// SSH. A first valid report still promotes its pending hash.
			a.event(i, "slave.deploy.unconfirmed", cfg.Name, err.Error())
			fail(502, err.Error())
		}
		a.write(func(q query) {
			// The new service may have reported once before systemd rolled
			// it back. Restore both slots even if that promoted the new key.
			if existed {
				q.exec("UPDATE slaves SET token_hash=?,pending_hash=? WHERE name=? AND (pending_hash=? OR token_hash=?)", current, previous, cfg.Name, hash, hash)
			} else {
				q.exec("DELETE FROM slaves WHERE name=? AND (pending_hash=? OR token_hash=?)", cfg.Name, hash, hash)
			}
			q.event(i, "slave.deploy.failed", cfg.Name, err.Error())
		})
		a.fleet.revoke(cfg.Name, hash)
		fail(502, err.Error())
	}
	a.event(i, "slave.deploy", cfg.Name, in.Host)
	ctx, cancel := context.WithTimeout(r.Context(), 15*time.Second)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		if n, _ := a.fleet.get(cfg.Name); n.online() && match(n.hash, hash) {
			a.diagnose("info", "SSH", "%s · 部署完成，节点已上线", cfg.Name)
			respond(w, 200, map[string]any{"name": cfg.Name, "online": true, "resources": n.resources})
			return
		}
		select {
		case <-ctx.Done():
			a.diagnose("warn", "SSH", "%s · 部署完成，尚未收到节点上线报告", cfg.Name)
			respond(w, 202, map[string]any{"name": cfg.Name, "online": false})
			return
		case <-tick.C:
		}
	}
}

func (a *App) removeSlave(w http.ResponseWriter, r *http.Request) {
	i := a.slaveAdmin(r)
	name := r.PathValue("name")
	in := read[struct {
		Confirm string
		deploy.Credentials
	}](r)
	valid(slave.ValidName(name) && name == in.Confirm, "请准确输入节点名")
	defer a.fleet.reserve(name)()
	var rec slaveRecord
	uninstall := r.Method == "POST"
	a.write(func(q query) {
		var ok bool
		rec, ok = q.slaveRecord(name)
		found(ok)
		require(q.allocations("")[name].Workspaces == 0, 409, "节点仍绑定工作区（包括已停止和预构建资源），请先处理这些工作区")
		if uninstall {
			require(rec.SSH != nil, 409, "手动安装的节点请在虚拟机卸载后移除登记")
			q.event(i, "slave.uninstall.request", name, rec.SSH.Host)
		}
	})
	action := "slave.remove"
	if uninstall {
		auth, err := in.Auth()
		if err != nil {
			fail(400, err.Error())
		}
		if err := deploy.Run(r.Context(), *rec.SSH, auth, slave.Config{Instance: a.Instance, Name: name}, true); err != nil {
			a.diagnose("error", "SSH", "%s · 卸载失败 · %s", name, err)
			a.event(i, "slave.uninstall.failed", name, err.Error())
			fail(502, err.Error())
		}
		a.diagnose("info", "SSH", "%s · 卸载完成", name)
		action = "slave.uninstall"
	}
	a.write(func(q query) {
		q.exec("DELETE FROM slaves WHERE name=?", name)
		q.event(i, action, name, "")
	})
	a.fleet.revoke(name, "")
	respond(w, 200, true)
}
