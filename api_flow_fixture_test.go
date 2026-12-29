package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/term"
)

type flowClient struct {
	t        *testing.T
	url, key string
	client   http.Client
}

func (f *flowClient) call(token, method, path string, body any, want int) []byte {
	f.t.Helper()
	var in io.Reader
	if body != nil {
		in = strings.NewReader(encode(body))
	}
	req, err := http.NewRequest(method, f.url+path, in)
	if err != nil {
		f.t.Fatal("invalid flow request")
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-DevPlatform", "1")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := f.client.Do(req)
	if err != nil {
		f.t.Fatalf("%s %s transport failed", method, path)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 2<<20))
	if err != nil {
		f.t.Fatal("cannot read API reply")
	}
	if bytes.Contains(raw, []byte(f.key)) {
		f.t.Fatal("model key in API response")
	}
	if res.StatusCode != want {
		var failure struct{ Error string }
		_ = json.Unmarshal(raw, &failure)
		f.t.Fatalf("%s %s got %d, expected %d · %.140s", method, path, res.StatusCode, want, failure.Error)
	}
	return raw
}

func decodeFlow(t *testing.T, raw []byte, out any) {
	t.Helper()
	if json.Unmarshal(raw, out) != nil {
		t.Fatal("invalid API response")
	}
}

func (f *flowClient) login(name, password string) string {
	f.t.Helper()
	var auth struct{ Token string }
	decodeFlow(f.t, f.call("", "POST", "/api/login", object{"login": name, "password": password, "cli": true}, 200), &auth)
	if len(auth.Token) != 64 {
		f.t.Fatal("missing login token")
	}
	return auth.Token
}

func (f *flowClient) wait(token, base, status string) Workspace {
	f.t.Helper()
	deadline := time.Now().Add(95 * time.Second)
	var w Workspace
	for time.Now().Before(deadline) {
		decodeFlow(f.t, f.call(token, "GET", base, nil, 200), &w)
		if w.Status == status {
			return w
		}
		if w.Status == "error" {
			f.t.Fatalf("workspace failed while waiting for %s · %.160s", status, w.Problem)
		}
		time.Sleep(200 * time.Millisecond)
	}
	f.t.Fatalf("timed out waiting for %s (last state %s)", status, w.Status)
	return Workspace{}
}

func (f *flowClient) cleanupWorkspace(token, base, name string) {
	f.t.Helper()
	deadline := time.Now().Add(100 * time.Second)
	for time.Now().Before(deadline) {
		var w Workspace
		decodeFlow(f.t, f.call(token, "GET", base, nil, 200), &w)
		if !w.busy() {
			switch w.Status {
			case "running":
				f.call(token, "POST", base+"/stop", nil, 200)
			default:
				f.call(token, "POST", base+"/delete", object{"confirm": name}, 200)
				for time.Now().Before(deadline) {
					var list []Workspace
					decodeFlow(f.t, f.call(token, "GET", "/api/workspaces", nil, 200), &list)
					if len(list) == 0 {
						f.call(token, "GET", base, nil, 404)
						f.t.Log("清理完成 · 临时工作区和数据卷已删除")
						return
					}
					if list[0].Status == "error" {
						f.t.Fatal("Docker cleanup failed")
					}
					time.Sleep(200 * time.Millisecond)
				}
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	f.t.Fatal("workspace cleanup timeout")
}

func readFlowKey(t *testing.T) string {
	t.Helper()
	value := os.Getenv("DEEPSEEK_API_KEY")
	if value == "" {
		if term.IsTerminal(int(os.Stdin.Fd())) {
			fmt.Fprint(os.Stderr, "输入临时 DeepSeek API Key（不回显）> ")
			raw, err := term.ReadPassword(int(os.Stdin.Fd()))
			fmt.Fprintln(os.Stderr)
			if err != nil {
				t.Fatal("cannot read key")
			}
			value = string(raw)
			clear(raw)
		} else {
			raw, err := io.ReadAll(io.LimitReader(os.Stdin, 512))
			if err != nil {
				t.Fatal("cannot read key from stdin")
			}
			value = strings.TrimSpace(string(raw))
			clear(raw)
		}
	}
	if !validModelKey(value) {
		t.Fatal("supply a temporary DeepSeek key via prompt, stdin or DEEPSEEK_API_KEY")
	}
	return value
}

type modelRoundTrip func(*http.Request) (*http.Response, error)

func (fn modelRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func startFlow(t *testing.T, mode, password, key, question, expected string) *flowClient {
	t.Helper()
	dir := t.TempDir()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	f := &flowClient{t: t, key: key, url: "http://" + addr, client: http.Client{Timeout: 100 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	var logs bytes.Buffer
	t.Cleanup(func() {
		f.client.CloseIdleConnections()
		if bytes.Contains(logs.Bytes(), []byte(key)) {
			t.Error("key written to service log")
		}
		files, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal("cannot verify the temporary data directory")
		}
		for _, file := range files {
			if file.IsDir() {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(dir, file.Name()))
			if err != nil || bytes.Contains(raw, []byte(key)) || bytes.Contains(raw, []byte(question)) {
				t.Error("could not verify isolation of key and prompt from the control plane data directory")
			}
		}
	})
	if mode == "live" {
		cmd := exec.Command("./bin/devport", "serve", "-listen", addr, "-data", dir)
		// Never inherit the parent's model credentials, production database or IdP.
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "DP_ADMIN_PASSWORD=" + password}
		cmd.Stdout, cmd.Stderr = &logs, &logs
		if err = cmd.Start(); err != nil {
			t.Fatal("unable to start bin/devport")
		}
		t.Cleanup(func() {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			timer := time.AfterFunc(15*time.Second, func() { _ = cmd.Process.Kill() })
			defer timer.Stop()
			if cmd.Wait() != nil {
				t.Error("temporary DevPort did not shut down cleanly")
			}
		})
	} else {
		writer := log.Writer()
		log.SetOutput(&logs)
		t.Cleanup(func() { log.SetOutput(writer) })
		t.Setenv("DP_ADMIN_PASSWORD", password)
		t.Setenv("DP_OIDC_ISSUER", "")
		t.Setenv("DP_GIT_PROVIDERS_FILE", "")
		ctx, cancel := context.WithCancel(context.Background())
		cfg := config{URL: parseURL(f.url), Listen: addr, Dir: dir, Node: "flow", SessionHours: 1, Workers: 2}
		if os.Getenv("DP_TEST_MASTER") == "1" {
			cfg.Mode = "master"
		}
		a := newApp(ctx, cfg, "", map[string]region{"local": {Host: "unix:///var/run/docker.sock"}})
		var count atomic.Int32
		a.modelTransport = modelRoundTrip(func(r *http.Request) (*http.Response, error) {
			var call struct {
				Model    string
				Messages []chatLine
			}
			if count.Add(1) != 1 || r.URL.String() != deepSeekURL || r.Method != "POST" || r.Header.Get("Authorization") != "Bearer "+key ||
				json.NewDecoder(r.Body).Decode(&call) != nil || call.Model != "deepseek-flash" || len(call.Messages) != 1 || call.Messages[0] != (chatLine{"user", question}) {
				t.Error("unexpected model request")
				return nil, fmt.Errorf("invalid test request")
			}
			body := encode(object{"choices": []object{{"message": chatLine{"assistant", expected}, "finish_reason": "stop"}}})
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		done := make(chan error, 1)
		go func() { done <- a.serve(ctx) }()
		t.Cleanup(func() {
			cancel()
			if <-done != nil {
				t.Error("test service did not shut down cleanly")
			}
			a.close()
			if count.Load() != 1 {
				t.Errorf("expected exactly one model request, got %d", count.Load())
			}
		})
	}
	for n := 0; n < 100; n++ {
		if r, err := f.client.Get(f.url + "/healthz"); err == nil {
			r.Body.Close()
			if r.StatusCode == 200 {
				return f
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("service failed to become healthy")
	return nil
}
