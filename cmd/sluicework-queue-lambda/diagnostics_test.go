package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestKeyOnlyDiagnosticWakeDoesNotWaitForAnotherMinute(t *testing.T) {
	const event = `{"Records":[{"eventSource":"aws:dynamodb","eventSourceARN":"arn:aws:dynamodb:us-east-1:123456789012:table/test-queue/stream/test","dynamodb":{"Keys":{"id":{"S":"spot-fleet:test"}}}}]}`
	for n := 0; n < 2; n++ {
		if err := validateDiagnosticWake(json.RawMessage(event), "test-queue"); err != nil {
			t.Fatal("same-minute activation wake rejected", err)
		}
	}
	for _, bad := range []string{
		strings.Replace(event, "test-queue/stream", "other-queue/stream", 1),
		strings.Replace(event, "aws:dynamodb", "aws:sqs", 1),
		strings.Replace(event, "spot-fleet:test", "request:test", 1),
		strings.Replace(event, `"Keys":`, `"NewImage":{"secret":"synthetic-secret"},"Keys":`, 1),
	} {
		if err := validateDiagnosticWake(json.RawMessage(bad), "test-queue"); err == nil {
			t.Fatal("invalid collector wake accepted")
		}
	}
}
