package main

import (
	"bytes"
	"encoding/pem"
	"net/http/httptest"
	"testing"
)

func TestCertificates(t *testing.T) {
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	bundle := bytes.Repeat(cert, 2)
	if got, err := certificates(bundle); err != nil || !bytes.Equal(got, bundle) {
		t.Fatal("certificate bundle did not round-trip", err)
	}
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("secret")})
	for _, bad := range [][]byte{
		nil, []byte("invalid"), append(cert, key...), append(key, cert...),
		append([]byte("-----BEGIN CERTIFICATE-----\n"), cert...),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("invalid")}),
	} {
		if _, err := certificates(bad); err == nil {
			t.Error("accepted invalid certificate input")
		}
	}
}
