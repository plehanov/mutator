//go:build linux

package infrastructure

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/plehanov/mutator/internal/domain"
)

//go:embed KotlinOperators.java
var kotlinOperatorsJava []byte

type MutationGeneration struct {
	Version   int               `json:"version"`
	Source    string            `json:"source"`
	Mutants   []domain.Mutation `json:"mutants"`
	Skipped   int               `json:"skipped_nonunique"`
	Truncated bool              `json:"truncated"`
}

type operatorSpan struct{ start, end int }

func GenerateMutations(source string, files []string, profile, kotlinHome string, limit int) (MutationGeneration, error) {
	output := MutationGeneration{Version: 1, Mutants: []domain.Mutation{}}
	if len(files) == 0 || len(files) > 64 || limit < 1 || limit > 10000 {
		return output, errors.New("generation requires 1..64 explicit files and limit 1..10000")
	}
	if source == "" || (profile != "" && !domain.SafeID(profile)) {
		return output, errors.New("generation requires a source directory and a safe optional profile ID")
	}
	root, err := filepath.EvalSymlinks(source)
	if err != nil {
		return output, err
	}
	output.Source, err = filepath.Abs(root)
	if err != nil {
		return output, err
	}
	files = slices.Clone(files)
	slices.Sort(files)
	for i, file := range files {
		if !domain.MutationRelativePath(file) || (i > 0 && file == files[i-1]) {
			return output, fmt.Errorf("unsafe or duplicate source file: %q", file)
		}
		switch filepath.Ext(file) {
		case ".go", ".kt":
		default:
			return output, fmt.Errorf("unsupported source extension: %s", file)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	totalBytes := 0
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return output, err
		}
		data, _, err := mutationRead(output.Source, file)
		if err != nil {
			return output, err
		}
		totalBytes += len(data)
		if totalBytes > 16*int(domain.MiB) || !utf8.Valid(data) {
			return output, fmt.Errorf("generation inputs must be UTF-8 with a total size up to 16 MiB: %s", file)
		}
		var operators []operatorSpan
		if filepath.Ext(file) == ".go" {
			operators, err = goComparisonSpans(file, data)
		} else {
			operators, err = kotlinComparisonSpans(ctx, kotlinHome, data)
		}
		if err != nil {
			return output, fmt.Errorf("%s: %w", file, err)
		}
		slices.SortFunc(operators, func(a, b operatorSpan) int { return a.start - b.start })
		for _, span := range operators {
			if span.start < 0 || span.end <= span.start || span.end > len(data) {
				return output, fmt.Errorf("parser returned an invalid operator span: %s", file)
			}
			edit, ok := generateComparisonEdit(file, data, span)
			if !ok {
				output.Skipped++
				continue
			}
			if len(output.Mutants) == limit {
				output.Truncated = true
				return output, nil
			}
			key := file + "\x00" + edit.Before + "\x00" + edit.After
			output.Mutants = append(output.Mutants, domain.Mutation{ID: "compare-" + mutationHash([]byte(key))[:20],
				Profile: profile, Edits: []domain.MutationEdit{edit}})
		}
	}
	return output, nil
}

var comparisonReplacements = map[string]string{
	"==": "!=", "!=": "==", "<": "<=", "<=": "<", ">": ">=", ">=": ">",
}

func goComparisonSpans(name string, data []byte) ([]operatorSpan, error) {
	files := token.NewFileSet()
	f, err := parser.ParseFile(files, name, data, parser.SkipObjectResolution|parser.ParseComments)
	if err != nil {
		return nil, err
	}
	if ast.IsGenerated(f) || strings.HasSuffix(name, "_test.go") {
		return nil, nil
	}
	var result []operatorSpan
	ast.Inspect(f, func(n ast.Node) bool {
		if expression, ok := n.(*ast.BinaryExpr); ok {
			op := expression.Op.String()
			if _, supported := comparisonReplacements[op]; supported {
				offset := files.PositionFor(expression.OpPos, false).Offset
				result = append(result, operatorSpan{offset, offset + len(op)})
			}
		}
		return true
	})
	return result, nil
}

func kotlinComparisonSpans(ctx context.Context, home string, data []byte) ([]operatorSpan, error) {
	if !filepath.IsAbs(home) {
		return nil, errors.New("Kotlin generation requires --kotlin-home pointing to a standalone compiler")
	}
	lib := filepath.Join(home, "lib")
	if _, err := os.Stat(filepath.Join(lib, "kotlin-compiler.jar")); err != nil {
		return nil, err
	}
	tmp, err := os.MkdirTemp("", "mutator-kotlin-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	helper := filepath.Join(tmp, "KotlinOperators.java")
	if err := os.WriteFile(helper, kotlinOperatorsJava, 0600); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "java", "-Xmx384m", "-XX:ActiveProcessorCount=2", "--class-path", filepath.Join(lib, "*"), helper)
	cmd.Dir, cmd.Stdin = tmp, bytes.NewReader(data)
	cmd.WaitDelay = time.Second
	var output, diagnostic boundedToolOutput
	cmd.Stdout, cmd.Stderr = &output, &diagnostic
	if err := cmd.Run(); err != nil {
		message := diagnostic.data.Bytes()
		return nil, fmt.Errorf("Kotlin parser failed: %w: %s", err, strings.TrimSpace(string(message[:min(len(message), 4096)])))
	}
	fields := strings.Fields(output.data.String())
	if len(fields)%2 != 0 {
		return nil, errors.New("invalid Kotlin parser output")
	}
	var result []operatorSpan
	for i := 0; i < len(fields); i += 2 {
		start, err1 := strconv.Atoi(fields[i])
		end, err2 := strconv.Atoi(fields[i+1])
		if err1 != nil || err2 != nil {
			return nil, errors.New("invalid Kotlin parser offsets")
		}
		result = append(result, operatorSpan{start, end})
	}
	return result, nil
}

func generateComparisonEdit(file string, data []byte, span operatorSpan) (domain.MutationEdit, bool) {
	after, ok := comparisonReplacements[string(data[span.start:span.end])]
	if !ok {
		return domain.MutationEdit{}, false
	}
	start := bytes.LastIndexByte(data[:span.start], '\n') + 1
	end := len(data)
	if offset := bytes.IndexByte(data[span.end:], '\n'); offset >= 0 {
		end = span.end + offset + 1
	}
	for range 4 {
		before := data[start:end]
		if len(before) > 4096 {
			break
		}
		if bytes.Count(data, before) == 1 {
			return domain.MutationEdit{Path: file, Before: string(before),
				After: string(data[start:span.start]) + after + string(data[span.end:end])}, true
		}
		if start == 0 {
			break
		}
		start = bytes.LastIndexByte(data[:start-1], '\n') + 1
	}
	return domain.MutationEdit{}, false
}
