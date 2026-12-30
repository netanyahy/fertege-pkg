package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSourceModifier(t *testing.T) {
	for in, want := range map[string]string{
		"-src nano": "-a nano", "-au -src": "-au", "-src -au nano": "-au nano", "-a nano -src": "-a nano", "update -src -y": "update -y",
	} {
		got, src, only := splitSourceFlags(strings.Fields(in))
		if !src || only || strings.Join(got, " ") != want {
			t.Fatal(in, got)
		}
	}
	for _, in := range []string{"-s nano", "-au", "-a nano"} {
		got, src, only := splitSourceFlags(strings.Fields(in))
		if src || only || strings.Join(got, " ") != in {
			t.Fatal(in, got)
		}
	}
}
func TestSourceBlocked(t *testing.T) {
	s := &SourceInfo{}
	plan := []Package{{Name: "a", Deps: []string{"b"}, Source: s}, {Name: "b", Deps: []string{"a", "c"}, Source: s}, {Name: "c"}, {Name: "d", Source: s}}
	blocked := blockedUpdates(plan)
	if len(blocked) != 3 || blocked["d"] != "" || blocked["a"] == "" {
		t.Fatal(blocked)
	}
}
func TestSourceSettings(t *testing.T) {
	flags, jobs, e := buildSettings(parseWCLConfigContent("[build]\njobs=12\ncflags=-O3 -march=znver4 -pipe\n"))
	if e != nil || jobs != "12" || flags != "-O3 -march=znver4 -pipe" {
		t.Fatal(flags, jobs, e)
	}
	if _, _, e = buildSettings(parseWCLConfigContent("[build]\njobs=0")); e == nil {
		t.Fatal("invalid jobs accepted")
	}
}
func TestSourceIntegrity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("bad")) }))
	defer server.Close()
	cfg := parseWCLConfigContent("[pkg]\nmirrors=" + server.URL + "\nallow_insecure_http=true\nverify_sha256=false")
	e := fetchSource(&SourceInfo{SHA256: strings.Repeat("a", 64), Size: 3}, cfg, filepath.Join(t.TempDir(), "input"))
	if e == nil || !strings.Contains(e.Error(), "SHA256 mismatch") {
		t.Fatal(e)
	}
}
func TestLocalArchiveUpdate(t *testing.T) {
	path := os.Getenv("FERTEGE_TEST_CTI_ARCHIVE")
	if path == "" {
		t.Skip("requires local Cti build")
	}
	prev := targetRoot
	defer func() { targetRoot = prev }()
	targetRoot = t.TempDir()
	if err := ensureDirs(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(installedDir(), "cti.json"), []byte(`{"name":"cti","version":"git.d640fbe4324c-6","reason":"dep"}`), 0644); err != nil {
		t.Fatal(err)
	}
	p := Package{Name: "cti", Version: "git.d640fbe4324c-7", Filename: filepath.Base(path)}
	if err := installArchive(p, "", defaultWCLConfig(), path); err != nil {
		t.Fatal(err)
	}
	rec := loadInstalled()["cti"]
	if rec.Version != p.Version || rec.Reason != "dep" || len(rec.Files) == 0 {
		t.Fatal(rec)
	}
	if _, err := os.Stat(rootPath("/usr/bin/cti")); err != nil {
		t.Fatal(err)
	}
}

func TestSourceInstallDependencies(t *testing.T) {
	src := &SourceInfo{Size: 100}
	idx := &RepoIndex{Packages: []Package{
		{Name: "app", Deps: []string{"lib", "shared", "current"}, Source: src},
		{Name: "lib", Version: "2-1", Deps: []string{"shared"}, Source: src},
		{Name: "shared", Source: src},
		{Name: "current", Version: "1-1"},
	}}
	inst := map[string]InstalledRecord{"lib": {Version: "1-1"}, "current": {Version: "1-1"}}
	plan, err := sourceInstallPlan(idx, inst, []string{"app"})
	if err != nil || len(plan) != 3 || plan[0].Name != "shared" || plan[1].Name != "lib" || plan[2].Name != "app" {
		t.Fatal(plan, err)
	}
	idx.Packages[2].Source = nil
	if plan, err = sourceInstallPlan(idx, inst, []string{"app"}); err == nil || !strings.Contains(err.Error(), "shared") || plan != nil {
		t.Fatal(plan, err)
	}
}

func TestLinkerCompat(t *testing.T) {
	root := t.TempDir()
	lib, lib64, dest := filepath.Join(root, "lib"), filepath.Join(root, "lib64"), filepath.Join(root, "compat")
	for _, dir := range []string{lib, lib64} {
		if err := os.Mkdir(dir, 0755); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{lib + "/libiniparser.so.4", lib64 + "/libmnl.so.0", lib + "/libtinfo.so.6", lib64 + "/libtinfo.so", lib + "/libother.so.2"} {
		if err := os.WriteFile(path, nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	cmd := exec.Command("bash", "-ec", linkerCompat+`linker_compat "$@"; test "$LIBRARY_PATH" = "$1"`, "test", dest, lib, lib64)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for name, want := range map[string]string{"libiniparser.so": lib + "/libiniparser.so.4", "libmnl.so": lib64 + "/libmnl.so.0"} {
		if got, err := os.Readlink(filepath.Join(dest, name)); err != nil || got != want {
			t.Fatalf("%s: got %q, want %q (%v)", name, got, want, err)
		}
	}
	if entries, err := os.ReadDir(dest); err != nil || len(entries) != 2 {
		t.Fatalf("unexpected links %v: %v", entries, err)
	}
}
