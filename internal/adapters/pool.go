//go:build linux

package adapters

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"

	"github.com/plehanov/mutator/internal/domain"
)

func poolCLI(args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New("usage: mutator pool sync|clean|inventory|plan|dispatch")
	}
	switch args[0] {
	case "sync", "clean":
		return poolSyncCLI(args[0], args[1:], out)
	case "__sync_pull":
		if len(args) != 1 {
			return errors.New("unexpected deployment arguments")
		}
		return poolSyncWorkerCLI(os.Stdin, out)
	case "inventory":
		return poolInventoryCLI(args[1:], out)
	case "dispatch":
		return poolDispatchCLI(args[1:], out)
	case "__task":
		if len(args) != 1 {
			return errors.New("unexpected stand task arguments")
		}
		return poolWorkerCLI(os.Stdin, out)
	case "__inspect":
		if len(args) != 1 {
			return errors.New("unexpected pool probe arguments")
		}
		return poolProbeCLI(os.Stdin, out)
	case "plan":
	default:
		return errors.New("usage: mutator pool sync|clean|inventory|plan|dispatch")
	}
	f := flag.NewFlagSet("pool plan", flag.ContinueOnError)
	f.SetOutput(out)
	path := f.String("input", "", "pool inventory and explicit workload")
	if err := f.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if f.NArg() != 0 || *path == "" {
		return errors.New("pool plan requires --input FILE")
	}
	var input domain.PoolPlanningInput
	if err := decodeFile(*path, &input); err != nil {
		return err
	}
	result, err := domain.PlanPool(input)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(result)
}
