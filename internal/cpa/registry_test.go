package cpa

import (
	"encoding/json"
	"os"
	"testing"
)

func TestStoreRegistryMatchesPlugin(t *testing.T) {
	data, err := os.ReadFile("../../registry.json")
	if err != nil {
		t.Fatal(err)
	}
	var registry struct {
		SchemaVersion int `json:"schema_version"`
		Plugins       []struct{ ID, Name, Description, Author, Version, Repository string }
	}
	if err := json.Unmarshal(data, &registry); err != nil {
		t.Fatal(err)
	}
	if registry.SchemaVersion != 1 || len(registry.Plugins) != 1 {
		t.Fatal("expected a single GitHub Release plugin in registry schema 1")
	}
	entry := registry.Plugins[0]
	meta := NewPlugin(nil).registrationPayload().Metadata
	if entry.Name == "" || entry.Description == "" || entry.ID != meta.Name || entry.Version != meta.Version ||
		entry.Author != meta.Author || entry.Repository != meta.GitHubRepository {
		t.Fatalf("registry entry does not match plugin metadata: %+v", entry)
	}
}
