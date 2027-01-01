//go:build linux

package adapters

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"path/filepath"

	"github.com/plehanov/mutator/internal/infrastructure"
)

func mutationPlanCLI(args []string, out io.Writer) error {
	f := flag.NewFlagSet("mutation plan", flag.ContinueOnError)
	f.SetOutput(out)
	workspace := f.String("workspace", ".", "workspace containing configs/host.json")
	plan := f.String("plan", "", "native mutation plan")
	base := f.String("base", "", "compare Git working tree against this revision (default HEAD)")
	coverage := f.String("coverage", "", "optional coverage manifest")
	var changed []string
	f.Func("changed", "explicit changed path relative to the plan source; repeat per path", func(path string) error {
		changed = append(changed, path)
		return nil
	})
	if err := f.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || *plan == "" {
		return errors.New("mutation plan requires --plan FILE and no positional arguments")
	}
	planPath, err := filepath.Abs(*plan)
	if err != nil {
		return err
	}
	c, err := loadConfig(filepath.Join(*workspace, "configs", "host.json"))
	if err != nil {
		return err
	}
	proposal, err := infrastructure.ProposeMutation(planPath, *base, *coverage, changed, c)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(proposal)
}
