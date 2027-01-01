package infrastructure

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
)

func TestCatalogGroupsErrorGivesCorrectSelectionExample(t *testing.T) {
	for _, text := range []string{
		`{"version":1,"tests":[],"groups":["smoke"]}`,
		`{"version":1,"tests":[],"groups":{"smoke":["job-a"]}}`,
	} {
		path := filepath.Join(t.TempDir(), "catalog.json")
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		var catalog domain.Catalog
		err := decodeFile(path, &catalog)
		if err == nil || !strings.Contains(err.Error(), `"smoke":{"tests":["job-a"]}`) {
			t.Fatalf("unhelpful catalog error: %v", err)
		}
	}
	path := filepath.Join(t.TempDir(), "catalog.json")
	if err := os.WriteFile(path, []byte(`{"version":1,"tests":[],"groups":{"smoke":{"tests":["job-a"]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var catalog domain.Catalog
	if err := decodeFile(path, &catalog); err != nil {
		t.Fatal(err)
	}
}
