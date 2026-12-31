package app

import (
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"
)

type diagnostic struct {
	ID      uint64 `json:"id"`
	Time    int64  `json:"time"`
	Level   string `json:"level"`
	Source  string `json:"source"`
	Message string `json:"message"`
}

const diagnosticLimit = 500

type diagnostics struct {
	mu      sync.Mutex
	last    uint64
	entries [diagnosticLimit]diagnostic
}

// Only pass known-safe fields. Raw URLs, credentials, headers, panic values
// and upstream responses must never be exposed through the console.
func (a *App) diagnose(level, source, format string, args ...any) {
	d := a.logs
	if d == nil {
		return
	}
	message := fmt.Sprintf(format, args...)
	d.mu.Lock()
	defer d.mu.Unlock()
	d.last++
	d.entries[(d.last-1)%diagnosticLimit] = diagnostic{d.last, time.Now().UnixMilli(), level, source, message}
}

func (a *App) systemLogs(i Identity, w http.ResponseWriter, r *http.Request) any {
	must(i.Admin)
	d := a.logs
	d.mu.Lock()
	defer d.mu.Unlock()
	latest := d.entries[(d.last-1)%diagnosticLimit]
	if r.URL.Query().Get("cursor") == fmt.Sprintf("%d-%d", latest.ID, latest.Time) {
		w.WriteHeader(http.StatusNoContent)
		return nil
	}
	entries := make([]diagnostic, 0, min(d.last, diagnosticLimit))
	for n := d.last; n > 0 && len(entries) < diagnosticLimit; n-- {
		entries = append(entries, d.entries[(n-1)%diagnosticLimit])
	}
	return map[string]any{"node": a.cfg.Node, "limit": diagnosticLimit, "entries": entries}
}

// Keep net/http's full output on stderr. TLS errors may contain untrusted text.
type serverLog struct{ app *App }

func (s serverLog) Write(p []byte) (int, error) {
	line := strings.TrimSpace(string(p))
	log.Print(line)
	if rest, ok := strings.CutPrefix(line, "http: TLS handshake error from "); ok {
		peer, reason, _ := strings.Cut(rest, ": ")
		detail := "请检查客户端协议和证书配置"
		switch {
		case strings.Contains(reason, "unknown certificate authority"):
			detail = "客户端不信任签发 CA"
		case strings.Contains(reason, "bad certificate"):
			detail = "客户端拒绝证书，请检查信任链、域名和有效期"
		case strings.Contains(reason, "first record does not look like a TLS handshake"):
			detail = "收到非 TLS 请求"
		case reason == "EOF":
			detail = "客户端提前断开"
		}
		s.app.diagnose("warn", "TLS", "%s 握手失败，%s", peer, detail)
	}
	return len(p), nil
}
