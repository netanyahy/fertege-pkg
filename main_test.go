package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestUpdateDeps(t *testing.T) {
	idx := &RepoIndex{Packages: []Package{{Name: "xorg", Version: "1", Deps: []string{"driver"}}, {Name: "driver", Version: "1", Deps: []string{"input"}}, {Name: "input", Version: "1", Deps: []string{"driver"}}}}
	inst := map[string]InstalledRecord{"xorg": {Version: "1"}, "driver": {Version: "1"}}
	for _, args := range [][]string{nil, {"xorg"}, {"all"}} {
		plan, err := updatePlan(idx, inst, args)
		if err != nil || len(plan) != 1 || plan[0].Name != "input" {
			t.Fatal(plan, err)
		}
	}
	plan, err := resolveDeps(idx, inst, []string{"xorg"}, true)
	if err != nil || len(plan) != 2 || plan[1].Name != "xorg" {
		t.Fatal(plan, err)
	}
	idx.Packages[0].Version = "2"
	delete(inst, "driver")
	plan, err = updatePlan(idx, inst, nil)
	if err != nil || len(plan) != 3 || plan[0].Name != "input" || plan[1].Name != "driver" || plan[2].Name != "xorg" {
		t.Fatal(plan, err)
	}
	idx.Packages = idx.Packages[:2]
	if _, err = updatePlan(idx, inst, nil); err == nil {
		t.Fatal("missing dependency accepted")
	}
}
func TestEmptyRecord(t *testing.T) {
	prev := targetRoot
	defer func() { targetRoot = prev }()
	targetRoot = t.TempDir()
	if err := os.MkdirAll(installedDir(), 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(installedDir(), "vte.json")
	if err := os.WriteFile(path, nil, 0644); err != nil {
		t.Fatal(err)
	}
	inst := loadInstalled()
	idx := &RepoIndex{Packages: []Package{{Name: "vte", Version: "1"}, {Name: "other", Version: "1"}}}
	recoverEmptyRecords(idx, inst)
	plan, err := updatePlan(idx, inst, nil)
	if err != nil || len(plan) != 1 || plan[0].Name != "vte" {
		t.Fatal(plan, err)
	}
	if err := saveRecord(path, []byte(`{"name":"vte","version":"1"}`)); err != nil {
		t.Fatal(err)
	}
	if loadInstalled()["vte"].Version != "1" {
		t.Fatal("record not saved")
	}
}

func TestRemoveCleanup(t *testing.T) {
	prev := targetRoot
	defer func() { targetRoot = prev }()
	targetRoot = t.TempDir()

	if err := os.MkdirAll(installedDir(), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cacheDir(), 0755); err != nil {
		t.Fatal(err)
	}
	// Create nested package files, a shared file, and a cached archive.
	pkgDir := rootPath("/usr/share/demo/sub")
	if err := os.MkdirAll(pkgDir, 0755); err != nil {
		t.Fatal(err)
	}
	pkgFile := filepath.Join(pkgDir, "file.txt")
	sharedFile := rootPath("/usr/share/demo/shared.txt")
	if err := os.WriteFile(pkgFile, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sharedFile, []byte("s"), 0644); err != nil {
		t.Fatal(err)
	}
	cacheFile := filepath.Join(cacheDir(), "demo-1.0.txz")
	if err := os.WriteFile(cacheFile, []byte("txz"), 0644); err != nil {
		t.Fatal(err)
	}
	// Symlink mimicking a doinst.sh link
	symPath := rootPath("/usr/share/demo/sub/file.link")
	if err := os.Symlink("file.txt", symPath); err != nil {
		t.Fatal(err)
	}

	recA := `{"name":"demo","version":"1.0","filename":"demo-1.0.txz","files":["/usr/share/demo/sub/file.txt","/usr/share/demo/sub/file.link","/usr/share/demo/shared.txt"]}`
	recB := `{"name":"other","version":"1.0","files":["/usr/share/demo/shared.txt"]}`
	if err := saveRecord(filepath.Join(installedDir(), "demo.json"), []byte(recA)); err != nil {
		t.Fatal(err)
	}
	if err := saveRecord(filepath.Join(installedDir(), "other.json"), []byte(recB)); err != nil {
		t.Fatal(err)
	}

	inst := loadInstalled()
	removed, prunedDirs, cacheRemoved, err := removePackageRecord("demo", inst)
	if err != nil {
		t.Fatal(err)
	}
	if removed != 2 {
		t.Fatalf("expected 2 removed files (skipping shared), got %d", removed)
	}
	if prunedDirs != 1 {
		t.Fatalf("expected 1 pruned empty dir (/usr/share/demo/sub), got %d", prunedDirs)
	}
	if !cacheRemoved {
		t.Fatal("expected cached archive to be removed")
	}
	if _, err := os.Lstat(pkgDir); !os.IsNotExist(err) {
		t.Fatal("empty subdir should have been removed")
	}
	if _, err := os.Stat(sharedFile); err != nil {
		t.Fatal("shared file owned by other package should remain")
	}
	if _, err := os.Stat(cacheFile); !os.IsNotExist(err) {
		t.Fatal("cache file should have been removed")
	}
	if _, err := os.Stat(filepath.Join(installedDir(), "demo.json")); !os.IsNotExist(err) {
		t.Fatal("installed record should have been removed")
	}
}

func TestResolveRemoveDeps(t *testing.T) {
	idx := &RepoIndex{Packages: []Package{
		{Name: "app", Version: "1", Deps: []string{"liba", "shared", "expl", "bash"}},
		{Name: "liba", Version: "1", Deps: []string{"libb"}},
		{Name: "libb", Version: "1"},
		{Name: "shared", Version: "1"},
		{Name: "expl", Version: "1"},
		{Name: "bash", Version: "1"},
		{Name: "other", Version: "1", Deps: []string{"shared"}},
	}}
	inst := map[string]InstalledRecord{
		"app":    {Name: "app", Reason: "explicit"},
		"liba":   {Name: "liba", Reason: "dep"},
		"libb":   {Name: "libb", Reason: "dep"},
		"shared": {Name: "shared", Reason: "dep"},
		"expl":   {Name: "expl", Reason: "explicit"},
		"bash":   {Name: "bash", Reason: "dep"},
		"other":  {Name: "other", Reason: "explicit"},
	}

	plan, autoDeps := resolveRemoveDeps(idx, inst, []string{"app"})
	want := []string{"app", "liba", "libb"}
	if len(plan) != len(want) {
		t.Fatalf("unexpected -rs plan: got %v, want %v", plan, want)
	}
	for i := range want {
		if plan[i] != want[i] {
			t.Fatalf("plan[%d]: got %q, want %q (full: %v)", i, plan[i], want[i], plan)
		}
	}
	if autoDeps["app"] || !autoDeps["liba"] || !autoDeps["libb"] {
		t.Fatalf("unexpected autoDeps map: %v", autoDeps)
	}
}

func TestWCLConfigParsingAndFallback(t *testing.T) {
	prevRoot := targetRoot
	prevCustom := customConfigPath
	defer func() {
		targetRoot = prevRoot
		customConfigPath = prevCustom
	}()
	targetRoot = t.TempDir()
	customConfigPath = ""

	etcDir := rootPath("/etc")
	if err := os.MkdirAll(etcDir, 0755); err != nil {
		t.Fatal(err)
	}

	// 1. Legacy /etc/fertege.conf fallback when /etc/wcl.conf does not exist
	legacy := "repo=http://10.0.0.5\nfallback_ip=10.0.0.6\n"
	if err := os.WriteFile(legacyConfigFile(), []byte(legacy), 0644); err != nil {
		t.Fatal(err)
	}
	cfg := loadWCLConfig()
	if cfg.SourcePath != legacyConfigFile() || cfg.Pkg.Mirrors[0] != "http://10.0.0.5" || cfg.Pkg.FallbackIP != "10.0.0.6" {
		t.Fatalf("legacy config failed: %+v", cfg.Pkg)
	}

	// 2. Global /etc/wcl.conf overrides legacy and parses all sections + options
	conf := `
[system]
hostname = wcl-box
branch = testing # inline comment

[pkg]
mirrors = https://pkg.ptzcats.ru, 192.168.5.45
fallback_ip = 192.168.5.45
allow_insecure_http = true
connect_timeout = 3
timeout = 90
retries = 1
parallel_downloads = 6
verify_sha256 = true
auto_sync = true
sync_ttl = 1800
keep_cache = true
cache_max_mb = 250
auto_confirm = true
clean_orphans = true
ignore_pkg = kernel, nvidia
hold_pkg = my-app, glibc
protected_paths = /etc/custom.conf, /opt/keep
no_extract = usr/share/doc/*, *.a
run_doinst = false
run_ldconfig = false
color = never
progress_style = simple
log_file = /var/log/test-wcl.log

[desktop]
wm = dwm
`
	if err := os.WriteFile(globalConfigFile(), []byte(conf), 0644); err != nil {
		t.Fatal(err)
	}
	cfg = loadWCLConfig()
	if cfg.SourcePath != globalConfigFile() {
		t.Fatalf("expected global config, got %s", cfg.SourcePath)
	}
	if cfg.Sections["system"]["branch"] != "testing" || cfg.Sections["desktop"]["wm"] != "dwm" {
		t.Fatalf("sections parsed wrong: %+v", cfg.Sections)
	}
	if len(cfg.Pkg.Mirrors) != 2 || cfg.Pkg.Mirrors[0] != "https://pkg.ptzcats.ru" || cfg.Pkg.Mirrors[1] != "http://192.168.5.45" {
		t.Fatalf("mirrors parsed wrong: %v", cfg.Pkg.Mirrors)
	}
	if cfg.Pkg.ParallelDownloads != 6 || !cfg.Pkg.AutoSync || cfg.Pkg.SyncTTL != 1800 || !cfg.Pkg.KeepCache || cfg.Pkg.CacheMaxMB != 250 {
		t.Fatalf("numeric/bool options wrong: %+v", cfg.Pkg)
	}
	if !cfg.Pkg.AutoConfirm || !cfg.Pkg.CleanOrphans || cfg.Pkg.RunDoinst || cfg.Pkg.RunLdconfig {
		t.Fatalf("behavior options wrong: %+v", cfg.Pkg)
	}
	if !cfg.Pkg.IgnorePkg["kernel"] || !cfg.Pkg.IgnorePkg["nvidia"] || !cfg.Pkg.HoldPkg["my-app"] {
		t.Fatalf("ignore/hold wrong: %+v %+v", cfg.Pkg.IgnorePkg, cfg.Pkg.HoldPkg)
	}
	if !isProtected("foo", "etc/wcl.conf") || !isProtected("foo", "etc/custom.conf") || !isProtected("foo", "opt/keep/sub") {
		t.Fatal("protected_paths failed")
	}
	if !matchNoExtract("usr/share/doc/foo/README", cfg.Pkg.NoExtract) || !matchNoExtract("usr/lib/libfoo.a", cfg.Pkg.NoExtract) || matchNoExtract("usr/bin/foo", cfg.Pkg.NoExtract) {
		t.Fatal("no_extract matching failed")
	}

	// 3. ignore_pkg skips ignored package in bulk updatePlan
	idx := &RepoIndex{Packages: []Package{
		{Name: "kernel", Version: "2"},
		{Name: "app", Version: "2"},
	}}
	inst := map[string]InstalledRecord{
		"kernel": {Name: "kernel", Version: "1"},
		"app":    {Name: "app", Version: "1"},
	}
	plan, err := updatePlan(idx, inst, nil)
	if err != nil || len(plan) != 1 || plan[0].Name != "app" {
		t.Fatalf("ignore_pkg did not skip kernel: plan=%v err=%v", plan, err)
	}

	// 4. hold_pkg prevents orphan removal in resolveRemoveDeps
	idx2 := &RepoIndex{Packages: []Package{
		{Name: "top", Version: "1", Deps: []string{"my-app", "libx"}},
		{Name: "my-app", Version: "1"},
		{Name: "libx", Version: "1"},
	}}
	inst2 := map[string]InstalledRecord{
		"top":    {Name: "top", Reason: "explicit"},
		"my-app": {Name: "my-app", Reason: "dep"},
		"libx":   {Name: "libx", Reason: "dep"},
	}
	rmPlan, _ := resolveRemoveDeps(idx2, inst2, []string{"top"})
	if len(rmPlan) != 2 || rmPlan[0] != "top" || rmPlan[1] != "libx" {
		t.Fatalf("hold_pkg did not protect my-app: %v", rmPlan)
	}

	// 5. appendLog writes to configured log_file
	appendLog(cfg, "TEST", "hello wcl.conf")
	logBytes, err := os.ReadFile(rootPath("/var/log/test-wcl.log"))
	if err != nil || !strings.Contains(string(logBytes), "[TEST] hello wcl.conf") {
		t.Fatalf("appendLog failed: %v %q", err, string(logBytes))
	}
}

func TestMirrorFailover(t *testing.T) {
	prevIdx := activeMirrorIdx
	defer func() { activeMirrorIdx = prevIdx }()
	activeMirrorIdx = -1

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "mirror down", http.StatusServiceUnavailable)
	}))
	defer bad.Close()

	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer good.Close()

	cfg := defaultWCLConfig()
	cfg.Pkg.Mirrors = []string{bad.URL, good.URL}
	cfg.Pkg.FallbackIP = ""
	cfg.Pkg.Retries = 0

	resp, used, err := httpGetFromMirrors(cfg, "index.json")
	if err != nil {
		t.Fatalf("failover failed: %v", err)
	}
	resp.Body.Close()
	if !strings.HasPrefix(used, good.URL) || activeMirrorIdx != 1 {
		t.Fatalf("expected failover to good mirror (%s), got %s (idx=%d)", good.URL, used, activeMirrorIdx)
	}
}

func TestAutoGenerateWCLConf(t *testing.T) {
	prevRoot := targetRoot
	prevCustom := customConfigPath
	defer func() {
		targetRoot = prevRoot
		customConfigPath = prevCustom
	}()
	targetRoot = t.TempDir()
	customConfigPath = ""

	_ = os.MkdirAll(rootPath("/etc"), 0755)
	_ = os.MkdirAll(rootPath("/usr/bin"), 0755)
	_ = os.WriteFile(rootPath("/etc/hostname"), []byte("friend-pc\n"), 0644)
	_ = os.WriteFile(rootPath("/etc/fertege.conf"), []byte("repo=http://10.20.30.40\nfallback_ip=10.20.30.41\n"), 0644)
	_ = os.WriteFile(rootPath("/usr/bin/startfluxbox"), []byte("#!/bin/sh\n"), 0755)
	_ = os.WriteFile(rootPath("/usr/bin/pipewire"), []byte("#!/bin/sh\n"), 0755)

	if err := ensureGlobalWCLConf(true); err != nil {
		t.Fatal(err)
	}
	cfg := loadWCLConfig()
	if cfg.SourcePath != globalConfigFile() {
		t.Fatalf("expected generated /etc/wcl.conf, got %s", cfg.SourcePath)
	}
	if cfg.Pkg.Mirrors[0] != "http://10.20.30.40" || cfg.Pkg.FallbackIP != "10.20.30.41" {
		t.Fatalf("legacy repo migration failed: %+v", cfg.Pkg)
	}
	if cfg.Sections["system"]["hostname"] != "friend-pc" || cfg.Sections["desktop"]["wm"] != "fluxbox" || cfg.Sections["desktop"]["audio"] != "pipewire" {
		t.Fatalf("auto-detected system settings wrong: %+v", cfg.Sections)
	}
}

func TestSanitizeStagePermissionsAndTopEntries(t *testing.T) {
	stage := t.TempDir()
	_ = os.MkdirAll(filepath.Join(stage, "usr/share/locale"), 0755)
	_ = os.MkdirAll(filepath.Join(stage, "install"), 0755)
	_ = os.WriteFile(filepath.Join(stage, "usr/share/locale/test.mo"), []byte("x"), 0644)
	_ = os.WriteFile(filepath.Join(stage, "install/slack-desc"), []byte("desc"), 0644)
	_ = os.Chmod(stage, 0700)
	_ = os.Chmod(filepath.Join(stage, "usr"), 0700)
	_ = os.Chmod(filepath.Join(stage, "usr/share/locale"), 0700)

	sanitizeStagePermissions(stage)

	for _, p := range []string{stage, filepath.Join(stage, "usr"), filepath.Join(stage, "usr/share/locale")} {
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != 0755 {
			t.Fatalf("expected 0755 on %s, got %04o", p, fi.Mode().Perm())
		}
	}
	items, err := collectStageTopEntries(stage)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0] != "usr" {
		t.Fatalf("expected [usr], got %v", items)
	}
}
