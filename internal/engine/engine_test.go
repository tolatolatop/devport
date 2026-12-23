package engine

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDockerDSH(t *testing.T) {
	if os.Getenv("DP_TEST_DOCKER") != "1" {
		t.Skip("set DP_TEST_DOCKER=1")
	}
	var b [12]byte
	rand.Read(b[:])
	id := hex.EncodeToString(b[:])
	e, err := New("test"+id[:8], "unix:///var/run/docker.sock", "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	defer func() {
		if err := e.Stop(context.Background(), id, true); err != nil {
			t.Error(err)
		}
	}()
	spec := Spec{ID: id, Name: "dsh-smoke", Image: "runzhliu/deepseek-harness:0.2.1-rc.2-r1", CPU: 2, Memory: 4096, Kind: "dsh"}
	begin := time.Now()
	if err = e.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	t.Log("Docker start", time.Since(begin))
	active, err := e.Active(ctx)
	if err != nil || !active[id] {
		t.Fatal("running container not listed", err)
	}
	foreign, _ := New(e.instance, "unix:///var/run/docker.sock", "")
	if foreign.owns(id, map[string]string{workspaceKey: id, ownerKey: "another"}) {
		t.Fatal("label guard failed")
	}
	tn := e.Tunnel(id)
	defer tn.Close()
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return tn.Dial(ctx, 3080) }}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 4 * time.Second, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}
	var token string
	for range 100 {
		token, err = e.DSHToken(ctx, id)
		if err == nil {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Log("DSH boot", time.Since(begin))
	base := "http://127.0.0.1:3080/"
	res, err := client.Get(base)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	t.Log("no session", res.StatusCode)
	res, err = client.Get(base + "?token=" + token)
	if err != nil {
		t.Fatal("DSH exchange failed")
	}
	res.Body.Close()
	t.Log("exchange", res.StatusCode, "cookies", len(res.Cookies()))
	if len(res.Cookies()) == 0 {
		t.Fatal("missing session cookie")
	}
	req, _ := http.NewRequest("GET", base, nil)
	for _, c := range res.Cookies() {
		req.AddCookie(c)
	}
	res, err = client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	text, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != 200 || !strings.Contains(strings.ToLower(string(text)), "deepseek") {
		t.Fatalf("unexpected HTML %d %d", res.StatusCode, len(text))
	}
	tn.Close()
	run := func(cmd string) string {
		proc, err := e.Exec(ctx, id, []string{"sh", "-c", cmd}, false)
		if err != nil {
			t.Fatal(err)
		}
		defer proc.Close()
		out, err := io.ReadAll(proc)
		if err != nil {
			t.Fatal(err)
		}
		if code, err := proc.ExitCode(ctx); err != nil || code != 0 {
			t.Fatalf("exec %d %v", code, err)
		}
		return string(out)
	}
	run("echo hello >/workspace/check && echo retained > /home/node/.dsh/test")
	if err = e.Stop(ctx, id, false); err != nil {
		t.Fatal(err)
	}
	if err = e.Start(ctx, spec); err != nil {
		t.Fatal(err)
	}
	if run("cat /workspace/check /home/node/.dsh/test") != "hello\nretained\n" {
		t.Fatal("missing persisted data")
	}
	if err = e.Stop(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if _, err = e.inspect(ctx, id); !errors.Is(err, ErrNotFound) {
		t.Fatal("container not cleaned")
	}
}
