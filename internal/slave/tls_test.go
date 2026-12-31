package slave

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coder/websocket"
)

func TestMasterTLS(t *testing.T) {
	c := testConfig()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/slaves/vm-east/verify":
			w.WriteHeader(http.StatusNoContent)
		case "/api/slaves/vm-east/connect":
			conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{Protocol}})
			if err != nil {
				t.Error(err)
				return
			}
			conn.CloseNow()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	c.Master = srv.URL
	plain, err := newMasterClient(nil)
	if err != nil {
		t.Fatal(err)
	}
	if res, err := plain.Get(c.endpoint("verify")); err == nil {
		res.Body.Close()
		t.Fatal("trusted self-signed server without injected certificate")
	}
	client, err := newMasterClient(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Get(c.endpoint("verify"))
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		t.Fatal(res.Status)
	}
	for _, probe := range []bool{true, false} {
		conn, err := client.dial(t.Context(), c, probe)
		if err != nil {
			t.Fatal(err)
		}
		conn.CloseNow()
	}
}
