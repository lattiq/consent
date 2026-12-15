package openapi

import (
	"bytes"
	"os"
	"testing"
)

func TestSpecMatchesContract(t *testing.T) {
	want, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(Spec, want) {
		t.Fatal(`backend/openapi/openapi.yaml differs from api/openapi.yaml: run "go -C backend generate ./openapi"`)
	}
}
