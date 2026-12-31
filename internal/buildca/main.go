// Command buildca validates and normalizes public certificates before embedding.
package main

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"log"
	"os"
)

func certificates(data []byte) ([]byte, error) {
	var out bytes.Buffer
	for data = bytes.TrimSpace(data); len(data) > 0; data = bytes.TrimSpace(data) {
		block, rest := pem.Decode(data)
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 ||
			!bytes.HasPrefix(data, []byte("-----BEGIN CERTIFICATE-----")) ||
			bytes.Count(data[:len(data)-len(rest)], []byte("-----BEGIN ")) != 1 {
			return nil, errors.New("SLAVE_CA must contain only PEM certificates")
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return nil, err
		}
		out.Write(pem.EncodeToMemory(block))
		data = rest
	}
	if out.Len() == 0 {
		return nil, errors.New("SLAVE_CA is empty")
	}
	return out.Bytes(), nil
}

func main() {
	data, err := os.ReadFile(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	bundle, err := certificates(data)
	if err != nil {
		log.Fatal(err)
	}
	if _, err := os.Stdout.Write(bundle); err != nil {
		log.Fatal(err)
	}
}
