package domain

import "testing"

func TestExternalMutationChecksExactCoverageAndExit(t *testing.T) {
	ids := []string{"change-a", "change-b"}
	good := ExternalEngineResult{Version: 1, Control: "passed", Results: []ExternalMutationItem{
		{ID: "change-a", Status: "killed"}, {ID: "change-b", Status: "equivalent"},
	}}
	r, err := InterpretExternalMutation(ids, good, 0)
	if err != nil || !r.Success || !r.Complete || r.Counts["killed"] != 1 || r.Counts["baseline_clean"] != 1 {
		t.Fatal(r, err)
	}
	if _, err := InterpretExternalMutation(ids, good, 1); err == nil {
		t.Fatal("contradictory failure exit accepted")
	}
	good.Results[1].Status = "survived"
	r, err = InterpretExternalMutation(ids, good, 1)
	if err != nil || r.Success || !r.Complete || r.Counts["survived"] != 1 {
		t.Fatal(r, err)
	}
	for _, invalid := range []ExternalEngineResult{
		{Version: 1, Control: "passed"},
		{Version: 1, Control: "passed", Results: []ExternalMutationItem{{ID: "other", Status: "killed"}}},
		{Version: 1, Control: "passed", Results: []ExternalMutationItem{{ID: "change-a", Status: "killed"}, {ID: "change-a", Status: "killed"}}},
		{Version: 1, Control: "passed", Results: []ExternalMutationItem{{ID: "change-a", Status: "unknown"}, {ID: "change-b", Status: "killed"}}},
		{Version: 1, Control: "failed", Results: []ExternalMutationItem{{ID: "change-a", Status: "killed"}}},
	} {
		if _, err := InterpretExternalMutation(ids, invalid, 0); err == nil {
			t.Fatalf("accepted invalid result: %+v", invalid)
		}
	}
	for _, selection := range [][]string{nil, {"change-a", "change-a"}, {"M0"}} {
		if _, err := InterpretExternalMutation(selection, good, 0); err == nil {
			t.Fatal("invalid selection accepted")
		}
	}
	for _, exit := range []int{-1, 2, 137} {
		if _, err := InterpretExternalMutation(ids, good, exit); err == nil {
			t.Fatal("infrastructure exit accepted")
		}
	}
	r, err = InterpretExternalMutation(ids, ExternalEngineResult{Version: 1, Control: "failed"}, 1)
	if err != nil || r.Success || !r.Complete || r.Counts["blocked"] != 2 {
		t.Fatal(r, err)
	}
}
