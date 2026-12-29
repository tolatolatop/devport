package app

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/term"
)

const help = `DevPort · 工作区控制台
  devport serve [-mode standalone|master] [-listen 127.0.0.1:3170] [-data data]
  devport serve -mode slave -slave-config /opt/devport-slave/config.json
  devport login [用户名或邮箱]        从终端或标准输入读取密码
  devport list | logout
  devport create <名称> [模板] [--slave 节点名]   默认 dsh-test
  devport show|start|stop|update <名称或 ID>
  devport delete <名称或 ID> --confirm <名称>
  devport exec <名称或 ID> '<命令>'
  devport shell <名称或 ID>
  devport ssh-stdio <名称或 ID>       用于 OpenSSH ProxyCommand
  devport api <方法> <路径> [JSON]    路径从 /api/ 开始，JSON 用 - 从标准输入读取
  可设置 DP_URL、DP_ORG、DP_TOKEN、DP_CLI_CONFIG`

type client struct{ URL, Token, Org string }

func (c client) request(method, path string, body, result any) error {
	var input io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		input = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, c.URL+path, input)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-DevPlatform", "1")
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	req.Header.Set("X-Organization", c.Org)
	h := http.Client{Timeout: 130 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := h.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	dec := json.NewDecoder(resp.Body)
	if resp.StatusCode >= 300 {
		var out struct{ Error string }
		dec.Decode(&out)
		return fmt.Errorf("%s %s", resp.Status, out.Error)
	}
	if result == nil {
		return nil
	}
	return dec.Decode(result)
}
func printJSON(x any) { b, _ := json.MarshalIndent(x, "", "  "); fmt.Println(string(b)) }
func (c client) find(name string) (Workspace, error) {
	if idPattern.MatchString(name) {
		var w Workspace
		err := c.request("GET", "/api/workspaces/"+name, nil, &w)
		if err == nil {
			return w, nil
		}
	}
	var list []Workspace
	if err := c.request("GET", "/api/workspaces", nil, &list); err != nil {
		return Workspace{}, err
	}
	var match Workspace
	for _, w := range list {
		if w.Name == name || w.Owner+"/"+w.Name == name {
			if match.ID != "" {
				return Workspace{}, errors.New("存在同名工作区，请用 owner/name")
			}
			match = w
		}
	}
	if match.ID == "" {
		return match, errors.New("工作区不存在或无法访问")
	}
	return match, nil
}
func (c client) wait(w Workspace) error {
	deadline := time.Now().Add(100 * time.Second)
	for w.busy() {
		if time.Now().After(deadline) {
			return errors.New("等待超时，可用 show 查看状态")
		}
		time.Sleep(180 * time.Millisecond)
		if w.Status == "deleting" {
			var list []Workspace
			if err := c.request("GET", "/api/workspaces", nil, &list); err != nil {
				return err
			}
			found := false
			for _, v := range list {
				if v.ID == w.ID {
					w = v
					found = true
					break
				}
			}
			if !found {
				fmt.Println("已删除", w.Name)
				return nil
			}
		} else if err := c.request("GET", "/api/workspaces/"+w.ID, nil, &w); err != nil {
			return err
		}
	}
	if w.Status == "error" {
		return errors.New(w.Problem)
	}
	fmt.Printf("%s/%s  %s  %s\n", w.Owner, w.Name, w.Status, w.ID)
	return nil
}
func (c client) socket(w Workspace, sshMode bool) error {
	kind := "terminal"
	if sshMode {
		kind = "ssh"
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	target := "ws" + strings.TrimPrefix(c.URL, "http") + "/api/workspaces/" + w.ID + "/" + kind
	ws, _, err := websocket.Dial(ctx, target, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + c.Token}, "X-Organization": {c.Org}}})
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	if sshMode {
		conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
		go func() { io.Copy(conn, os.Stdin); conn.Close() }()
		io.Copy(os.Stdout, conn)
		return nil
	}
	fd := int(os.Stdin.Fd())
	if term.IsTerminal(fd) {
		state, err := term.MakeRaw(fd)
		if err != nil {
			return err
		}
		defer term.Restore(fd, state)
		ch := make(chan os.Signal, 1)
		signal.Notify(ch, syscall.SIGWINCH)
		defer signal.Stop(ch)
		go func() {
			for {
				cols, rows, _ := term.GetSize(fd)
				ws.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`{"cols":%d,"rows":%d}`, cols, rows)))
				select {
				case <-ch:
				case <-ctx.Done():
					return
				}
			}
		}()
	}
	go func() {
		buf := make([]byte, 16384)
		for {
			n, err := os.Stdin.Read(buf)
			if n > 0 {
				if ws.Write(ctx, websocket.MessageBinary, buf[:n]) != nil {
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	for {
		_, b, err := ws.Read(ctx)
		if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
			return nil
		}
		if err != nil {
			return err
		}
		os.Stdout.Write(b)
	}
}

// CLI runs a client command.
func CLI(args []string) error {
	home, _ := os.UserConfigDir()
	path := env("DP_CLI_CONFIG", filepath.Join(home, "devport", "session.json"))
	var c client
	if raw, err := os.ReadFile(path); err == nil {
		if err = json.Unmarshal(raw, &c); err != nil {
			return err
		}
	}
	if v := os.Getenv("DP_URL"); v != "" && strings.TrimRight(v, "/") != c.URL {
		c.Token = ""
		c.URL = strings.TrimRight(v, "/")
	}
	if c.URL == "" {
		c.URL = "http://127.0.0.1:3170"
	}
	c.URL = parseURL(c.URL).String()
	c.Org = env("DP_ORG", c.Org)
	if c.Org == "" {
		c.Org = defaultOrg
	}
	c.Token = env("DP_TOKEN", c.Token)
	op := args[0]
	args = args[1:]
	if op == "help" || op == "--help" || op == "-h" {
		fmt.Println(help)
		return nil
	}
	if op == "login" {
		user := "admin"
		if len(args) > 0 {
			user = args[0]
		}
		var pass []byte
		var err error
		if term.IsTerminal(int(os.Stdin.Fd())) {
			fmt.Fprint(os.Stderr, "密码: ")
			pass, err = term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(os.Stderr)
		} else {
			pass, _, err = bufio.NewReader(os.Stdin).ReadLine()
		}
		if err != nil {
			return err
		}
		c.Token = ""
		var out struct{ Token string }
		if err = c.request("POST", "/api/login", map[string]any{"login": user, "password": string(pass), "cli": true}, &out); err != nil {
			return err
		}
		c.Token = out.Token
		if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			return err
		}
		f, err := os.CreateTemp(filepath.Dir(path), ".session-*")
		if err != nil {
			return err
		}
		defer os.Remove(f.Name())
		err = json.NewEncoder(f).Encode(c)
		f.Close()
		if err != nil {
			return err
		}
		if err = os.Rename(f.Name(), path); err != nil {
			return err
		}
		fmt.Println("已登录", c.URL)
		return nil
	}
	if c.Token == "" {
		return errors.New("请先运行 devport login")
	}
	switch op {
	case "logout":
		if err := c.request("POST", "/api/logout", nil, nil); err != nil {
			return err
		}
		if os.Getenv("DP_TOKEN") == "" {
			return os.Remove(path)
		}
		return nil
	case "list":
		var list []Workspace
		if err := c.request("GET", "/api/workspaces", nil, &list); err != nil {
			return err
		}
		out := tabwriter.NewWriter(os.Stdout, 0, 4, 3, ' ', 0)
		cluster := slices.ContainsFunc(list, func(w Workspace) bool { return w.Slave != "" })
		header := "WORKSPACE\tTEMPLATE\tSTATUS\tID"
		if cluster {
			header += "\tSLAVE"
		}
		fmt.Fprintln(out, header)
		for _, w := range list {
			fmt.Fprintf(out, "%s/%s\t%s:v%d\t%s\t%s", w.Owner, w.Name, w.Template.Name, w.Template.Version, w.Status, w.ID)
			if cluster {
				fmt.Fprint(out, "\t"+w.Slave)
			}
			fmt.Fprintln(out)
		}
		return out.Flush()
	case "api":
		if len(args) < 2 || !strings.HasPrefix(args[1], "/api/") {
			return errors.New(help)
		}
		var body, out any
		if len(args) > 2 {
			raw := []byte(args[2])
			if args[2] == "-" {
				var err error
				raw, err = io.ReadAll(io.LimitReader(os.Stdin, (256<<10)+1))
				if err != nil || len(raw) > 256<<10 || !json.Valid(raw) {
					return errors.New("请通过标准输入提供有效 JSON，最多 256 KiB")
				}
			}
			body = json.RawMessage(raw)
		}
		if err := c.request(strings.ToUpper(args[0]), args[1], body, &out); err != nil {
			return err
		}
		printJSON(out)
		return nil
	}
	if len(args) == 0 {
		return errors.New(help)
	}
	if op == "create" {
		body := map[string]string{"name": args[0], "template": "dsh-test"}
		args = args[1:]
		if len(args) > 0 && args[0] != "--slave" {
			body["template"] = args[0]
			args = args[1:]
		}
		if len(args) == 2 && args[0] == "--slave" && args[1] != "" {
			body["slave"] = args[1]
		} else if len(args) != 0 {
			return errors.New(help)
		}
		var w Workspace
		if err := c.request("POST", "/api/workspaces", body, &w); err != nil {
			return err
		}
		return c.wait(w)
	}
	w, err := c.find(args[0])
	if err != nil {
		return err
	}
	path = "/api/workspaces/" + w.ID
	switch op {
	case "show":
		printJSON(w)
		return nil
	case "shell", "ssh-stdio":
		return c.socket(w, op == "ssh-stdio")
	case "exec":
		if len(args) < 2 {
			return errors.New(help)
		}
		var result struct {
			Stdout, Stderr string
			Code           int
			Truncated      bool
		}
		if err = c.request("POST", path+"/exec", map[string]string{"command": strings.Join(args[1:], " ")}, &result); err != nil {
			return err
		}
		fmt.Print(result.Stdout)
		fmt.Fprint(os.Stderr, result.Stderr)
		if result.Truncated {
			fmt.Fprintln(os.Stderr, "输出已截断")
		}
		if result.Code != 0 {
			os.Exit(result.Code)
		}
		return nil
	case "stop", "start", "delete", "update":
		if op == "delete" && (len(args) != 3 || args[1] != "--confirm" || args[2] != w.Name) {
			return fmt.Errorf("删除会清除数据卷，请加 --confirm %s", w.Name)
		}
		if err = c.request("POST", path+"/"+op, map[string]string{"confirm": w.Name}, &w); err != nil {
			return err
		}
		return c.wait(w)
	}
	return errors.New(help)
}
