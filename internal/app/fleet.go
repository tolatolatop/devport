package app

import (
	"context"
	"database/sql"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/tolatolatop/devport/internal/deploy"
	"github.com/tolatolatop/devport/internal/engine"
	"github.com/tolatolatop/devport/internal/slave"
)

// Only this public record and hashes of credentials survive master restarts.
// Liveness always requires a fresh report on an authenticated connection.
type slaveRecord struct {
	Name     string         `json:"name"`
	SSH      *deploy.Target `json:"ssh,omitempty"`
	Created  int64          `json:"created"`
	Draining bool           `json:"draining"`
}

func (q query) slaveRecords() []slaveRecord {
	return objects[slaveRecord](q, "SELECT data FROM slaves ORDER BY name")
}

func (q query) slaveRecord(name string) (slaveRecord, bool) {
	var raw string
	if !q.one("SELECT data FROM slaves WHERE name=?", name).into(&raw) {
		return slaveRecord{}, false
	}
	return parse[slaveRecord](raw), true
}

type liveSlave struct {
	client    *slave.Client
	hash      string
	seen      int64
	resources slave.Resources
}

func (s liveSlave) online() bool {
	return s.client != nil && s.client.Connected() && s.seen >= now()-25
}

type fleet struct {
	mu         sync.RWMutex
	nodes      map[string]liveSlave
	operations map[string]bool
	closed     bool
}

func newFleet() *fleet {
	return &fleet{nodes: map[string]liveSlave{}, operations: map[string]bool{}}
}

func (f *fleet) get(name string) (liveSlave, bool) {
	f.mu.RLock()
	defer f.mu.RUnlock()
	return f.nodes[name], f.operations[name]
}

// Serialize provisioning per name. No network I/O inside a DB transaction or
// while holding the fleet mutex. An uninstalling VM cannot receive new work.
func (f *fleet) reserve(name string) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	require(!f.operations[name], 409, "该节点已有操作在执行")
	require(len(f.operations) < 8, 429, "并发部署较多，请稍后重试")
	f.operations[name] = true
	return func() {
		f.mu.Lock()
		delete(f.operations, name)
		f.mu.Unlock()
	}
}

func (f *fleet) attach(name string, s liveSlave) (*slave.Client, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	old := f.nodes[name]
	if f.closed || old.online() && old.hash == s.hash {
		return nil, false
	}
	f.nodes[name] = s
	return old.client, true
}

func (f *fleet) report(name string, c *slave.Client, r slave.Resources) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.nodes[name]
	if s.client == c {
		s.seen, s.resources = now(), r
		f.nodes[name] = s
	}
}

func (f *fleet) detach(name string, c *slave.Client) {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := f.nodes[name]
	if s.client == c {
		s.client = nil
		f.nodes[name] = s
	}
}

// On rollback, revoke only the provisional session. A healthy old process
// might already have reconnected before the SSH command returned.
func (f *fleet) revoke(name, hash string) {
	f.mu.Lock()
	old := f.nodes[name]
	if hash != "" && old.hash != hash {
		f.mu.Unlock()
		return
	}
	delete(f.nodes, name)
	f.mu.Unlock()
	if old.client != nil {
		old.client.Close()
	}
}

func (f *fleet) close() {
	f.mu.Lock()
	f.closed = true
	nodes := f.nodes
	f.nodes = map[string]liveSlave{}
	f.mu.Unlock()
	for _, s := range nodes {
		if s.client != nil {
			s.client.Close()
		}
	}
}

func (q query) slaveAuth(name, hash string) (allowed, pending bool) {
	var current, next string
	if !q.one("SELECT token_hash,pending_hash FROM slaves WHERE name=?", name).into(&current, &next) {
		return false, false
	}
	pending = match(hash, next)
	return match(hash, current) || pending, pending
}

func (a *App) slaveConnect(w http.ResponseWriter, r *http.Request) {
	name, token := r.PathValue("name"), bearer(r)
	require(slave.SecureOrigin(a.cfg.URL), 403, "计算节点连接需要 HTTPS 或本机回环地址")
	require(slave.ValidName(name), 401, "节点身份无效")
	if len(token) != 64 || !match(a.Instance, r.Header.Get("X-DevPort-Instance")) {
		a.diagnose("warn", "节点", "%s · %s · 凭据格式或集群标识不匹配", name, remote(r))
		fail(401, "节点身份无效")
	}
	hash := digest(token)
	allowed, _ := a.slaveAuth(name, hash)
	if !allowed {
		a.diagnose("warn", "节点", "%s · %s · 节点未登记或令牌不匹配", name, remote(r))
		fail(401, "节点身份无效")
	}
	if r.PathValue("op") == "verify" {
		a.diagnose("info", "节点", "%s · %s · 身份验证通过", name, remote(r))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Header.Get("Sec-WebSocket-Protocol") != slave.Protocol {
		a.diagnose("warn", "节点", "%s · 协议版本不兼容，要求 %s", name, slave.Protocol)
		fail(400, "节点协议版本不兼容")
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{slave.Protocol}})
	if err != nil {
		a.diagnose("warn", "节点", "%s · WebSocket 升级失败，请检查代理", name)
		return
	}
	defer ws.CloseNow()
	if r.Header.Get("X-DevPort-Probe") == "1" {
		a.diagnose("info", "节点", "%s · WebSocket 预检通过", name)
		return
	}
	c, err := slave.NewClient(r.Context(), ws)
	if err != nil {
		a.diagnose("error", "节点", "%s · WebSocket 会话初始化失败", name)
		return
	}
	defer c.Close()
	defer a.fleet.detach(name, c)
	// Probe before replacing a healthy session. A new deployment's token
	// supersedes the old one only once its agent can answer over WebSocket.
	tick := time.NewTicker(10 * time.Second)
	defer tick.Stop()
	first := true
	var docker bool
	for {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		report, err := c.Report(ctx)
		cancel()
		if err != nil {
			a.diagnose("warn", "节点", "%s · 获取资源报告失败 · %T", name, err)
			return
		}
		if first || docker != report.Docker {
			docker = report.Docker
			level, status := "info", "正常"
			if !docker {
				level, status = "warn", "不可用"
			}
			a.diagnose(level, "节点", "%s · Docker %s · CPU %d 核 · 可用内存 %d/%d MB · 可用磁盘 %d MB", name, status, report.CPU, report.AvailableMB, report.MemoryMB, report.DiskFreeMB)
		}
		if first {
			var old *slave.Client
			var attached bool
			a.write(func(q query) {
				valid, pending := q.slaveAuth(name, hash)
				if !valid {
					return
				}
				if pending {
					q.exec("UPDATE slaves SET token_hash=?,pending_hash='' WHERE name=?", hash, name)
				}
				old, attached = a.fleet.attach(name, liveSlave{client: c, hash: hash, seen: now(), resources: report})
			})
			if !attached {
				return
			}
			if old != nil {
				old.Close()
			}
			a.diagnose("info", "节点", "%s · %s · 已上线 · 替换旧连接 %t", name, remote(r), old != nil)
			defer a.diagnose("warn", "节点", "%s · %s · WebSocket 连接结束", name, remote(r))
			first = false
			a.signal()
		} else {
			a.fleet.report(name, c, report)
		}
		select {
		case <-r.Context().Done():
			return
		case <-a.ctx.Done():
			return
		case <-c.Done():
			return
		case <-tick.C:
		}
	}
}

type allocation struct {
	Workspaces int `json:"workspaces"`
	CPU        int `json:"reserved_cpu"`
	Memory     int `json:"reserved_memory_mb"`
}

// Placement is immutable. Only a new build may change its reservation.
func (q query) bindSlave(w Workspace) {
	if q.exec("UPDATE slave_assignments SET cpu=?, memory_mb=? WHERE workspace=? AND slave_name=?",
		w.Template.CPU, w.Template.Memory, w.ID, w.Slave) == 0 {
		q.exec("INSERT INTO slave_assignments(workspace,slave_name,cpu,memory_mb) VALUES(?,?,?,?)",
			w.ID, w.Slave, w.Template.CPU, w.Template.Memory)
	}
}

// Count across all organizations. Stopped workspaces keep the foreign key
// (their volumes are local to this VM) but release their compute reservation.
func (q query) allocations(except string) map[string]allocation {
	totals := make(map[string]allocation)
	q.each(`SELECT a.slave_name, COUNT(*),
		SUM(CASE WHEN w.status IN ('stopped','dormant') THEN 0 ELSE a.cpu END),
		SUM(CASE WHEN w.status IN ('stopped','dormant') THEN 0 ELSE a.memory_mb END)
		FROM slave_assignments a JOIN workspaces w ON w.id=a.workspace
		WHERE a.workspace<>? GROUP BY a.slave_name`, []any{except}, func(row *sql.Rows) {
		var name string
		var v allocation
		check(row.Scan(&name, &v.Workspaces, &v.CPU, &v.Memory))
		totals[name] = v
	})
	return totals
}

func (a *App) regionName(name string) string {
	// Built-in templates use "local" in standalone databases. Only NEW
	// workspaces can use that default for automatic placement on a master.
	if a.fleet != nil && name == "local" {
		return "auto"
	}
	return name
}

func (a *App) validRegion(q query, name string) bool {
	if a.fleet == nil {
		return a.engines[name] != nil
	}
	if name == "auto" {
		return true
	}
	_, ok := q.slaveRecord(name)
	return ok
}

func (a *App) place(q query, w *Workspace, fresh bool) string {
	if a.fleet == nil {
		if w.Slave != "" {
			return "此工作区只可在原 master 集群启动"
		}
		return ""
	}
	if !fresh && w.Slave == "" {
		return "单机工作区没有绑定计算节点，请使用原部署"
	}
	w.Template.Region = a.regionName(w.Template.Region)
	totals := q.allocations(w.ID)
	choice := ""
	var best float64
	for _, r := range q.slaveRecords() {
		if w.Slave != "" && w.Slave != r.Name || w.Template.Region != "auto" && w.Template.Region != r.Name {
			continue
		}
		n, busy := a.fleet.get(r.Name)
		if busy || fresh && r.Draining || !n.online() || !n.resources.Docker {
			continue
		}
		used := totals[r.Name]
		cpu, mem := used.CPU+w.Template.CPU, used.Memory+w.Template.Memory
		if cpu > n.resources.CPU || mem > n.resources.MemoryMB {
			continue
		}
		load := max(float64(cpu)/float64(n.resources.CPU), float64(mem)/float64(n.resources.MemoryMB))
		if choice == "" || load < best {
			choice, best = r.Name, load
		}
	}
	if choice == "" {
		if fresh && w.Slave != "" {
			return "指定的计算节点暂不可用，请检查是否暂停分配、Docker 状态和可用资源"
		}
		if w.Slave != "" {
			return "原计算节点离线、维护中或资源不足，工作区不会迁移"
		}
		return "没有可用计算节点，请检查节点连接、Docker 和剩余 CPU、内存"
	}
	w.Slave = choice
	return ""
}

func (a *App) backend(w Workspace) engine.Runtime {
	if w.Slave != "" {
		if a.fleet != nil {
			s, _ := a.fleet.get(w.Slave)
			if s.online() {
				return s.client
			}
		}
		return nil
	}
	if e := a.engines[w.Template.Region]; e != nil {
		return e
	}
	return nil
}

func (a *App) requireBackend(w Workspace) engine.Runtime {
	e := a.backend(w)
	require(e != nil, 503, "工作区所在节点暂时不可用")
	return e
}
