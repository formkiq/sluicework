package main

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"sluicework/internal/spot"
)

func TestNativeImageAssetsCommandExportsOnlyPublicRuntime(t *testing.T) {
	var out bytes.Buffer
	if err := execute(context.Background(), []string{"native-image-assets"}, nil, &out); err != nil {
		t.Fatal(err)
	}
	var bundle struct {
		Version string            `json:"version"`
		Assets  map[string]string `json:"assets"`
	}
	decoder := json.NewDecoder(&out)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&bundle); err != nil || bundle.Version != spot.NativeScopedImageVersion || len(bundle.Assets) != 6 {
		t.Fatal("invalid public runtime bundle", err)
	}
	if err := execute(context.Background(), []string{"native-image-assets", "--config", "private.json"}, nil, &out); err == nil {
		t.Fatal("runtime export accepted deployment inputs")
	}
}
