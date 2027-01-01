//go:build linux

package infrastructure

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/plehanov/mutator/internal/domain"
)

type coverageManifest struct {
	Version int               `json:"version"`
	Sources map[string]string `json:"sources"`
	Reports []coverageReport  `json:"reports"`
}

type coverageReport struct {
	Test         string `json:"test"`
	Format       string `json:"format"`
	Path         string `json:"path"`
	StripPrefix  string `json:"strip_prefix,omitempty"`
	SourcePrefix string `json:"source_prefix,omitempty"`
}

type MutationCandidateCoverage struct {
	Tests           []string `json:"tests"`
	SuggestedOrder  []string `json:"suggested_order"`
	UnverifiedPaths []string `json:"unverified_paths"`
}

type coverageSpan struct{ start, end int }

type coverageAnchor struct {
	candidate int
	edit      domain.MutationEdit
	span      coverageSpan
}

func mutationCoverageCandidate(p domain.MutationPlan, mutant domain.Mutation) MutationCandidate {
	c := MutationCandidate{ID: mutant.ID, Profile: mutant.Profile, Tests: []string{}}
	for _, test := range domain.MutationTestsFor(domain.EffectiveMutationProfile(p, mutant.Profile).Tests, mutant) {
		c.Tests = append(c.Tests, test.ID)
	}
	return c
}

// PrioritizeMutationCoverage updates only the selected run's test order.
func PrioritizeMutationCoverage(plan domain.MutationPlan, selected []string, manifest string) (domain.MutationPlan, error) {
	index := domain.IndexMutations(plan)
	candidates := make([]MutationCandidate, 0, len(selected))
	for _, id := range selected {
		m, ok := index[id]
		if !ok {
			return plan, fmt.Errorf("unknown mutant: %s", id)
		}
		candidates = append(candidates, mutationCoverageCandidate(plan, m))
	}
	if err := addMutationCoverage(manifest, plan.Source, plan, candidates); err != nil {
		return plan, err
	}
	priority := make(map[string][]string, len(candidates))
	for _, c := range candidates {
		if len(c.Coverage.Tests) > 0 {
			priority[c.ID] = c.Coverage.SuggestedOrder
		}
	}
	plan.Mutants = slices.Clone(plan.Mutants)
	for i, m := range plan.Mutants {
		if ordered, ok := priority[m.ID]; ok {
			plan.Mutants[i].PriorityTests = ordered
		}
	}
	return plan, nil
}

// Coverage can prioritize a test, but absence of a hit never excludes it.
func addMutationCoverage(filename, source string, plan domain.MutationPlan, candidates []MutationCandidate) error {
	var manifest coverageManifest
	if err := decodeFile(filename, &manifest); err != nil {
		return err
	}
	if manifest.Version != 1 || len(manifest.Sources) == 0 || len(manifest.Reports) == 0 || len(manifest.Reports) > 256 {
		return errors.New("coverage manifest requires version=1, source hashes and 1..256 reports")
	}
	for name, hash := range manifest.Sources {
		if _, err := hex.DecodeString(hash); err != nil || len(hash) != 64 || !domain.MutationRelativePath(name) {
			return fmt.Errorf("invalid coverage source or SHA256: %q", name)
		}
	}
	known := make(map[string]bool, len(plan.Tests))
	for _, test := range plan.Tests {
		known[test.ID] = true
	}
	targets := make(map[string][]coverageAnchor)
	index := domain.IndexMutations(plan)
	for i := range candidates {
		candidate := &candidates[i]
		candidate.Coverage = &MutationCandidateCoverage{Tests: []string{}, SuggestedOrder: []string{}, UnverifiedPaths: []string{}}
		edits := index[candidate.ID].Edits
		counts := make(map[string]int, len(edits))
		for _, edit := range edits {
			counts[edit.Path]++
		}
		for _, edit := range edits {
			// A later edit may refer to a line created by an earlier edit.
			if counts[edit.Path] > 1 {
				if !slices.Contains(candidate.Coverage.UnverifiedPaths, edit.Path) {
					candidate.Coverage.UnverifiedPaths = append(candidate.Coverage.UnverifiedPaths, edit.Path)
				}
				continue
			}
			targets[edit.Path] = append(targets[edit.Path], coverageAnchor{candidate: i, edit: edit})
		}
	}
	for name, anchors := range targets {
		b, _, err := mutationRead(source, name)
		if err != nil {
			return err
		}
		if !strings.EqualFold(manifest.Sources[name], mutationHash(b)) {
			for _, anchor := range anchors {
				c := candidates[anchor.candidate].Coverage
				c.UnverifiedPaths = append(c.UnverifiedPaths, name)
			}
			delete(targets, name)
			continue
		}
		for i := range anchors {
			edit := anchors[i].edit
			offset := bytes.Index(b, []byte(edit.Before))
			if offset < 0 || bytes.Count(b, []byte(edit.Before)) != 1 {
				return fmt.Errorf("coverage anchor changed during planning: %s", name)
			}
			line := 1 + bytes.Count(b[:offset], []byte{'\n'})
			last := line + strings.Count(strings.TrimSuffix(edit.Before, "\n"), "\n")
			anchors[i].span = coverageSpan{line, last}
		}
	}
	hits := make([]map[string]bool, len(candidates))
	for _, report := range manifest.Reports {
		if !known[report.Test] {
			return fmt.Errorf("coverage references unknown test %q", report.Test)
		}
		if report.Path == "" || (report.SourcePrefix != "" && !domain.MutationRelativePath(report.SourcePrefix)) ||
			(report.StripPrefix != "" && !domain.MutationRelativePath(report.StripPrefix)) {
			return fmt.Errorf("invalid coverage paths for %s", report.Test)
		}
		visit := func(name string, span coverageSpan) {
			if report.StripPrefix != "" {
				var ok bool
				name, ok = strings.CutPrefix(name, report.StripPrefix+"/")
				if !ok {
					return
				}
			}
			if !domain.MutationRelativePath(name) {
				return
			}
			if report.SourcePrefix != "" {
				name = report.SourcePrefix + "/" + name
			}
			for _, anchor := range targets[name] {
				if anchor.span.start <= span.end && span.start <= anchor.span.end {
					if hits[anchor.candidate] == nil {
						hits[anchor.candidate] = map[string]bool{}
					}
					hits[anchor.candidate][report.Test] = true
				}
			}
		}
		if err := readCoverageReport(filepath.Dir(filename), report, visit); err != nil {
			return fmt.Errorf("coverage for %s: %w", report.Test, err)
		}
	}
	for i, candidate := range candidates {
		c := candidate.Coverage
		for _, test := range candidate.Tests {
			if hits[i][test] {
				c.Tests = append(c.Tests, test)
			}
		}
		c.SuggestedOrder = append(c.SuggestedOrder, c.Tests...)
		for _, test := range candidate.Tests {
			if !hits[i][test] {
				c.SuggestedOrder = append(c.SuggestedOrder, test)
			}
		}
		sort.Strings(c.UnverifiedPaths)
	}
	return nil
}

func readCoverageReport(dir string, report coverageReport, visit func(string, coverageSpan)) error {
	name := report.Path
	if !filepath.IsAbs(name) {
		name = filepath.Join(dir, name)
	}
	info, err := os.Stat(name)
	if err != nil {
		return err
	}
	const limit = 32 * domain.MiB
	if !info.Mode().IsRegular() || info.Size() > limit {
		return errors.New("coverage report must be a regular file of at most 32 MiB")
	}
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	reader := &io.LimitedReader{R: f, N: limit + 1}
	switch report.Format {
	case "go-cover":
		err = parseGoCoverage(reader, visit)
	case "jacoco":
		err = parseJacocoCoverage(reader, visit)
	default:
		return fmt.Errorf("unsupported coverage format: %q", report.Format)
	}
	if reader.N == 0 {
		return errors.New("coverage report exceeds 32 MiB")
	}
	return err
}

var goCoverageLine = regexp.MustCompile(`^(.+):([0-9]+)\.[0-9]+,([0-9]+)\.[0-9]+ [0-9]+ ([0-9]+)$`)

func parseGoCoverage(r io.Reader, visit func(string, coverageSpan)) error {
	s := bufio.NewScanner(r)
	if !s.Scan() || (s.Text() != "mode: set" && s.Text() != "mode: count" && s.Text() != "mode: atomic") {
		return errors.New("missing Go coverprofile mode")
	}
	for s.Scan() {
		m := goCoverageLine.FindStringSubmatch(s.Text())
		if m == nil {
			return errors.New("invalid Go coverprofile range")
		}
		start, err1 := strconv.Atoi(m[2])
		end, err2 := strconv.Atoi(m[3])
		count, err3 := strconv.ParseUint(m[4], 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || start < 1 || end < start {
			return errors.New("invalid Go coverprofile numbers")
		}
		if count > 0 {
			visit(m[1], coverageSpan{start, end})
		}
	}
	return s.Err()
}

func parseJacocoCoverage(r io.Reader, visit func(string, coverageSpan)) error {
	decoder := xml.NewDecoder(r)
	var nodes []string
	var pkg, file string
	foundReport := false
	for {
		token, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			if !foundReport {
				return errors.New("missing JaCoCo report root")
			}
			return nil
		}
		if err != nil {
			return err
		}
		switch t := token.(type) {
		case xml.StartElement:
			name := t.Name.Local
			parent := ""
			if len(nodes) > 0 {
				parent = nodes[len(nodes)-1]
			} else {
				if foundReport || name != "report" {
					return errors.New("invalid JaCoCo report root")
				}
				foundReport = true
			}
			nodes = append(nodes, name)
			switch {
			case name == "package" && (parent == "report" || parent == "group"):
				pkg = coverageAttr(t, "name")
			case name == "sourcefile" && parent == "package":
				file = coverageAttr(t, "name")
			case name == "line" && parent == "sourcefile":
				line, e1 := strconv.Atoi(coverageAttr(t, "nr"))
				instructions, e2 := strconv.Atoi(coverageAttr(t, "ci"))
				if e1 != nil || e2 != nil || line < 1 || instructions < 0 || file == "" || path.Base(file) != file ||
					(pkg != "" && !domain.MutationRelativePath(pkg)) || !domain.MutationRelativePath(file) {
					return errors.New("invalid JaCoCo source line")
				}
				if instructions > 0 {
					visit(path.Join(pkg, file), coverageSpan{line, line})
				}
			}
		case xml.EndElement:
			nodes = nodes[:len(nodes)-1]
			switch t.Name.Local {
			case "package":
				pkg = ""
			case "sourcefile":
				file = ""
			}
		}
	}
}

func coverageAttr(t xml.StartElement, name string) string {
	for _, attr := range t.Attr {
		if attr.Name.Local == name {
			return attr.Value
		}
	}
	return ""
}
