package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"strings"
	"testing"
)

func encodedConfig(t *testing.T, value string) string {
	t.Helper()
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	if _, err := w.Write([]byte(value)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return "gzip:" + base64.StdEncoding.EncodeToString(b.Bytes())
}
func TestBoundedQueueConfigurationSupportsExistingJSONAndOptionalCompression(t *testing.T) {
	value := `{"backendId":"example","repositories":[]}`
	for _, raw := range []string{value, encodedConfig(t, value)} {
		got, err := readQueueConfig(raw)
		if err != nil || string(got) != value {
			t.Fatal(string(got), err)
		}
	}
	for _, raw := range []string{"gzip:invalid", "gzip:" + base64.StdEncoding.EncodeToString([]byte("invalid")), encodedConfig(t, strings.Repeat("a", maxQueueConfigBytes+1)), strings.Repeat("a", maxQueueConfigBytes+1)} {
		if _, err := readQueueConfig(raw); err == nil {
			t.Fatal("malformed or oversized configuration accepted")
		}
	}
	truncated := encodedConfig(t, value)
	if _, err := readQueueConfig(truncated[:len(truncated)-8]); err == nil {
		t.Fatal("truncated archive accepted")
	}
}
