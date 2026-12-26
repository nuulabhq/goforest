package generate

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestSDKContractVisibilityAndChanges(t *testing.T) {
	doc := sampleDoc(t)
	files, err := ContractFiles(doc)
	if err != nil {
		t.Fatal(err)
	}
	for path, data := range files {
		for _, hidden := range []string{"password_hash", "PrivateKey", "table_name", "admin", "active"} {
			if strings.Contains(data, hidden) {
				t.Fatalf("%s revealed %s", path, hidden)
			}
		}
	}
	var before Contract
	if err = json.Unmarshal([]byte(files["sdk/forest.schema.json"]), &before); err != nil {
		t.Fatal(err)
	}
	if before.Revision == "" || before.Models["Writer"].Writable == nil || before.Models["Post"].Relations["writer"].Model != "Writer" {
		t.Fatal("invalid contract")
	}
	again, err := ContractFiles(doc)
	if err != nil || !maps.Equal(again, files) {
		t.Fatal("unstable generation", err)
	}
	doc.GraphQL = false
	writer := doc.Models["Writer"]
	writer.Policy.Fields = []string{"id", "role", "biography", "active"}
	doc.Models["Writer"] = writer
	after, err := Describe(doc)
	if err != nil {
		t.Fatal(err)
	}
	changes := Compare(before, after)
	if before.Revision == after.Revision || !slices.Equal(changes.Breaking, []string{"GraphQL disabled", "Writer.email removed"}) || !slices.Equal(changes.Added, []string{"Writer.active"}) {
		t.Fatal(changes)
	}
}
