package main

import (
	"fmt"
	"github.com/robfig/cron/v3"
	"net/mail"
	"regexp"
	"slices"
	"strings"
	"time"
)

const defaultImage = "runzhliu/deepseek-harness:0.2.1-rc.2-r1"
const defaultOrg = "default"
const (
	create    = "workspace.create"
	manage    = "workspace.manage"
	connect   = "workspace.connect"
	templates = "template.manage"
	members   = "member.manage"
	audit     = "audit.read"
	policy    = "policy.manage"
	insights  = "insights.read"
)

var permissions = []string{create, manage, connect, templates, members, audit, policy, insights}
var standard = map[string][]string{
	"admin": permissions, "developer": {create}, "auditor": {audit, insights}, "operator": {create, manage, insights},
}

type User struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Admin    bool   `json:"admin"`
	Disabled bool   `json:"disabled"`
	Source   string `json:"source"`
	Created  int64  `json:"created"`
}
type Member struct {
	Role   string   `json:"role"`
	Groups []string `json:"groups"`
	Budget int      `json:"budget"` // 0 inherits the organization default
	Synced bool     `json:"synced,omitempty"`
}
type Group struct {
	Bonus     int    `json:"bonus"`
	Role      string `json:"role"`
	Directory string `json:"directory,omitempty"` // Non-empty for SCIM-managed membership.
}
type Policy struct {
	MaxMembers  int  `json:"max_members"`
	BrowserOnly bool `json:"browser_only"`
	NoPorts     bool `json:"no_ports"`

	Budget        int    `json:"budget"`
	UserBudget    int    `json:"user_budget"`
	MaxWorkspaces int    `json:"max_workspaces"`
	Idle          int    `json:"idle_minutes"`
	MaxRuntime    int    `json:"max_minutes"`
	Dormant       int    `json:"dormant_days"`
	DeleteAfter   int    `json:"delete_days"`
	QuietStart    int    `json:"quiet_start"`
	QuietEnd      int    `json:"quiet_end"`
	Zone          string `json:"zone"`
	NoShell       bool   `json:"no_shell"`
	NoSSH         bool   `json:"no_ssh"`
	NoShare       bool   `json:"no_share"`
	LogCommands   bool   `json:"log_commands"`
	RequireLatest bool   `json:"require_latest"`
}
type Organization struct {
	Name      string              `json:"name"`
	Title     string              `json:"title"`
	Members   map[string]Member   `json:"members"`
	Groups    map[string]Group    `json:"groups"`
	Roles     map[string][]string `json:"roles"`
	Policy    Policy              `json:"policy"`
	Templates map[string]Template `json:"templates"`
}
type Template struct {
	MaxRuntime    int      `json:"max_minutes"`
	Idle          int      `json:"idle_minutes"`
	StopSchedule  string   `json:"stop_schedule"`
	Weekdays      bool     `json:"weekdays_only"`
	NoAutostart   bool     `json:"no_autostart"`
	RequireLatest bool     `json:"require_latest"`
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Image         string   `json:"image"`
	Kind          string   `json:"kind"`
	Command       string   `json:"command"`
	Port          int      `json:"port"`
	CPU           int      `json:"cpu"`
	Memory        int      `json:"memory_mb"`
	Cost          int      `json:"cost"`
	Network       bool     `json:"network"`
	ModelAPI      bool     `json:"model_api,omitempty"`
	Groups        []string `json:"groups"`
	Region        string   `json:"region"`
	Warm          int      `json:"prebuilds"`
	Version       int      `json:"version"`
	Disabled      bool     `json:"disabled"`
}
type Workspace struct {
	ID        string            `json:"id"`
	Org       string            `json:"org"`
	Owner     string            `json:"owner"`
	Name      string            `json:"name"`
	Template  Template          `json:"template"`
	Slave     string            `json:"slave,omitempty"`
	Status    string            `json:"status"`
	Problem   string            `json:"error,omitempty"`
	Created   int64             `json:"created"`
	Changed   int64             `json:"changed"`
	Active    int64             `json:"active"`
	Started   int64             `json:"started"`
	TTL       int               `json:"ttl_minutes"`
	Schedule  string            `json:"schedule"`
	NextStart int64             `json:"next_start"`
	Shares    map[string]string `json:"shares"`
	Build     int               `json:"build"`
	Favorite  bool              `json:"favorite"`
	Latest    int               `json:"latest,omitempty"`
	Access    string            `json:"access,omitempty"`
}

func (w Workspace) reserved() bool {
	switch w.Status {
	case "running", "starting", "stopping", "deleting", "error":
		return true
	}
	return false
}
func (w Workspace) busy() bool {
	return w.Status == "starting" || w.Status == "stopping" || w.Status == "deleting"
}

type Event struct {
	ID     int64  `json:"id"`
	At     int64  `json:"at"`
	Org    string `json:"org"`
	Actor  string `json:"actor"`
	Action string `json:"action"`
	Target string `json:"target"`
	Detail string `json:"detail"`
	IP     string `json:"ip"`
}
type Identity struct {
	User
	Org     Organization
	Session string
	Method  string
	IP      string
	Expiry  int64
}

func (i Identity) can(p string) bool {
	if i.Admin {
		return true
	}
	m, ok := i.Org.Members[i.Name]
	if !ok {
		return false
	}
	has := func(role string) bool {
		return slices.Contains(standard[role], p) || slices.Contains(i.Org.Roles[role], p)
	}
	if has(m.Role) {
		return true
	}
	for _, g := range m.Groups {
		if has(i.Org.Groups[g].Role) {
			return true
		}
	}
	return false
}
func (i Identity) access(w Workspace) string {
	if w.Org != i.Org.Name || w.Owner == "" {
		return ""
	}
	if i.Name == w.Owner {
		return "owner"
	}
	if i.can(manage) && i.can(connect) {
		return "owner"
	}
	if !i.Org.Policy.NoShare && w.Shares[i.Name] == "connect" {
		return "connect"
	}
	if i.can(connect) {
		return "connect"
	}
	if i.can(manage) {
		return "manage"
	}
	if !i.Org.Policy.NoShare && w.Shares[i.Name] == "view" {
		return "view"
	}
	return ""
}
func (i Identity) allowed(t Template) bool {
	if i.can(templates) || len(t.Groups) == 0 {
		return true
	}
	for _, g := range i.Org.Members[i.Name].Groups {
		if slices.Contains(t.Groups, g) {
			return true
		}
	}
	return false
}
func (o Organization) budget(user string) int {
	m := o.Members[user]
	n := m.Budget
	if n == 0 {
		n = o.Policy.UserBudget
	}
	if n == 0 {
		return 0
	}
	for _, g := range m.Groups {
		n += o.Groups[g].Bonus
	}
	return n
}
func newOrg(name, title string) Organization {
	return Organization{Name: name, Title: title, Members: map[string]Member{}, Groups: map[string]Group{}, Roles: map[string][]string{},
		Policy: Policy{Zone: "Asia/Shanghai", UserBudget: 8, Budget: 64, MaxWorkspaces: 8, Idle: 120, Dormant: 14},
		Templates: map[string]Template{
			"dsh-test": {Name: "dsh-test", Kind: "dsh", Description: "DeepSeek Harness · 浏览器开发环境", Image: defaultImage, CPU: 2, Memory: 4096, Cost: 2, Port: 3080, Region: "local", Version: 1},
			"alpine":   {Name: "alpine", Kind: "shell", Description: "Alpine Linux · 轻量命令行", Image: "alpine:latest", CPU: 1, Memory: 512, Cost: 1, Region: "local", Version: 1},
		}}
}

var slug = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
var imageRef = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_./:@-]{0,255}$`)
var idPattern = regexp.MustCompile(`^[0-9a-f]{24}$`)

func validEmail(s string) bool {
	a, err := mail.ParseAddress(s)
	return err == nil && a.Address == s && len(s) <= 254
}
func validGroups(o Organization, names []string) bool {
	seen := map[string]bool{}
	for _, name := range names {
		if _, ok := o.Groups[name]; !ok || seen[name] {
			return false
		}
		seen[name] = true
	}
	return true
}
func (t Template) valid(o Organization) bool {
	if t.ModelAPI && t.Kind != "dsh" {
		return false
	}
	if t.MaxRuntime < 0 || t.MaxRuntime > 525600 || t.Idle < 0 || t.Idle > 525600 {
		return false
	}
	if _, err := nextTime(t.StopSchedule, o.Policy, time.Now()); err != nil {
		return false
	}
	if !slug.MatchString(t.Name) || !imageRef.MatchString(t.Image) || strings.Contains(t.Image, "..") || t.Memory < 128 || t.Memory > 262144 || t.CPU < 1 || t.CPU > 64 || t.Cost < 1 || t.Cost > 10000 || t.Warm < 0 || t.Warm > 20 || len(t.Description) > 300 || len(t.Command) > 4096 || !validGroups(o, t.Groups) {
		return false
	}
	switch t.Kind {
	case "dsh":
		return t.Port == 3080 && t.Command == ""
	case "shell":
		return t.Port == 0 && t.Command == ""
	case "web":
		return t.Port > 0 && t.Port <= 65535 && t.Command != ""
	}
	return false
}
func (p Policy) valid() bool {
	if p.Zone == "" || p.Zone == "Local" {
		return false
	}
	if _, err := time.LoadLocation(p.Zone); err != nil {
		return false
	}
	for _, v := range []int{p.MaxMembers, p.Budget, p.UserBudget, p.MaxWorkspaces, p.Idle, p.MaxRuntime, p.Dormant, p.DeleteAfter, p.QuietStart, p.QuietEnd} {
		if v < 0 || v > 1_000_000 {
			return false
		}
	}
	return p.QuietStart < 24 && p.QuietEnd < 24 && p.Dormant <= 3650 && p.DeleteAfter <= 3650 && (p.DeleteAfter == 0 || p.Dormant > 0)
}
func (p Policy) local(now time.Time) time.Time {
	loc, err := time.LoadLocation(p.Zone)
	if err != nil {
		return now.UTC()
	}
	return now.In(loc)
}
func (p Policy) quiet(now time.Time) bool {
	h := p.local(now).Hour()
	start, end := p.QuietStart, p.QuietEnd
	if start <= end {
		return h >= start && h < end
	}
	return h >= start || h < end
}
func nextTime(spec string, p Policy, now time.Time) (int64, error) {
	if spec == "" {
		return 0, nil
	}
	if len(spec) > 100 || len(strings.Fields(spec)) != 5 || strings.ContainsAny(spec, "=@") {
		return 0, fmt.Errorf("请输入五段式 cron 时间")
	}
	s, err := cron.ParseStandard(spec)
	if err != nil {
		return 0, fmt.Errorf("无法解析启动时间")
	}
	n := s.Next(p.local(now))
	if n.IsZero() {
		return 0, fmt.Errorf("无有效的下次启动时间")
	}
	return n.Unix(), nil
}
