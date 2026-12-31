package domain

import (
	"errors"
	"fmt"
	"sort"
)

// Selection объединяет участников; Match требует все ключи и любое значение
// внутри ключа. Exclude исключает указанные тесты из результата.
type Selection struct {
	Tests   []string            `json:"tests,omitempty"`
	Groups  []string            `json:"groups,omitempty"`
	Match   map[string][]string `json:"match,omitempty"`
	Exclude []string            `json:"exclude,omitempty"`
}

type Catalog struct {
	Version int                  `json:"version"`
	Tests   []Job                `json:"tests"`
	Groups  map[string]Selection `json:"groups,omitempty"`
}

func ResolveCatalog(c Catalog, selection Selection, batch string) ([]Job, error) {
	if c.Version != 1 || !safeID.MatchString(batch) {
		return nil, errors.New("catalog version must be 1; batch must be a safe identifier")
	}
	tests := map[string]Job{}
	for _, j := range c.Tests {
		if err := ValidateJob(j); err != nil {
			return nil, fmt.Errorf("test %s: %w", j.ID, err)
		}
		if _, exists := tests[j.ID]; exists {
			return nil, fmt.Errorf("duplicate test: %s", j.ID)
		}
		tests[j.ID] = j
	}
	for name := range c.Groups {
		if !safeID.MatchString(name) {
			return nil, fmt.Errorf("invalid group: %s", name)
		}
	}
	var expand func(Selection, map[string]bool) (map[string]bool, error)
	expand = func(sel Selection, visiting map[string]bool) (map[string]bool, error) {
		out := map[string]bool{}
		for _, id := range sel.Tests {
			if _, exists := tests[id]; !exists {
				return nil, fmt.Errorf("unknown test: %s", id)
			}
			out[id] = true
		}
		for _, name := range sel.Groups {
			group, exists := c.Groups[name]
			if !exists {
				return nil, fmt.Errorf("unknown group: %s", name)
			}
			if visiting[name] {
				return nil, fmt.Errorf("cyclic group: %s", name)
			}
			visiting[name] = true
			members, err := expand(group, visiting)
			delete(visiting, name)
			if err != nil {
				return nil, err
			}
			for id := range members {
				out[id] = true
			}
		}
		if len(sel.Match) > 0 {
			for id, j := range tests {
				match := true
				for key, values := range sel.Match {
					keyMatch := false
					for _, want := range values {
						for _, have := range j.Labels[key] {
							keyMatch = keyMatch || want == have
						}
					}
					match = match && keyMatch
				}
				if match {
					out[id] = true
				}
			}
		}
		for _, id := range sel.Exclude {
			if _, exists := tests[id]; !exists {
				return nil, fmt.Errorf("unknown excluded test: %s", id)
			}
			delete(out, id)
		}
		return out, nil
	}
	// Проверка всего каталога обнаруживает ошибки в невыбранных группах.
	for name, group := range c.Groups {
		if _, err := expand(group, map[string]bool{name: true}); err != nil {
			return nil, err
		}
	}
	if len(selection.Tests)+len(selection.Groups)+len(selection.Match) == 0 {
		return nil, errors.New("empty selection; specify groups, tests, labels or explicit --all")
	}
	selected, err := expand(selection, map[string]bool{})
	if err != nil {
		return nil, err
	}
	// Зависимости выбираются явно: исключения не отменяются автоматически.
	for id := range selected {
		for _, dep := range tests[id].DependsOn {
			if !selected[dep] {
				return nil, fmt.Errorf("%s requires unselected dependency %s", id, dep)
			}
		}
	}
	if len(selected) == 0 {
		return nil, errors.New("selection is empty; refusing to run the entire catalog")
	}
	ids := make([]string, 0, len(selected))
	for id := range selected {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var out []Job
	for _, id := range ids {
		j := tests[id]
		j.TestID, j.Batch, j.ID = id, batch, batch+"."+id
		j.DependsOn = append([]string(nil), j.DependsOn...)
		for i, dep := range j.DependsOn {
			j.DependsOn[i] = batch + "." + dep
		}
		if err := ValidateJob(j); err != nil {
			return nil, fmt.Errorf("resolved %s: %w", id, err)
		}
		out = append(out, j)
	}
	return out, nil
}

type BatchManifest struct {
	Version int    `json:"version"`
	ID      string `json:"id"`
	Jobs    []Job  `json:"jobs"`
}
