package manifest

import (
	"encoding/json"
	"strings"
	"testing"
)

const doc = `{"schema_version":1,"id":"north/trails","version":"v1.2.0","forest":"v0.7.0","description":"Trail conditions","features":["service","rest","ai","mcp","sdk"],"actions":[{"name":"info","description":"Get status","read_only":true,"input":{"id":{"type":"integer"}},"output":{},"rest":"/plugins/north/trails/info","sdk":true},{"name":"close","description":"Close a trail","input":{},"output":{},"permission":"trail.close","approval":true,"mcp":true,"ai":true}]}`

func TestContract(t *testing.T) {
	m, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if m.Compatible("v0.6.0") == nil || m.Compatible("v1.0.0") == nil || m.Compatible("v0.8.0") != nil {
		t.Fatal("compatibility check")
	}
	f, err := m.SDKFiles()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f["sdk/actions.json"], "close") || !json.Valid([]byte(f["sdk/actions.json"])) || !strings.Contains(f["sdk/actions.ts"], "as const") {
		t.Fatalf("client contract: %v", f)
	}
	if ToolName(m.ID, "info") != "north__trails__info" {
		t.Fatal("tool namespace")
	}
}
func TestRejectAmbiguousOrUnsafe(t *testing.T) {
	for _, bad := range []string{doc + "{}", strings.Replace(doc, "1,", "1,\"schema_version\":1,", 1), strings.Replace(doc, "version", "Version", 1), strings.Replace(doc, "true", "null", 1), strings.Replace(doc, "mcp\":true", "extra\":true", 1), strings.Replace(doc, "integer", "int", 1), strings.Replace(doc, "/plugins/", "https://", 1), strings.Replace(doc, "approval\":true", "approval\":false", 1), strings.Replace(doc, "trail.close", "", 1), strings.Replace(doc, "close", "info", 1), strings.Replace(doc, "north/", "../", 1)} {
		if _, err := Parse([]byte(bad)); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}
