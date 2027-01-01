//go:build linux

package adapters

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"

	"github.com/plehanov/mutator/internal/infrastructure"
)

func mutationGenerateMCP(args map[string]json.RawMessage) (string, error) {
	var argv []string
	for _, field := range []string{"source", "profile", "kotlin_home"} {
		raw, exists := args[field]
		if !exists {
			continue
		}
		var value string
		if err := json.Unmarshal(raw, &value); err != nil || value == "" {
			return "", fmt.Errorf("%s must be a nonempty string", field)
		}
		if field != "profile" && !filepath.IsAbs(value) {
			return "", fmt.Errorf("%s must be an absolute path", field)
		}
		flagName := field
		if field == "kotlin_home" {
			flagName = "kotlin-home"
		}
		argv = append(argv, "--"+flagName, value)
	}
	var files []string
	if err := json.Unmarshal(args["files"], &files); err != nil || len(files) == 0 {
		return "", errors.New("files must be a nonempty array of paths")
	}
	for _, file := range files {
		argv = append(argv, "--file", file)
	}
	if raw, exists := args["limit"]; exists {
		var limit int
		if err := json.Unmarshal(raw, &limit); err != nil || limit < 1 {
			return "", errors.New("limit must be a positive integer")
		}
		argv = append(argv, "--limit", fmt.Sprint(limit))
	}
	var out bytes.Buffer
	if err := mutationGenerateCLI(argv, &out); err != nil {
		return "", err
	}
	return out.String(), nil
}

func mutationGenerateCLI(args []string, out io.Writer) error {
	f := flag.NewFlagSet("mutation generate", flag.ContinueOnError)
	f.SetOutput(out)
	source := f.String("source", "", "source tree root")
	profile := f.String("profile", "", "optional profile ID for generated mutations")
	kotlinHome := f.String("kotlin-home", "", "standalone Kotlin compiler directory (required for .kt)")
	limit := f.Int("limit", 256, "maximum candidates to propose")
	var files []string
	f.Func("file", "file relative to source, repeat to select multiple files", func(file string) error {
		files = append(files, file)
		return nil
	})
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	generated, err := infrastructure.GenerateMutations(*source, files, *profile, *kotlinHome, *limit)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(generated)
}
