package resources_test

import (
	"encoding/json"
	"os"
	"testing"
)

func TestGuardReadContract(t *testing.T) {
	want := map[string]string{
		"/api/v1/resources":                            "resource.meta",
		"/api/v1/resources/items/{id}":                 "resource.meta",
		"/api/v1/resources/directories":                "resource.meta",
		"/api/v1/resources/packages/{id}":              "resource.meta",
		"/api/v1/resources/counts":                     "resource.meta",
		"/api/v1/resources/duplicates":                 "resource.meta",
		"/api/v1/resources/items/{id}/download":        "resource.download",
		"/api/v1/resources/items/{id}/preview":         "resource.download",
		"/api/v1/resources/packages/{id}/parts/{part}": "resource.download",
		"/api/v1/resources/review/{version}/file":      "resource.download",
	}
	var contract struct {
		Paths map[string]map[string]json.RawMessage
	}
	raw, err := os.ReadFile("contracts/resources.openapi.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &contract); err != nil {
		t.Fatal(err)
	}
	for path, operations := range contract.Paths {
		for _, method := range []string{"get", "head"} {
			operation, exists := operations[method]
			if !exists {
				continue
			}
			var read struct {
				Category  string `json:"x-stuhelper-guard-category"`
				Admission string `json:"x-stuhelper-guard-admission"`
				Object    string `json:"x-stuhelper-guard-object"`
			}
			if err := json.Unmarshal(operation, &read); err != nil {
				t.Fatal(err)
			}
			wantAdmission := ""
			switch path {
			case "/api/v1/resources/items/{id}", "/api/v1/resources/directories",
				"/api/v1/resources/packages/{id}", "/api/v1/resources/packages/{id}/parts/{part}",
				"/api/v1/resources/items/{id}/download", "/api/v1/resources/items/{id}/preview",
				"/api/v1/resources/review/{version}/file":
				wantAdmission = "session"
			}
			if read.Admission != wantAdmission {
				t.Errorf("%s %s Guard admission = %q, want %q", method, path, read.Admission, wantAdmission)
			}
			wantObject := ""
			if method == "get" && path == "/api/v1/resources/items/{id}" {
				wantObject = "id"
			}
			if read.Object != wantObject {
				t.Errorf("%s %s Guard coverage object = %q, want %q", method, path, read.Object, wantObject)
			}
			if read.Category != want[path] {
				t.Errorf("%s %s category = %q, want %q", method, path, read.Category, want[path])
			}
		}
	}
	for path := range want {
		if _, exists := contract.Paths[path]["get"]; !exists {
			t.Errorf("missing guarded GET operation %s", path)
		}
	}
}
