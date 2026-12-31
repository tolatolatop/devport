package app

import (
	"fmt"
	"strings"
	"testing"
)

func TestSystemLogs(t *testing.T) {
	f := masterFixture(t)
	const path = "system/logs"
	f.call("", "GET", path, nil, 401)
	f.call(f.user("orgadmin", "admin"), "GET", path, nil, 403)
	cfg := f.enroll("test-vm")
	f.call(cfg.Token, "GET", "slaves/test-vm/connect?secret=query-secret", nil, 401)
	f.call("", "POST", "login", obj{"login": "admin", "password": "body-secret"}, 401)
	serverLog{f.a}.Write([]byte("http: TLS handshake error from 127.0.0.1:1234: remote error: tls: bad certificate peer-secret"))
	raw := f.call(f.admin, "GET", path, nil, 200)
	for _, secret := range []string{cfg.Token, f.admin, "query-secret", "body-secret", "peer-secret"} {
		if strings.Contains(raw, secret) {
			t.Fatal("sensitive information exposed in diagnostics")
		}
	}
	for _, want := range []string{"test-vm", "集群标识", "HTTP 401", "客户端拒绝证书", "master-test"} {
		if !strings.Contains(raw, want) {
			t.Errorf("missing diagnostic %q", want)
		}
	}
	for n := 0; n <= diagnosticLimit; n++ {
		f.a.diagnose("info", "系统", "entry %d", n)
	}
	logs := parse[struct{ Entries []diagnostic }](f.call(f.admin, "GET", path, nil, 200)).Entries
	if len(logs) != diagnosticLimit || logs[len(logs)-1].Message != "entry 1" {
		t.Fatal("incorrect log retention")
	}
	for n := 1; n < len(logs); n++ {
		if logs[n-1].ID != logs[n].ID+1 {
			t.Fatal("incorrect log order")
		}
	}
	cursor := fmt.Sprintf("%s?cursor=%d-%d", path, logs[0].ID, logs[0].Time)
	f.call(f.admin, "GET", cursor, nil, 204)
	f.a.diagnose("info", "系统", "new")
	f.call(f.admin, "GET", cursor, nil, 200)
	setup(t).call("", "GET", path, nil, 404)
}
