package main

import (
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// The collector is selected only by protected function configuration. Stream
// payloads carry keys, never private fleet bodies or registration credentials.
// They are wake-ups only: all work is reloaded from authenticated fleet state.
func validateDiagnosticWake(payload json.RawMessage, table string) error {
	var event struct {
		Records []struct {
			Source string `json:"eventSource"`
			ARN    string `json:"eventSourceARN"`
			Dynamo struct {
				Keys map[string]struct {
					S string `json:"S"`
				} `json:"Keys"`
				New json.RawMessage `json:"NewImage"`
				Old json.RawMessage `json:"OldImage"`
			} `json:"dynamodb"`
		} `json:"Records"`
	}
	if json.Unmarshal(payload, &event) != nil {
		return errors.New("invalid private collector wake")
	}
	if len(event.Records) == 0 {
		var gate clockGate
		allowed, err := gate.allow(payload, time.Now())
		if err != nil || !allowed {
			return errors.New("invalid private collector clock")
		}
		return nil
	}
	if len(event.Records) > 100 || table == "" {
		return errors.New("invalid private collector batch")
	}
	for _, r := range event.Records {
		if r.Source != "aws:dynamodb" || !strings.Contains(r.ARN, ":table/"+table+"/stream/") ||
			!strings.HasPrefix(r.Dynamo.Keys["id"].S, "spot-fleet:") || len(r.Dynamo.New) != 0 || len(r.Dynamo.Old) != 0 {
			return errors.New("invalid private collector stream")
		}
	}
	return nil
}
