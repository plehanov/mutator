package architecture

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestDependencyDirection(t *testing.T) {
	for _, layer := range []string{"domain", "ports", "application"} {
		files, err := filepath.Glob(filepath.Join("..", layer, "*.go"))
		if err != nil || len(files) == 0 {
			t.Fatal(layer, err)
		}
		for _, path := range files {
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
			if err != nil {
				t.Fatal(err)
			}
			for _, imp := range f.Imports {
				s, _ := strconv.Unquote(imp.Path.Value)
				if strings.HasPrefix(s, "github.com/plehanov/mutator/internal/") {
					allowed := layer == "ports" && s == "github.com/plehanov/mutator/internal/domain" ||
						layer == "application" && (s == "github.com/plehanov/mutator/internal/domain" || s == "github.com/plehanov/mutator/internal/ports")
					if !allowed {
						t.Fatalf("%s imports forbidden %s", path, s)
					}
				}
				if layer == "domain" && (s == "os" || s == "syscall" || s == "os/exec") {
					t.Fatalf("domain depends on OS: %s", path)
				}
			}
		}
	}
}
