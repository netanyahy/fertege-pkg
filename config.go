// SPDX-License-Identifier: BSD-2-Clause
// Copyright (c) 2026 zhenya (White Cat Linux)

package main

import (
	"bufio"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

type PkgConfig struct {
	Mirrors           []string
	FallbackIP        string
	AllowInsecureHTTP bool
	Proxy             string
	ConnectTimeout    int
	Timeout           int
	Retries           int
	ParallelDownloads int
	VerifySHA256      bool
	UseSrc            bool
	AutoSync          bool
	SyncTTL           int
	KeepCache         bool
	CacheMaxMB        int
	CustomRepo        string
	AutoConfirm       bool
	CleanOrphans      bool
	IgnorePkg         map[string]bool
	HoldPkg           map[string]bool
	ProtectedPaths    []string
	NoExtract         []string
	RunDoinst         bool
	RunLdconfig       bool
	Color             string
	ProgressStyle     string
	LogFile           string
	HooksDir          string
}

type WCLConfig struct {
	SourcePath   string
	Sections     map[string]map[string]string
	SectionOrder []string
	Pkg          PkgConfig
}

var (
	customConfigPath string
	activeMirrorIdx  = -1
)

func globalConfigFile() string { return rootPath("/etc/wcl.conf") }
func legacyConfigFile() string { return rootPath("/etc/fertege.conf") }

func defaultWCLConfig() *WCLConfig {
	return &WCLConfig{
		Sections: make(map[string]map[string]string),
		Pkg: PkgConfig{
			Mirrors:           []string{defaultRepoURL},
			FallbackIP:        defaultFallbackIP,
			AllowInsecureHTTP: true,
			ConnectTimeout:    5,
			Timeout:           120,
			Retries:           2,
			ParallelDownloads: 4,
			VerifySHA256:      true,
			AutoSync:          false,
			SyncTTL:           3600,
			KeepCache:         false,
			CacheMaxMB:        500,
			AutoConfirm:       false,
			CleanOrphans:      false,
			IgnorePkg:         make(map[string]bool),
			HoldPkg:           make(map[string]bool),
			RunDoinst:         true,
			RunLdconfig:       true,
			Color:             "auto",
			ProgressStyle:     "bar",
			LogFile:           "/var/log/fertege.log",
			HooksDir:          "/etc/fertege.d/hooks",
		},
	}
}

func stripInlineComment(s string) string {
	inSingle := false
	inDouble := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\'' && !inDouble {
			inSingle = !inSingle
		} else if c == '"' && !inSingle {
			inDouble = !inDouble
		} else if !inSingle && !inDouble && (c == '#' || c == ';') {
			if i == 0 || s[i-1] == ' ' || s[i-1] == '\t' {
				return strings.TrimSpace(s[:i])
			}
		}
	}
	return strings.TrimSpace(s)
}

func unquoteValue(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 {
		if (v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'') {
			return v[1 : len(v)-1]
		}
	}
	return v
}

func parseList(v string) []string {
	if strings.TrimSpace(v) == "" {
		return nil
	}
	fields := strings.FieldsFunc(v, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	})
	var out []string
	seen := make(map[string]bool, len(fields))
	for _, f := range fields {
		f = strings.TrimSpace(f)
		if f != "" && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

func parseBool(v string, fallback bool) bool {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func parseIntRange(v string, fallback, minVal, maxVal int) int {
	n, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return fallback
	}
	if n < minVal {
		return minVal
	}
	if maxVal > 0 && n > maxVal {
		return maxVal
	}
	return n
}

func normalizeMirrorURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "http://") || strings.HasPrefix(s, "https://") {
		return strings.TrimRight(s, "/")
	}
	// Bare host or IP (e.g. 192.168.5.45 or pkg.ptzcats.ru:8080)
	return "http://" + strings.TrimRight(s, "/")
}

func parseWCLConfigContent(content string) *WCLConfig {
	cfg := defaultWCLConfig()
	section := ""
	seenSection := make(map[string]bool)

	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.Contains(line, "]") {
			end := strings.IndexByte(line, ']')
			section = strings.ToLower(strings.TrimSpace(line[1:end]))
			if section != "" && !seenSection[section] {
				seenSection[section] = true
				cfg.SectionOrder = append(cfg.SectionOrder, section)
				cfg.Sections[section] = make(map[string]string)
			}
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(line[:eq]))
		val := unquoteValue(stripInlineComment(line[eq+1:]))
		if key == "" {
			continue
		}

		// Legacy flat /etc/fertege.conf keys outside any [section] map into [pkg]
		targetSec := section
		if targetSec == "" {
			targetSec = "pkg"
			if !seenSection[targetSec] {
				seenSection[targetSec] = true
				cfg.SectionOrder = append(cfg.SectionOrder, targetSec)
				cfg.Sections[targetSec] = make(map[string]string)
			}
		}
		cfg.Sections[targetSec][key] = val

		if targetSec == "pkg" {
			applyPkgSetting(&cfg.Pkg, key, val)
		}
	}
	return cfg
}

func applyPkgSetting(p *PkgConfig, key, val string) {
	switch key {
	case "mirrors", "mirror", "repo":
		var list []string
		for _, item := range parseList(val) {
			if norm := normalizeMirrorURL(item); norm != "" {
				list = append(list, norm)
			}
		}
		if len(list) > 0 {
			p.Mirrors = list
		}
	case "fallback_ip":
		p.FallbackIP = strings.TrimSpace(val)
	case "allow_insecure_http":
		p.AllowInsecureHTTP = parseBool(val, p.AllowInsecureHTTP)
	case "proxy":
		p.Proxy = strings.TrimSpace(val)
	case "connect_timeout":
		p.ConnectTimeout = parseIntRange(val, p.ConnectTimeout, 1, 300)
	case "timeout":
		p.Timeout = parseIntRange(val, p.Timeout, 5, 3600)
	case "retries":
		p.Retries = parseIntRange(val, p.Retries, 0, 10)
	case "parallel_downloads":
		p.ParallelDownloads = parseIntRange(val, p.ParallelDownloads, 1, 16)
	case "use.src":
		p.UseSrc = parseBool(val, p.UseSrc)
	case "verify_sha256":
		p.VerifySHA256 = parseBool(val, p.VerifySHA256)
	case "auto_sync":
		p.AutoSync = parseBool(val, p.AutoSync)
	case "sync_ttl":
		p.SyncTTL = parseIntRange(val, p.SyncTTL, 0, 86400*30)
	case "keep_cache":
		p.KeepCache = parseBool(val, p.KeepCache)
	case "cache_max_mb":
		p.CacheMaxMB = parseIntRange(val, p.CacheMaxMB, 0, 1024*1024)
	case "custom_repo":
		p.CustomRepo = strings.TrimSpace(val)
	case "auto_confirm":
		p.AutoConfirm = parseBool(val, p.AutoConfirm)
	case "clean_orphans":
		p.CleanOrphans = parseBool(val, p.CleanOrphans)
	case "ignore_pkg":
		p.IgnorePkg = make(map[string]bool)
		for _, name := range parseList(val) {
			p.IgnorePkg[name] = true
		}
	case "hold_pkg":
		p.HoldPkg = make(map[string]bool)
		for _, name := range parseList(val) {
			p.HoldPkg[name] = true
		}
	case "protected_paths":
		var cleaned []string
		for _, item := range parseList(val) {
			c := strings.TrimPrefix(filepath.Clean("/"+item), "/")
			if c != "" && c != "." {
				cleaned = append(cleaned, c)
			}
		}
		p.ProtectedPaths = cleaned
	case "no_extract":
		var cleaned []string
		for _, item := range parseList(val) {
			c := strings.TrimPrefix(strings.TrimPrefix(item, "./"), "/")
			if c != "" {
				cleaned = append(cleaned, c)
			}
		}
		p.NoExtract = cleaned
	case "run_doinst":
		p.RunDoinst = parseBool(val, p.RunDoinst)
	case "run_ldconfig":
		p.RunLdconfig = parseBool(val, p.RunLdconfig)
	case "color":
		switch strings.ToLower(val) {
		case "auto", "always", "never":
			p.Color = strings.ToLower(val)
		}
	case "progress_style":
		switch strings.ToLower(val) {
		case "bar", "simple", "quiet":
			p.ProgressStyle = strings.ToLower(val)
		}
	case "log_file":
		p.LogFile = strings.TrimSpace(val)
	case "hooks_dir":
		p.HooksDir = strings.TrimSpace(val)
	}
}

func loadWCLConfig() *WCLConfig {
	var paths []string
	if customConfigPath != "" {
		paths = append(paths, customConfigPath)
	} else {
		paths = append(paths, globalConfigFile(), legacyConfigFile())
	}

	var cfg *WCLConfig
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil {
			cfg = parseWCLConfigContent(string(b))
			cfg.SourcePath = p
			break
		}
	}
	if cfg == nil {
		cfg = defaultWCLConfig()
	}

	// Custom repo URL prepended ahead of default mirrors if it's an HTTP(S) URL
	if cr := cfg.Pkg.CustomRepo; cr != "" {
		if strings.HasPrefix(cr, "http://") || strings.HasPrefix(cr, "https://") {
			norm := strings.TrimRight(cr, "/")
			dup := false
			for _, m := range cfg.Pkg.Mirrors {
				if m == norm {
					dup = true
					break
				}
			}
			if !dup {
				cfg.Pkg.Mirrors = append([]string{norm}, cfg.Pkg.Mirrors...)
			}
		}
	}

	// Environment overrides have highest priority
	if env := strings.TrimSpace(os.Getenv("WCL_PKG_REPO")); env != "" {
		var list []string
		for _, item := range parseList(env) {
			if norm := normalizeMirrorURL(item); norm != "" {
				list = append(list, norm)
			}
		}
		if len(list) > 0 {
			cfg.Pkg.Mirrors = list
		}
	}
	if env := strings.TrimSpace(os.Getenv("WCL_PKG_FALLBACK_IP")); env != "" {
		cfg.Pkg.FallbackIP = env
	}

	// Filter insecure HTTP mirrors if allow_insecure_http = false
	if !cfg.Pkg.AllowInsecureHTTP {
		var secure []string
		for _, m := range cfg.Pkg.Mirrors {
			if strings.HasPrefix(m, "https://") {
				secure = append(secure, m)
			}
		}
		if len(secure) > 0 {
			cfg.Pkg.Mirrors = secure
		}
	}

	if len(cfg.Pkg.Mirrors) == 0 {
		cfg.Pkg.Mirrors = []string{defaultRepoURL}
	}
	return cfg
}

func getEffectiveMirrors(cfg *WCLConfig) []string {
	if cfg == nil {
		cfg = loadWCLConfig()
	}
	return cfg.Pkg.Mirrors
}

func getRepoURL() string {
	cfg := loadWCLConfig()
	if activeMirrorIdx >= 0 && activeMirrorIdx < len(cfg.Pkg.Mirrors) {
		return cfg.Pkg.Mirrors[activeMirrorIdx]
	}
	return cfg.Pkg.Mirrors[0]
}

func getFallbackIP() string {
	return loadWCLConfig().Pkg.FallbackIP
}

func useColor(cfg *WCLConfig) bool {
	if cfg == nil {
		return false
	}
	switch cfg.Pkg.Color {
	case "always":
		return true
	case "never":
		return false
	default:
		return columns() > 0 && os.Getenv("NO_COLOR") == ""
	}
}

func colorize(cfg *WCLConfig, code, text string) string {
	if !useColor(cfg) {
		return text
	}
	return "\033[" + code + "m" + text + "\033[0m"
}

func matchNoExtract(relSlash string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	rel := strings.TrimPrefix(strings.TrimPrefix(filepath.ToSlash(relSlash), "./"), "/")
	for _, pat := range patterns {
		pat = strings.TrimPrefix(strings.TrimPrefix(filepath.ToSlash(pat), "./"), "/")
		if pat == "" {
			continue
		}
		if strings.HasSuffix(pat, "/*") {
			prefix := strings.TrimSuffix(pat, "*")
			if strings.HasPrefix(rel, prefix) {
				return true
			}
		}
		if ok, _ := filepath.Match(pat, rel); ok {
			return true
		}
		if !strings.Contains(pat, "/") {
			if ok, _ := filepath.Match(pat, filepath.Base(rel)); ok {
				return true
			}
		}
	}
	return false
}

func appendLog(cfg *WCLConfig, action, message string) {
	if cfg == nil || cfg.Pkg.LogFile == "" {
		return
	}
	logPath := rootPath(cfg.Pkg.LogFile)
	if err := os.MkdirAll(filepath.Dir(logPath), 0755); err != nil {
		return
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		return
	}
	defer f.Close()
	ts := time.Now().Format("2006-01-02 15:04:05")
	_, _ = fmt.Fprintf(f, "[%s] [%s] %s\n", ts, action, message)
}

func runHooks(cfg *WCLConfig, phase, action string, pkgs []string) {
	if cfg == nil || cfg.Pkg.HooksDir == "" {
		return
	}
	dir := filepath.Join(rootPath(cfg.Pkg.HooksDir), phase)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	var scripts []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		full := filepath.Join(dir, e.Name())
		fi, err := os.Stat(full)
		if err != nil || (fi.Mode()&0111) == 0 {
			continue
		}
		scripts = append(scripts, full)
	}
	sort.Strings(scripts)
	for _, script := range scripts {
		cmd := exec.Command(script)
		cmd.Env = append(os.Environ(),
			"WCL_PKG_PHASE="+phase,
			"WCL_PKG_ACTION="+action,
			"WCL_PKG_ROOT="+targetRoot,
			"WCL_PKG_PACKAGES="+strings.Join(pkgs, " "),
		)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			fmt.Fprintf(os.Stderr, "warning: hook %s failed: %v\n", filepath.Base(script), err)
		}
	}
}

func pruneCacheByMaxMB(maxMB int) {
	if maxMB <= 0 {
		return
	}
	entries, err := os.ReadDir(cacheDir())
	if err != nil {
		return
	}
	type cacheItem struct {
		path    string
		size    int64
		modTime time.Time
	}
	var items []cacheItem
	var total int64
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".txz") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		items = append(items, cacheItem{
			path:    filepath.Join(cacheDir(), e.Name()),
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		total += info.Size()
	}
	limit := int64(maxMB) * 1024 * 1024
	if total <= limit {
		return
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].modTime.Before(items[j].modTime)
	})
	for _, it := range items {
		if total <= limit {
			break
		}
		if err := os.Remove(it.path); err == nil {
			total -= it.size
		}
	}
}

func parseProxyURL(cfg *WCLConfig) func(*http.Request) (*url.URL, error) {
	if cfg != nil && cfg.Pkg.Proxy != "" {
		if u, err := url.Parse(cfg.Pkg.Proxy); err == nil {
			return http.ProxyURL(u)
		}
	}
	return http.ProxyFromEnvironment
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func cmdShowConfig() error {
	cfg := loadWCLConfig()
	src := cfg.SourcePath
	if src == "" {
		src = "(built-in defaults; create /etc/wcl.conf to customize)"
	}
	fmt.Printf("%s %s\n", colorize(cfg, "1;36", "Config file:"), src)
	fmt.Println()
	fmt.Println(colorize(cfg, "1;33", "[pkg] (effective)"))
	fmt.Printf("  mirrors             = %s\n", strings.Join(cfg.Pkg.Mirrors, ", "))
	fmt.Printf("  fallback_ip         = %s\n", cfg.Pkg.FallbackIP)
	fmt.Printf("  allow_insecure_http = %t\n", cfg.Pkg.AllowInsecureHTTP)
	fmt.Printf("  proxy               = %s\n", cfg.Pkg.Proxy)
	fmt.Printf("  connect_timeout     = %ds\n", cfg.Pkg.ConnectTimeout)
	fmt.Printf("  timeout             = %ds\n", cfg.Pkg.Timeout)
	fmt.Printf("  retries             = %d\n", cfg.Pkg.Retries)
	fmt.Printf("  parallel_downloads  = %d\n", cfg.Pkg.ParallelDownloads)
	fmt.Printf("  use.src             = %t\n", cfg.Pkg.UseSrc)
	fmt.Printf("  verify_sha256       = %t\n", cfg.Pkg.VerifySHA256)
	fmt.Printf("  auto_sync           = %t (ttl: %ds)\n", cfg.Pkg.AutoSync, cfg.Pkg.SyncTTL)
	fmt.Printf("  keep_cache          = %t (max: %d MB)\n", cfg.Pkg.KeepCache, cfg.Pkg.CacheMaxMB)
	fmt.Printf("  custom_repo         = %s\n", cfg.Pkg.CustomRepo)
	fmt.Printf("  auto_confirm        = %t\n", cfg.Pkg.AutoConfirm)
	fmt.Printf("  clean_orphans       = %t\n", cfg.Pkg.CleanOrphans)
	fmt.Printf("  ignore_pkg          = %s\n", strings.Join(sortedKeys(cfg.Pkg.IgnorePkg), ", "))
	fmt.Printf("  hold_pkg            = %s\n", strings.Join(sortedKeys(cfg.Pkg.HoldPkg), ", "))
	fmt.Printf("  protected_paths     = %s\n", strings.Join(cfg.Pkg.ProtectedPaths, ", "))
	fmt.Printf("  no_extract          = %s\n", strings.Join(cfg.Pkg.NoExtract, ", "))
	fmt.Printf("  run_doinst          = %t\n", cfg.Pkg.RunDoinst)
	fmt.Printf("  run_ldconfig        = %t\n", cfg.Pkg.RunLdconfig)
	fmt.Printf("  color               = %s\n", cfg.Pkg.Color)
	fmt.Printf("  progress_style      = %s\n", cfg.Pkg.ProgressStyle)
	fmt.Printf("  log_file            = %s\n", cfg.Pkg.LogFile)
	fmt.Printf("  hooks_dir           = %s\n", cfg.Pkg.HooksDir)

	for _, sec := range cfg.SectionOrder {
		if sec == "pkg" {
			continue
		}
		kv := cfg.Sections[sec]
		if len(kv) == 0 {
			continue
		}
		fmt.Println()
		fmt.Println(colorize(cfg, "1;33", "["+sec+"]"))
		keys := make([]string, 0, len(kv))
		for k := range kv {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Printf("  %-19s = %s\n", k, kv[k])
		}
	}
	return nil
}

func detectHostValue(path, fallback string) string {
	if b, err := os.ReadFile(path); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			return s
		}
	}
	return fallback
}

func detectSystemTimezone() string {
	if target, err := os.Readlink(rootPath("/etc/localtime")); err == nil {
		if idx := strings.Index(target, "zoneinfo/"); idx >= 0 {
			return strings.TrimLeft(target[idx+len("zoneinfo/"):], "/")
		}
	}
	return "Europe/Moscow"
}

func detectSystemGPU() (driver, cmdline string) {
	if _, err := os.Stat("/sys/module/nvidia"); err == nil {
		return "nvidia", "nvidia-drm.modeset=1"
	}
	if _, err := os.Stat("/sys/module/amdgpu"); err == nil {
		return "amdgpu", "amdgpu.modeset=1"
	}
	if _, err := os.Stat("/sys/module/i915"); err == nil {
		return "intel", ""
	}
	if _, err := os.Stat("/sys/module/nouveau"); err == nil {
		return "nouveau", "nouveau.modeset=1"
	}
	return "bundled", ""
}

func detectSystemWM() (wm, compositor string) {
	checks := []struct {
		wm   string
		bins []string
	}{
		{"dwm", []string{"/usr/local/bin/dwm", "/usr/bin/dwm"}},
		{"xfce", []string{"/usr/bin/startxfce4", "/usr/bin/xfce4-session"}},
		{"kde", []string{"/usr/bin/startplasma-x11"}},
		{"gnome", []string{"/usr/bin/gnome-session"}},
		{"wcl-cosmic", []string{"/usr/bin/wcl-start-wclcosmic"}},
		{"cosmic", []string{"/usr/bin/wcl-start-cosmic"}},
		{"fluxbox", []string{"/usr/bin/startfluxbox", "/usr/bin/fluxbox"}},
		{"windowmaker", []string{"/usr/bin/wmaker"}},
	}
	wm = "none"
	for _, c := range checks {
		for _, b := range c.bins {
			if _, err := os.Stat(rootPath(b)); err == nil {
				wm = c.wm
				break
			}
		}
		if wm != "none" {
			break
		}
	}
	compositor = "none"
	if wm == "dwm" {
		if _, err := os.Stat(rootPath("/usr/bin/picom")); err == nil {
			compositor = "picom"
		}
	}
	return wm, compositor
}

func detectSystemAudio() string {
	if _, err := os.Stat(rootPath("/usr/bin/pipewire")); err == nil {
		return "pipewire"
	}
	if _, err := os.Stat(rootPath("/usr/bin/pulseaudio")); err == nil {
		return "pulseaudio"
	}
	return "alsa"
}

func detectSystemEditor() string {
	for _, pair := range [][2]string{{"onvim", "/usr/bin/onvim"}, {"neovim", "/usr/bin/nvim"}, {"vim", "/usr/bin/vim"}} {
		if _, err := os.Stat(rootPath(pair[1])); err == nil {
			return pair[0]
		}
	}
	return "vim"
}

func detectSystemXKB() (layout, opts string) {
	layout, opts = "us,ru", "grp:alt_shift_toggle"
	b, err := os.ReadFile(rootPath("/etc/X11/xorg.conf.d/00-keyboard.conf"))
	if err != nil {
		return layout, opts
	}
	sc := bufio.NewScanner(strings.NewReader(string(b)))
	for sc.Scan() {
		ln := strings.TrimSpace(sc.Text())
		if strings.Contains(ln, `"XkbLayout"`) {
			parts := strings.Split(ln, `"`)
			if len(parts) >= 4 && parts[3] != "" {
				layout = parts[3]
			}
		}
		if strings.Contains(ln, `"XkbOptions"`) {
			parts := strings.Split(ln, `"`)
			if len(parts) >= 4 && parts[3] != "" {
				opts = parts[3]
			}
		}
	}
	return layout, opts
}

func renderDetectedWCLConf() string {
	mirrors := defaultRepoURL + ", http://" + defaultFallbackIP
	fallbackIP := defaultFallbackIP
	// Migrate legacy /etc/fertege.conf settings if present.
	if b, err := os.ReadFile(legacyConfigFile()); err == nil {
		leg := parseWCLConfigContent(string(b))
		if len(leg.Pkg.Mirrors) > 0 {
			mirrors = strings.Join(leg.Pkg.Mirrors, ", ")
		}
		fallbackIP = leg.Pkg.FallbackIP
	}
	hostname := detectHostValue(rootPath("/etc/hostname"), "wcl")
	tz := detectSystemTimezone()
	locale := os.Getenv("LANG")
	if locale == "" || locale == "C" || locale == "POSIX" || locale == "C.UTF-8" {
		locale = "ru_RU.UTF-8"
	}
	editor := detectSystemEditor()
	wm, compositor := detectSystemWM()
	gpu, cmdline := detectSystemGPU()
	audio := detectSystemAudio()
	xkbLayout, xkbOpts := detectSystemXKB()
	swappiness := detectHostValue("/proc/sys/vm/swappiness", "10")
	zram := "false"
	if _, err := os.Stat("/dev/zram0"); err == nil {
		zram = "true"
	}
	jobs := strconv.Itoa(runtime.NumCPU())

	return fmt.Sprintf(`# ==============================================================================
# White Cat Linux (WCL) - Global System & Package Manager Configuration
# Path: /etc/wcl.conf
# Auto-generated by fertege %s for this system (edit anytime: sudo make-wcl edit)
# ==============================================================================

[pkg]
mirrors = %s
fallback_ip = %s
allow_insecure_http = true
proxy =
connect_timeout = 5
timeout = 120
retries = 2
parallel_downloads = 4
verify_sha256 = true
use.src = false
auto_sync = false
sync_ttl = 3600
keep_cache = false
cache_max_mb = 500
custom_repo =
auto_confirm = false
clean_orphans = false
ignore_pkg =
hold_pkg = fertege, wcl-kernel
protected_paths = /etc/wcl.conf
no_extract =
run_doinst = true
run_ldconfig = true
color = auto
progress_style = bar
log_file = /var/log/fertege.log
hooks_dir = /etc/fertege.d/hooks


[system]
hostname = %s
branch = stable
timezone = %s
locale = %s
tty_keymap = ru
editor = %s
shell = /bin/bash
su = sudo
ntp = true
ntp_servers = pool.ntp.org
packages =


[network]
dns = 1.1.1.1, 8.8.8.8
ipv6 = false
wifi_backend = wpa_supplicant


[desktop]
# Wayland: wm = cosmic or wm = wcl-cosmic
wm = %s
compositor = %s
xkb_layout = %s
xkb_options = %s
display_mode = auto
refresh_rate = auto
dpms = false
key_repeat = 300 50
wallpaper = /usr/share/backgrounds/default.png
audio = %s
gpu_driver = %s


[kernel]
version =
bootloader = auto
cmdline_extra = %s
swappiness = %s
zram = %s
zram_size = 8G


[build]
repo_host = 192.168.5.45
repo_dir = /opt/wcl-repo
jobs = %s
cflags = -O2 -march=native -pipe
auto_index = true
`,
		version, mirrors, fallbackIP,
		hostname, tz, locale, editor,
		wm, compositor, xkbLayout, xkbOpts, audio, gpu,
		cmdline, swappiness, zram,
		jobs,
	)
}

// ensureGlobalWCLConf auto-creates /etc/wcl.conf adapted to the current system
// when running as root on a system that does not have /etc/wcl.conf yet.
func ensureGlobalWCLConf(force bool) error {
	if customConfigPath != "" {
		return nil
	}
	dst := globalConfigFile()
	if !force {
		if _, err := os.Stat(dst); err == nil {
			return nil
		}
		if os.Geteuid() != 0 {
			return nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0755); err != nil {
		return err
	}
	if err := os.WriteFile(dst, []byte(renderDetectedWCLConf()), 0644); err != nil {
		return err
	}
	fmt.Printf("Auto-generated %s for this system.\n", dst)
	return nil
}
