package main

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"errors"
	"io"
	"strings"
)

const maxQueueConfigBytes = 128 * 1024

// Optional compression keeps a private multi-repository allowlist within
// Lambda's environment limit. Decoding is bounded even for malformed input.
func readQueueConfig(raw string) ([]byte, error) {
	if len(raw) > maxQueueConfigBytes {
		return nil, errors.New("queue configuration is too large")
	}
	if !strings.HasPrefix(raw, "gzip:") {
		return []byte(raw), nil
	}
	compressed, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(raw, "gzip:"))
	if err != nil {
		return nil, errors.New("invalid compressed queue configuration")
	}
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, errors.New("invalid compressed queue configuration")
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, maxQueueConfigBytes+1))
	if err != nil || len(data) > maxQueueConfigBytes {
		return nil, errors.New("invalid or oversized compressed queue configuration")
	}
	return data, nil
}
