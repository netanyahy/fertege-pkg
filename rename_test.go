package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestFollowRenames(t *testing.T) {
	oldRoot := targetRoot
	defer func() { targetRoot = oldRoot }()
	targetRoot = t.TempDir()
	if err := os.MkdirAll(installedDir(), 0755); err != nil {
		t.Fatal(err)
	}
	idx := &RepoIndex{Packages: []Package{{Name: "code", Category: "wcl", PreviousNames: []string{"vscode-bin", "vscode"}, Version: "2-1"}}}
	r := InstalledRecord{Name: "vscode-bin", Version: "1-1", Filename: "vscode-bin-1-x86_64-1.txz", Files: []string{"/opt/bin"}, Reason: "explicit"}
	raw, _ := json.Marshal(r)
	if err := saveRecord(filepath.Join(installedDir(), r.Name+".json"), raw); err != nil {
		t.Fatal(err)
	}
	args := []string{r.Name}
	inst := loadInstalled()
	if err := migrateNames(idx, inst, args); err != nil {
		t.Fatal(err)
	}
	if len(inst) != 1 || !reflect.DeepEqual(inst, loadInstalled()) || inst["code"].Reason != "explicit" || inst["code"].Files[0] != "/opt/bin" || args[0] != "code" {
		t.Fatal(inst, args)
	}
	for _, a := range [][]string{args, nil} {
		plan, err := updatePlan(idx, inst, a)
		if err != nil || len(plan) != 1 || plan[0].Name != "code" {
			t.Fatal(plan, err)
		}
	}
	idx.Packages[0].Version = "1-1"
	if plan, err := updatePlan(idx, inst, nil); err != nil || len(plan) != 0 {
		t.Fatal(plan, err)
	}
	idx.Packages[0].PreviousNames = []string{"../bad"}
	if migrateNames(idx, inst, nil) == nil {
		t.Fatal("unsafe name")
	}
}
