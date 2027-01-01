//go:build linux

package infrastructure

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/plehanov/mutator/internal/domain"
)

func TestGenerateGoComparisonsKeepsExactAnchors(t *testing.T) {
	root := t.TempDir()
	data := "package fixture\nfunc compare(a, b int) bool {\n// Ignore < and ==\n_ = \"< <= > >=\"\nreturn a < b && a != b\n}\n"
	for _, name := range []string{"fixture.go", "fixture_test.go"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	output, err := GenerateMutations(root, []string{"fixture_test.go", "fixture.go"}, "unit", "", 4)
	if err != nil || len(output.Mutants) != 2 || output.Truncated {
		t.Fatal(output, err)
	}
	var changed []string
	for _, mutant := range output.Mutants {
		edit := mutant.Edits[0]
		got, err := domain.ApplyMutation(data, edit)
		if err != nil || mutant.Profile != "unit" || edit.Path != "fixture.go" {
			t.Fatal(mutant, err)
		}
		changed = append(changed, got)
	}
	want := []string{strings.Replace(data, "a < b", "a <= b", 1), strings.Replace(data, "a != b", "a == b", 1)}
	if !slices.Equal(changed, want) {
		t.Fatal(changed)
	}
	truncated, err := GenerateMutations(root, []string{"fixture.go"}, "", "", 1)
	if err != nil || !truncated.Truncated || len(truncated.Mutants) != 1 {
		t.Fatal(truncated, err)
	}
}

func TestGenerateKotlinComparisonsMapsCRLFAndUnicode(t *testing.T) {
	home := os.Getenv("MUTATOR_TEST_KOTLIN_HOME")
	if home == "" {
		t.Skip("set MUTATOR_TEST_KOTLIN_HOME to a standalone compiler")
	}
	root := t.TempDir()
	data := "package fixture\r\nfun compare(a: Int, b: Int): Boolean { val label = \"🧪 <\"; return a <= b }\r\n"
	if err := os.WriteFile(filepath.Join(root, "Logic.kt"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	output, err := GenerateMutations(root, []string{"Logic.kt"}, "jvm", home, 4)
	if err != nil || len(output.Mutants) != 1 {
		t.Fatal(output, err)
	}
	got, err := domain.ApplyMutation(data, output.Mutants[0].Edits[0])
	if err != nil || got != strings.Replace(data, "a <= b", "a < b", 1) {
		t.Fatal(got, err)
	}
}
