// SPDX-License-Identifier: BSD-2-Clause
// Copyright (c) 2026 zhenya (White Cat Linux)

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	defaultRepoURL    = "https://pkg.ptzcats.ru"
	defaultFallbackIP = "192.168.5.45"
	version           = "1.1.8"
)

var (
	targetRoot        = "/"
	activeFallback    = false
	fallbackHTTPPlain = false
	netMu             sync.Mutex
)

func rootPath(abs string) string {
	rel := strings.TrimPrefix(abs, "/")
	if targetRoot == "/" || targetRoot == "" {
		return "/" + rel
	}
	return filepath.Join(targetRoot, rel)
}

func stateDir() string     { return rootPath("/var/lib/fertege") }
func installedDir() string { return rootPath("/var/lib/fertege/installed") }
func cacheDir() string     { return rootPath("/var/cache/fertege") }
func indexFile() string    { return rootPath("/var/lib/fertege/index.json") }

// Protected paths that must never be overwritten on White Cat Linux (LFS)
var protectedExact = map[string]bool{
	"etc/passwd":            true,
	"etc/shadow":            true,
	"etc/group":             true,
	"etc/gshadow":           true,
	"etc/fstab":             true,
	"etc/os-release":        true,
	"etc/lsb-release":       true,
	"etc/hostname":          true,
	"etc/hosts":             true,
	"etc/resolv.conf":       true,
	"etc/inittab":           true,
	"etc/wcl.conf":          true,
	"etc/fertege.conf":      true,
	"etc/sudoers":           true,
	"etc/issue":             true,
	"etc/sysconfig/network": true,
	"etc/X11/xinit/xinitrc": true,
}

var protectedPrefixes = []string{
	"boot/",
	"lib/modules/",
	"usr/lib/modules/",
	"install/",
	"var/log/packages/",
	"var/log/scripts/",
}

type RepoIndex struct {
	Repo      string    `json:"repo"`
	Source    string    `json:"source"`
	UpdatedAt string    `json:"updated_at"`
	Count     int       `json:"count"`
	Packages  []Package `json:"packages"`
}

type Package struct {
	Source        *SourceInfo `json:"source,omitempty"`
	displayColor  string      // Only used in a transaction plan. Never stored in the index.
	PreviousNames []string    `json:"previous_names,omitempty"`
	Name          string      `json:"name"`
	Version       string      `json:"version"`
	Arch          string      `json:"arch"`
	Category      string      `json:"category"`
	Filename      string      `json:"filename"`
	URL           string      `json:"url"`
	Size          int64       `json:"size"`
	SHA256        string      `json:"sha256"`
	Deps          []string    `json:"deps"`
	Description   string      `json:"description"`
}

type InstalledRecord struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Filename    string   `json:"filename"`
	SHA256      string   `json:"sha256"`
	InstalledAt string   `json:"installed_at"`
	Reason      string   `json:"reason,omitempty"`
	Files       []string `json:"files"`
}

func httpClient(cfg *WCLConfig) *http.Client {
	if cfg == nil {
		cfg = defaultWCLConfig()
	}
	connTO := time.Duration(cfg.Pkg.ConnectTimeout) * time.Second
	totalTO := time.Duration(cfg.Pkg.Timeout) * time.Second
	dialer := &net.Dialer{Timeout: connTO, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy:                 parseProxyURL(cfg),
		DialContext:           dialer.DialContext,
		TLSHandshakeTimeout:   connTO,
		ResponseHeaderTimeout: 15 * time.Second,
	}
	return &http.Client{Transport: tr, Timeout: totalTO}
}

func fallbackHTTPSClient(cfg *WCLConfig, ip, serverName string) *http.Client {
	if cfg == nil {
		cfg = defaultWCLConfig()
	}
	connTO := time.Duration(cfg.Pkg.ConnectTimeout) * time.Second
	totalTO := time.Duration(cfg.Pkg.Timeout) * time.Second
	dialer := &net.Dialer{Timeout: connTO, KeepAlive: 30 * time.Second}
	tr := &http.Transport{
		Proxy: parseProxyURL(cfg),
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			_, port, err := net.SplitHostPort(addr)
			if err != nil || port == "" {
				port = "443"
			}
			return dialer.DialContext(ctx, network, net.JoinHostPort(ip, port))
		},
		TLSClientConfig:       &tls.Config{ServerName: serverName},
		TLSHandshakeTimeout:   connTO,
		ResponseHeaderTimeout: 15 * time.Second,
	}
	return &http.Client{Transport: tr, Timeout: totalTO}
}

func httpGetSingleURL(cfg *WCLConfig, rawURL string, warnings io.Writer) (*http.Response, error) {
	if cfg == nil {
		cfg = loadWCLConfig()
	}
	u, parseErr := url.Parse(rawURL)
	if parseErr != nil {
		return nil, parseErr
	}
	if u.Scheme == "http" && !cfg.Pkg.AllowInsecureHTTP {
		return nil, fmt.Errorf("insecure HTTP blocked by allow_insecure_http=false: %s", rawURL)
	}
	hostName := u.Hostname()
	fbIP := cfg.Pkg.FallbackIP
	isDomain := hostName != "" && net.ParseIP(hostName) == nil

	doPlainHTTP := func() (*http.Response, error) {
		if !cfg.Pkg.AllowInsecureHTTP {
			return nil, fmt.Errorf("plain HTTP fallback blocked by allow_insecure_http=false")
		}
		path := u.RequestURI()
		if path == "" {
			path = "/"
		}
		req, err := http.NewRequest("GET", "http://"+fbIP+path, nil)
		if err != nil {
			return nil, err
		}
		req.Host = u.Host
		return httpClient(cfg).Do(req)
	}

	netMu.Lock()
	useFB := activeFallback
	usePlain := fallbackHTTPPlain
	netMu.Unlock()

	if useFB && fbIP != "" && isDomain {
		if usePlain {
			return doPlainHTTP()
		}
		return fallbackHTTPSClient(cfg, fbIP, hostName).Get(rawURL)
	}

	var lastErr error
	attempts := cfg.Pkg.Retries + 1
	if attempts < 1 {
		attempts = 1
	}
	for attempt := 0; attempt < attempts; attempt++ {
		resp, err := httpClient(cfg).Get(rawURL)
		if err == nil && resp.StatusCode < 500 {
			return resp, nil
		}
		if resp != nil {
			lastErr = fmt.Errorf("HTTP %d from %s", resp.StatusCode, rawURL)
			resp.Body.Close()
		} else {
			lastErr = err
		}
		if attempt+1 < attempts {
			time.Sleep(time.Duration(attempt+1) * 500 * time.Millisecond)
		}
	}

	if fbIP == "" || !isDomain {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, fmt.Errorf("request to %s failed", rawURL)
	}

	fmt.Fprintf(warnings, "Warning: cannot connect to %s, falling back to direct IP %s...\n", hostName, fbIP)
	if u.Scheme == "https" {
		if resp2, err2 := fallbackHTTPSClient(cfg, fbIP, hostName).Get(rawURL); err2 == nil && resp2.StatusCode < 500 {
			netMu.Lock()
			activeFallback = true
			netMu.Unlock()
			return resp2, nil
		} else if resp2 != nil {
			resp2.Body.Close()
		}
	}

	if cfg.Pkg.AllowInsecureHTTP {
		if resp3, err3 := doPlainHTTP(); err3 == nil && resp3.StatusCode < 500 {
			netMu.Lock()
			activeFallback = true
			fallbackHTTPPlain = true
			netMu.Unlock()
			return resp3, nil
		} else {
			if resp3 != nil {
				resp3.Body.Close()
			}
			if lastErr != nil {
				return nil, fmt.Errorf("domain failed (%v) and fallback IP %s failed (%v)", lastErr, fbIP, err3)
			}
			return nil, err3
		}
	}
	return nil, lastErr
}

func httpGetFromMirrors(cfg *WCLConfig, relPath string) (*http.Response, string, error) {
	return getFromMirrors(cfg, relPath, os.Stderr)
}

func getFromMirrors(cfg *WCLConfig, relPath string, warnings io.Writer) (*http.Response, string, error) {
	if cfg == nil {
		cfg = loadWCLConfig()
	}
	mirrors := getEffectiveMirrors(cfg)
	rel := strings.TrimLeft(relPath, "/")

	// Build mirror try order starting with activeMirrorIdx if known.
	order := make([]int, 0, len(mirrors))
	netMu.Lock()
	cur := activeMirrorIdx
	netMu.Unlock()
	if cur >= 0 && cur < len(mirrors) {
		order = append(order, cur)
	}
	for i := range mirrors {
		if i != cur {
			order = append(order, i)
		}
	}

	var errs []string
	for _, idx := range order {
		rawURL := strings.TrimRight(mirrors[idx], "/") + "/" + rel
		resp, err := httpGetSingleURL(cfg, rawURL, warnings)
		if err == nil && resp.StatusCode == http.StatusOK {
			netMu.Lock()
			activeMirrorIdx = idx
			netMu.Unlock()
			return resp, rawURL, nil
		}
		if resp != nil {
			errs = append(errs, fmt.Sprintf("%s -> HTTP %d", mirrors[idx], resp.StatusCode))
			resp.Body.Close()
		} else if err != nil {
			errs = append(errs, fmt.Sprintf("%s -> %v", mirrors[idx], err))
		}
		if len(order) > 1 {
			fmt.Fprintf(warnings, "Mirror %s failed, trying next mirror...\n", mirrors[idx])
		}
	}
	return nil, "", fmt.Errorf("all mirrors failed for %s: %s", rel, strings.Join(errs, "; "))
}

func ensureDirs() error {
	for _, d := range []string{stateDir(), installedDir(), cacheDir()} {
		if err := os.MkdirAll(d, 0755); err != nil {
			return err
		}
	}
	return nil
}

func cmdSync() error {
	cfg := loadWCLConfig()
	if err := ensureDirs(); err != nil {
		return err
	}
	fmt.Printf("Syncing index from %s/index.json...\n", getRepoURL())
	resp, usedURL, err := httpGetFromMirrors(cfg, "index.json")
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var buf bytes.Buffer
	if err := copyDownload(&buf, resp, resp.ContentLength, cfg, false, nil); err != nil {
		return err
	}
	data := buf.Bytes()
	var idx RepoIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		return fmt.Errorf("invalid index.json: %w", err)
	}
	tmp := indexFile() + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmp, indexFile()); err != nil {
		return err
	}
	fmt.Printf("Synced %d packages (updated %s).\n", idx.Count, idx.UpdatedAt)
	appendLog(cfg, "SYNC", fmt.Sprintf("%d packages from %s", idx.Count, usedURL))
	return nil
}

func loadIndex() (*RepoIndex, error) {
	cfg := loadWCLConfig()
	needSync := false
	st, err := os.Stat(indexFile())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			needSync = true
		} else {
			return nil, err
		}
	} else if cfg.Pkg.AutoSync && cfg.Pkg.SyncTTL > 0 && time.Since(st.ModTime()) > time.Duration(cfg.Pkg.SyncTTL)*time.Second {
		needSync = true
	}
	if needSync {
		if err := cmdSync(); err != nil {
			if st == nil {
				return nil, err
			}
			fmt.Fprintf(os.Stderr, "warning: auto_sync failed (%v), using cached index\n", err)
		}
	}
	data, err := os.ReadFile(indexFile())
	if err != nil {
		return nil, err
	}
	var idx RepoIndex
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, err
	}
	return &idx, nil
}

func loadInstalled() map[string]InstalledRecord {
	res := make(map[string]InstalledRecord)
	entries, err := os.ReadDir(installedDir())
	if err != nil {
		return res
	}
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(installedDir(), e.Name()))
		if err != nil {
			continue
		}
		var rec InstalledRecord
		if err := json.Unmarshal(b, &rec); err == nil && rec.Name != "" {
			res[rec.Name] = rec
		} else {
			fmt.Fprintf(os.Stderr, "warning: invalid package record %s, reinstall with fertege -a %s\n", e.Name(), strings.TrimSuffix(e.Name(), ".json"))
		}
	}
	return res
}

func findPkg(idx *RepoIndex, name string) (Package, bool) {
	for _, p := range idx.Packages {
		if p.Name == name {
			return p, true
		}
	}
	return Package{}, false
}

func cmdList(installedOnly bool) error {
	idx, err := loadIndex()
	if err != nil {
		return err
	}
	inst := loadInstalled()
	for _, p := range idx.Packages {
		rec, ok := inst[p.Name]
		if installedOnly && !ok {
			continue
		}
		status := "available"
		if ok {
			if !newer(p.Version, rec.Version) {
				status = "installed"
			} else {
				status = "update->" + p.Version
			}
		}
		fmt.Printf("%-26s %-16s %-6s [%s]\n", p.Name, p.Version, p.Category, status)
	}
	return nil
}

func cmdSearch(query string) error {
	idx, err := loadIndex()
	if err != nil {
		return err
	}
	q := strings.ToLower(query)
	inst := loadInstalled()
	count := 0
	for _, p := range idx.Packages {
		if strings.Contains(strings.ToLower(p.Name), q) || strings.Contains(strings.ToLower(p.Description), q) {
			mark := ""
			if _, ok := inst[p.Name]; ok {
				mark = " [installed]"
			}
			fmt.Printf("%-26s %-16s %-5s%s - %s\n", p.Name, p.Version, p.Category, mark, p.Description)
			count++
		}
	}
	if count == 0 {
		fmt.Println("No matching packages found.")
	}
	return nil
}

func cmdInfo(name string) error {
	idx, err := loadIndex()
	if err != nil {
		return err
	}
	p, ok := findPkg(idx, name)
	if !ok {
		return fmt.Errorf("package %q not found in index", name)
	}
	inst := loadInstalled()
	fmt.Printf("Name        : %s\n", p.Name)
	fmt.Printf("Version     : %s\n", p.Version)
	fmt.Printf("Category    : %s\n", p.Category)
	fmt.Printf("Filename    : %s\n", p.Filename)
	fmt.Printf("Size        : %.2f KB\n", float64(p.Size)/1024.0)
	fmt.Printf("SHA256      : %s\n", p.SHA256)
	if len(p.Deps) > 0 {
		fmt.Printf("Depends     : %s\n", strings.Join(p.Deps, ", "))
	} else {
		fmt.Printf("Depends     : none\n")
	}
	fmt.Printf("Description : %s\n", p.Description)
	if rec, ok := inst[p.Name]; ok {
		fmt.Printf("Installed   : %s (%d files)\n", rec.Version, len(rec.Files))
	} else {
		fmt.Printf("Installed   : no\n")
	}
	return nil
}

// Linux terminals report their current width through TIOCGWINSZ.
func columns() int { w, _ := terminalSize(); return w }

func terminalSize() (int, int) {
	var win [4]uint16
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stdout.Fd(), syscall.TIOCGWINSZ, uintptr(unsafe.Pointer(&win)))
	if errno != 0 || os.Getenv("TERM") == "dumb" {
		return 0, 0
	}
	if win[1] == 0 {
		win[1] = 80
	}
	if win[0] == 0 {
		win[0] = 24
	}
	return int(win[1]), int(win[0])
}

type meter struct {
	pkg         *Package
	cfg         *WCLConfig
	start, last time.Time
	total, n    int64
}

func (m *meter) draw(done bool) {
	now := time.Now()
	if !done && now.Sub(m.last) < 100*time.Millisecond {
		return
	}
	m.last = now
	width := columns() - 1
	if width < 1 {
		return
	}
	rate := float64(m.n) / math.Max(now.Sub(m.start).Seconds(), 0.001)
	if m.pkg != nil {
		fraction := -1.0
		if m.total > 0 {
			fraction = float64(m.n) / float64(m.total)
		}
		fmt.Printf("\r\033[2K%s", progressRow(m.cfg, *m.pkg, width, m.n, int64(rate), fraction, false))
		return
	}
	label := formatSize(m.n)
	if m.total > 0 {
		label += " / " + formatSize(m.total)
	}
	speed := formatSize(int64(rate)) + "/s"
	eta := ""
	pct := " --%"
	fraction := 0.0
	if m.total > 0 {
		fraction = math.Min(1, float64(m.n)/float64(m.total))
		pct = fmt.Sprintf("%3d%%", int(100*fraction))
		if rate > 0 && m.total > m.n {
			eta = "ETA " + (time.Duration(math.Ceil(float64(m.total-m.n)/rate)) * time.Second).String()
		}
	}
	tail := ""
	for _, part := range []string{label, speed, eta} {
		if part != "" && len(tail)+len(part)+17 <= width {
			tail += "  " + part
		}
	}
	length := width - len(pct) - len(tail) - 3
	if length > 50 {
		length = 50
	}
	line := pct
	if length > 0 {
		filled := int(float64(length) * fraction)
		bar := strings.Repeat("=", filled)
		if filled < length {
			bar += ">" + strings.Repeat(" ", length-filled-1)
		}
		line += " [" + bar + "]" + tail
	}
	if len(line) > width {
		line = line[:width]
	}
	fmt.Printf("\r\033[2K%s", line)
}

func (m *meter) Write(p []byte) (int, error) {
	m.n += int64(len(p))
	m.draw(false)
	return len(p), nil
}

func copyDownload(dst io.Writer, resp *http.Response, total int64, cfg *WCLConfig, quiet bool, pkg *Package) error {
	if total <= 0 {
		total = resp.ContentLength
	}
	style := "bar"
	if cfg != nil && cfg.Pkg.ProgressStyle != "" {
		style = cfg.Pkg.ProgressStyle
	}
	if quiet || style == "quiet" || style == "simple" || columns() == 0 {
		_, err := io.Copy(dst, resp.Body)
		return err
	}
	m := &meter{start: time.Now(), total: total, pkg: pkg, cfg: cfg}
	m.draw(false)
	_, err := io.Copy(io.MultiWriter(dst, m), resp.Body)
	m.draw(true)
	fmt.Println()
	return err
}

// Replace a running executable via rename, never by truncating its inode.
func replaceManager(src string) error {
	dest := rootPath("/usr/bin/fertege")
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() == 0 {
		return errors.New("invalid fertege executable")
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.CreateTemp(dir, ".fertege-*")
	if err != nil {
		return err
	}
	defer os.Remove(out.Name())
	defer out.Close()
	if _, err = io.Copy(out, in); err != nil {
		return err
	}
	if err = out.Chmod(0755); err != nil {
		return err
	}
	if err = out.Sync(); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	return os.Rename(out.Name(), dest)
}

func downloadAndVerify(p Package, cfg *WCLConfig, quiet bool, t *transfer) (string, error) {
	if cfg == nil {
		cfg = loadWCLConfig()
	}
	if err := ensureDirs(); err != nil {
		return "", err
	}
	// Check local custom_repo directory if configured.
	if cr := cfg.Pkg.CustomRepo; cr != "" && !strings.HasPrefix(cr, "http://") && !strings.HasPrefix(cr, "https://") {
		localPath := filepath.Join(cr, p.Filename)
		if st, err := os.Stat(localPath); err == nil && st.Mode().IsRegular() {
			if !cfg.Pkg.VerifySHA256 || p.SHA256 == "" {
				return localPath, nil
			}
			if sum, err := fileSHA256(localPath); err == nil && sum == p.SHA256 {
				return localPath, nil
			}
		}
	}
	dest := filepath.Join(cacheDir(), p.Filename)
	if st, err := os.Stat(dest); err == nil && st.Size() == p.Size {
		if !cfg.Pkg.VerifySHA256 || p.SHA256 == "" {
			return dest, nil
		}
		if sum, err := fileSHA256(dest); err == nil && sum == p.SHA256 {
			return dest, nil
		}
	}
	if !quiet && cfg.Pkg.ProgressStyle != "quiet" && !liveProgress(cfg) {
		fmt.Printf("Downloading %s (%s)...\n", p.label(cfg, p.Filename), formatSize(p.Size))
	}
	var warnings io.Writer = os.Stderr
	if t != nil {
		warnings = &t.warnings
	}
	resp, _, err := getFromMirrors(cfg, strings.TrimLeft(p.URL, "/"), warnings)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	dst := io.MultiWriter(f, h)
	if t != nil {
		t.network = true
		dst = io.MultiWriter(dst, t)
	}
	copyErr := copyDownload(dst, resp, p.Size, cfg, quiet, &p)
	closeErr := f.Close()
	if copyErr != nil {
		os.Remove(tmp)
		return "", copyErr
	}
	if closeErr != nil {
		os.Remove(tmp)
		return "", closeErr
	}
	if cfg.Pkg.VerifySHA256 && p.SHA256 != "" {
		got := hex.EncodeToString(h.Sum(nil))
		if got != p.SHA256 {
			os.Remove(tmp)
			return "", fmt.Errorf("sha256 mismatch for %s: got %s, want %s", p.Filename, got, p.SHA256)
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		return "", err
	}
	return dest, nil
}

func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func isKernelPackage(name string) bool {
	return name == "wcl-kernel" || (strings.HasPrefix(name, "wcl-kernel-") && name != "wcl-kernel-devel")
}

func isProtected(pkgName, relPath string) bool {
	rel := strings.TrimPrefix(filepath.Clean(relPath), "./")
	rel = strings.TrimPrefix(rel, "/")
	if protectedExact[rel] {
		return true
	}
	cfg := loadWCLConfig()
	for _, pp := range cfg.Pkg.ProtectedPaths {
		if rel == pp || strings.HasPrefix(rel, pp+"/") {
			return true
		}
	}
	for _, px := range protectedPrefixes {
		if isKernelPackage(pkgName) && (px == "boot/" || px == "lib/modules/" || px == "usr/lib/modules/") {
			continue
		}
		if strings.HasPrefix(rel, px) {
			return true
		}
	}
	return false
}

func installPackage(p Package, reason string, cfg *WCLConfig) error {
	if cfg == nil {
		cfg = loadWCLConfig()
	}
	if os.Geteuid() != 0 {
		return errors.New("root privileges required (run with sudo)")
	}
	txzPath, err := downloadAndVerify(p, cfg, false, nil)
	if err != nil {
		return err
	}

	return installArchive(p, reason, cfg, txzPath)
}

func installArchive(p Package, reason string, cfg *WCLConfig, txzPath string) error {
	// Stage into temporary directory via `xz -dc | tar -xp` so symlinks, hardlinks, permissions, xattrs are preserved cleanly
	stageDir, err := os.MkdirTemp("", "fertege-stage-*")
	if err != nil {
		return err
	}
	_ = os.Chmod(stageDir, 0755)
	defer os.RemoveAll(stageDir)

	xzCmd := exec.Command("xz", "-dc", txzPath)
	tarCmd := exec.Command("tar", "-xp", "--numeric-owner", "-C", stageDir)
	pipe, err := xzCmd.StdoutPipe()
	if err != nil {
		return err
	}
	tarCmd.Stdin = pipe
	var xzErr, tarErr strings.Builder
	xzCmd.Stderr = &xzErr
	tarCmd.Stderr = &tarErr
	if err := xzCmd.Start(); err != nil {
		return fmt.Errorf("xz start failed: %w", err)
	}
	if err := tarCmd.Start(); err != nil {
		_ = xzCmd.Process.Kill()
		return fmt.Errorf("tar start failed: %w", err)
	}
	if err := xzCmd.Wait(); err != nil {
		_ = tarCmd.Wait()
		return fmt.Errorf("xz failed: %v\n%s", err, xzErr.String())
	}
	if err := tarCmd.Wait(); err != nil {
		return fmt.Errorf("extract failed: %v\n%s", err, tarErr.String())
	}

	// Handle Slackware glibc 32-bit/incoming layout and LFS usr-merge (/bin -> usr/bin, /sbin -> usr/sbin)
	fixGlibcAndUsrMerge(p.Name, stageDir)

	// Inspect tar entries to record installed files & handle .new configs
	var installedFiles []string
	var doinstPath = filepath.Join(stageDir, "install", "doinst.sh")
	var hasDoinst bool
	if _, err := os.Stat(doinstPath); err == nil {
		hasDoinst = true
	}

	// Remove protected paths from stageDir before syncing to /
	err = filepath.Walk(stageDir, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(stageDir, path)
		if err != nil || rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if isProtected(p.Name, relSlash) || (!info.IsDir() && matchNoExtract(relSlash, cfg.Pkg.NoExtract)) {
			if info.IsDir() {
				return filepath.SkipDir
			}
			_ = os.Remove(path)
			return nil
		}
		// Handle Slackware *.new config files: if target without .new exists on targetRoot, keep existing config
		if strings.HasSuffix(relSlash, ".new") && !info.IsDir() {
			targetRel := strings.TrimSuffix(relSlash, ".new")
			targetOnRoot := rootPath("/" + targetRel)
			if _, statErr := os.Lstat(targetOnRoot); statErr == nil {
				// Existing config present; do not overwrite it, keep .new alongside
				installedFiles = append(installedFiles, "/"+relSlash)
				return nil
			}
			// No existing config on root: rename in stage so it installs directly
			newStagePath := strings.TrimSuffix(path, ".new")
			if err := os.Rename(path, newStagePath); err == nil {
				installedFiles = append(installedFiles, "/"+targetRel)
				return nil
			}
		}
		if !info.IsDir() {
			installedFiles = append(installedFiles, "/"+relSlash)
		}
		return nil
	})
	if err != nil {
		return err
	}

	// Clean protected dirs in stageDir
	for _, px := range protectedPrefixes {
		if isKernelPackage(p.Name) && (px == "boot/" || px == "lib/modules/" || px == "usr/lib/modules/") {
			continue
		}
		_ = os.RemoveAll(filepath.Join(stageDir, strings.TrimSuffix(px, "/")))
	}

	// Ensure stage root and critical system directories never carry 0700 modes from badly packed archives.
	sanitizeStagePermissions(stageDir)

	if p.Name == "fertege" {
		if len(installedFiles) != 1 || installedFiles[0] != "/usr/bin/fertege" {
			return errors.New("unexpected fertege layout")
		}
		if err := replaceManager(filepath.Join(stageDir, "usr/bin/fertege")); err != nil {
			return err
		}
	} else {
		// Copy staged tree onto targetRoot without archiving "." so tar never touches targetRoot ("/") metadata.
		topItems, err := collectStageTopEntries(stageDir)
		if err != nil {
			return err
		}
		if len(topItems) > 0 {
			tarArgs := append([]string{"-C", stageDir, "-cf", "-"}, topItems...)
			tarSrc := exec.Command("tar", tarArgs...)
			tarDst := exec.Command("tar", "-C", targetRoot, "-xp", "--keep-directory-symlink", "--no-overwrite-dir", "-f", "-")
			cPipe, err := tarSrc.StdoutPipe()
			if err != nil {
				return err
			}
			tarDst.Stdin = cPipe
			var srcErr, dstErr strings.Builder
			tarSrc.Stderr = &srcErr
			tarDst.Stderr = &dstErr
			if err := tarSrc.Start(); err != nil {
				return err
			}
			if err := tarDst.Start(); err != nil {
				_ = tarSrc.Process.Kill()
				return err
			}
			if err := tarSrc.Wait(); err != nil {
				_ = tarDst.Wait()
				return fmt.Errorf("tar src failed: %v\n%s", err, srcErr.String())
			}
			if err := tarDst.Wait(); err != nil {
				return fmt.Errorf("install copy failed: %v\n%s", err, dstErr.String())
			}
		}
		ensureSystemIntegrity()
	}
	// Run Slackware doinst.sh symlinks if present (only ln -sf lines for safety)
	if hasDoinst && cfg.Pkg.RunDoinst {
		links, err := applySafeDoinst(txzPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: doinst symlinks for %s: %v\n", p.Name, err)
		} else if len(links) > 0 {
			seen := make(map[string]bool, len(installedFiles)+len(links))
			for _, f := range installedFiles {
				seen[f] = true
			}
			for _, l := range links {
				if !seen[l] {
					installedFiles = append(installedFiles, l)
					seen[l] = true
				}
			}
		}
	}

	sort.Strings(installedFiles)
	recPath := filepath.Join(installedDir(), p.Name+".json")
	if reason == "" {
		if prevBytes, err := os.ReadFile(recPath); err == nil {
			var prevRec InstalledRecord
			if json.Unmarshal(prevBytes, &prevRec) == nil && prevRec.Reason != "" {
				reason = prevRec.Reason
			}
		}
	}
	rec := InstalledRecord{
		Name:        p.Name,
		Version:     p.Version,
		Filename:    p.Filename,
		SHA256:      p.SHA256,
		InstalledAt: time.Now().UTC().Format(time.RFC3339),
		Reason:      reason,
		Files:       installedFiles,
	}
	recBytes, _ := json.MarshalIndent(rec, "", "  ")
	if err := saveRecord(recPath, recBytes); err != nil {
		return err
	}
	// Cache policy: clean downloaded archive if keep_cache=false, or enforce cache_max_mb if keep_cache=true.
	if strings.HasPrefix(txzPath, cacheDir()+string(os.PathSeparator)) {
		if !cfg.Pkg.KeepCache {
			_ = os.Remove(txzPath)
		} else if cfg.Pkg.CacheMaxMB > 0 {
			pruneCacheByMaxMB(cfg.Pkg.CacheMaxMB)
		}
	}
	fmt.Printf("Installed %s (%s) [%d files]\n", p.label(cfg, p.Name), p.Version, len(installedFiles))
	appendLog(cfg, "INSTALL", fmt.Sprintf("%s %s (%d files)", p.Name, p.Version, len(installedFiles)))
	return nil
}

func isSymlinkPath(p string) bool {
	fi, err := os.Lstat(p)
	return err == nil && (fi.Mode()&os.ModeSymlink) != 0
}

var criticalSystemDirs = []string{
	"usr", "usr/bin", "usr/sbin", "usr/lib", "usr/lib64", "usr/libexec",
	"usr/share", "usr/share/locale", "usr/local", "usr/local/bin",
	"etc", "var", "var/lib", "var/log", "opt", "lib", "lib64", "bin", "sbin",
}

func sanitizeStagePermissions(stageDir string) {
	_ = os.Chmod(stageDir, 0755)
	for _, rel := range criticalSystemDirs {
		p := filepath.Join(stageDir, rel)
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() || (fi.Mode()&os.ModeSymlink) != 0 {
			continue
		}
		if fi.Mode().Perm()&0555 != 0555 {
			_ = os.Chmod(p, 0755)
		}
	}
}

func collectStageTopEntries(stageDir string) ([]string, error) {
	entries, err := os.ReadDir(stageDir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		name := e.Name()
		if name == "install" || name == "." || name == ".." {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

func ensureSystemIntegrity() {
	if fi, err := os.Lstat(targetRoot); err == nil && fi.IsDir() && (fi.Mode().Perm()&0555 != 0555) {
		_ = os.Chmod(targetRoot, 0755)
	}
	for _, rel := range criticalSystemDirs {
		p := rootPath("/" + rel)
		fi, err := os.Lstat(p)
		if err != nil || !fi.IsDir() || (fi.Mode()&os.ModeSymlink) != 0 {
			continue
		}
		if fi.Mode().Perm()&0555 != 0555 {
			_ = os.Chmod(p, 0755)
		}
	}
	if targetRoot == "/" {
		// Reconcile Slackware numeric GIDs (81=messagebus, 87=polkitd) with local WCL /etc/group.
		if g, err := user.LookupGroup("messagebus"); err == nil {
			if gid, err := strconv.Atoi(g.Gid); err == nil {
				helper := "/usr/libexec/dbus-daemon-launch-helper"
				if fi, err := os.Lstat(helper); err == nil && fi.Mode().IsRegular() {
					_ = os.Chown(helper, 0, gid)
					_ = os.Chmod(helper, os.ModeSetuid|0750)
				}
			}
		}
		if g, err := user.LookupGroup("polkitd"); err == nil {
			if gid, err := strconv.Atoi(g.Gid); err == nil {
				rulesDir := "/etc/polkit-1/rules.d"
				if fi, err := os.Lstat(rulesDir); err == nil && fi.IsDir() {
					_ = os.Chown(rulesDir, 0, gid)
					_ = os.Chmod(rulesDir, 0750)
				}
			}
		}
	}
}

func mergeStageDir(srcDir, dstDir string) {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return
	}
	_ = os.MkdirAll(dstDir, 0755)
	for _, e := range entries {
		src := filepath.Join(srcDir, e.Name())
		dst := filepath.Join(dstDir, e.Name())
		// If dst is a symlink pointing back to /bin/<name> or /sbin/<name>, remove it before moving real file
		if dstInfo, err := os.Lstat(dst); err == nil && (dstInfo.Mode()&os.ModeSymlink) != 0 {
			_ = os.Remove(dst)
		}
		// If src is a symlink pointing to the same basename in usr/bin or bin, skip to prevent loops
		if srcInfo, err := os.Lstat(src); err == nil && (srcInfo.Mode()&os.ModeSymlink) != 0 {
			if target, err := os.Readlink(src); err == nil && filepath.Base(target) == e.Name() {
				_ = os.Remove(src)
				continue
			}
		}
		_ = os.Rename(src, dst)
	}
	_ = os.RemoveAll(srcDir)
}

func isELF32(path string) bool {
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var hdr [5]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return false
	}
	// 0x7f 'E' 'L' 'F' and EI_CLASS == 1 (ELFCLASS32)
	return hdr[0] == 0x7f && hdr[1] == 'E' && hdr[2] == 'L' && hdr[3] == 'F' && hdr[4] == 1
}

func stripELF32InDir(dir string) {
	if _, err := os.Stat(dir); err != nil {
		return
	}
	_ = filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		if isELF32(path) {
			_ = os.Remove(path)
		}
		return nil
	})
}

func mergeTreeOverwrite(srcDir, dstDir string) {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return
	}
	_ = os.MkdirAll(dstDir, 0755)
	for _, e := range entries {
		src := filepath.Join(srcDir, e.Name())
		dst := filepath.Join(dstDir, e.Name())
		srcInfo, err := os.Lstat(src)
		if err != nil {
			continue
		}
		if srcInfo.IsDir() {
			if dstInfo, err := os.Lstat(dst); err == nil && dstInfo.IsDir() {
				mergeTreeOverwrite(src, dst)
				_ = os.RemoveAll(src)
				continue
			}
		}
		_ = os.RemoveAll(dst)
		_ = os.Rename(src, dst)
	}
	_ = os.RemoveAll(srcDir)
}

func fixGlibcAndUsrMerge(pkgName, stageDir string) {
	// Strip all 32-bit ELF binaries/libraries from Slackware64 multilib packages (glibc, gcc, libxcrypt, etc.)
	for _, sub := range []string{"lib", "usr/lib", "lib64", "usr/lib64"} {
		stripELF32InDir(filepath.Join(stageDir, sub))
	}

	if pkgName == "glibc" {
		// Remove 32-bit compat /lib from Slackware64 glibc so it never overwrites 64-bit /usr/lib on LFS
		_ = os.RemoveAll(filepath.Join(stageDir, "lib"))
		// Promote 64-bit libraries from lib64/incoming/ to lib64/ (and usr/lib/ on usr-merge LFS)
		incDir := filepath.Join(stageDir, "lib64", "incoming")
		if entries, err := os.ReadDir(incDir); err == nil {
			dstLib64 := filepath.Join(stageDir, "lib64")
			dstUsrLib := filepath.Join(stageDir, "usr", "lib")
			usrMergeLib := isSymlinkPath(rootPath("/lib"))
			if usrMergeLib {
				_ = os.MkdirAll(dstUsrLib, 0755)
			}
			for _, e := range entries {
				src := filepath.Join(incDir, e.Name())
				if usrMergeLib {
					if data, err := os.ReadFile(src); err == nil {
						fi, _ := os.Stat(src)
						mode := os.FileMode(0755)
						if fi != nil {
							mode = fi.Mode()
						}
						_ = os.WriteFile(filepath.Join(dstUsrLib, e.Name()), data, mode)
					}
				}
				_ = os.Rename(src, filepath.Join(dstLib64, e.Name()))
			}
			_ = os.RemoveAll(incDir)
		}
	}

	// If target has /usr/lib64 -> lib symlink, merge 64-bit usr/lib64 OVER usr/lib so 64-bit .so/.a always win
	if isSymlinkPath(rootPath("/usr/lib64")) {
		usrLib64 := filepath.Join(stageDir, "usr", "lib64")
		usrLib := filepath.Join(stageDir, "usr", "lib")
		if _, err := os.Stat(usrLib64); err == nil {
			mergeTreeOverwrite(usrLib64, usrLib)
		}
	}

	if isSymlinkPath(rootPath("/bin")) {
		mergeStageDir(filepath.Join(stageDir, "bin"), filepath.Join(stageDir, "usr", "bin"))
	}
	if isSymlinkPath(rootPath("/sbin")) {
		mergeStageDir(filepath.Join(stageDir, "sbin"), filepath.Join(stageDir, "usr", "sbin"))
	}
}

func canonicalRelPath(p string, usrBin, usrSbin, usrLib, usrLib64 bool) string {
	c := strings.TrimPrefix(filepath.Clean("/"+p), "/")
	if usrBin && (c == "bin" || strings.HasPrefix(c, "bin/")) {
		c = "usr/" + c
	}
	if usrSbin && (c == "sbin" || strings.HasPrefix(c, "sbin/")) {
		c = "usr/" + c
	}
	if usrLib && (c == "lib" || strings.HasPrefix(c, "lib/")) {
		c = "usr/" + c
	}
	if usrLib64 && (c == "usr/lib64" || strings.HasPrefix(c, "usr/lib64/")) {
		c = "usr/lib" + strings.TrimPrefix(c, "usr/lib64")
	}
	return c
}

// applySafeDoinst parses Slackware's install/doinst.sh symlink commands directly in Go
// and skips any self-loops, usr-merge loops, protected paths, or dangling targets.
// It returns the canonical absolute paths (e.g. "/usr/lib64/libfoo.so") of created symlinks.
func applySafeDoinst(txzPath string) ([]string, error) {
	xzCmd := exec.Command("xz", "-dc", txzPath)
	tarCmd := exec.Command("tar", "-xOf", "-", "install/doinst.sh")
	pipe, err := xzCmd.StdoutPipe()
	if err != nil {
		return nil, nil
	}
	tarCmd.Stdin = pipe
	if err := xzCmd.Start(); err != nil {
		return nil, nil
	}
	out, err := tarCmd.Output()
	_ = xzCmd.Wait()
	if err != nil || len(out) == 0 {
		return nil, nil
	}

	usrBin := isSymlinkPath(rootPath("/bin"))
	usrSbin := isSymlinkPath(rootPath("/sbin"))
	usrLib := isSymlinkPath(rootPath("/lib"))
	usrLib64 := isSymlinkPath(rootPath("/usr/lib64"))

	var created []string
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		ln := strings.TrimSpace(sc.Text())
		// Match: ( cd <dir> ; rm -rf <link> ) / ( cd <dir> ; ln -sf <target> <link> )
		if !strings.HasPrefix(ln, "( cd ") || !strings.Contains(ln, "ln -sf ") || strings.Contains(ln, "..") {
			continue
		}
		inner := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(ln, "("), ")"))
		parts := strings.Split(inner, ";")
		var cdDir, linkTarget, linkName string
		for _, part := range parts {
			fields := strings.Fields(strings.TrimSpace(part))
			if len(fields) == 2 && fields[0] == "cd" {
				cdDir = fields[1]
			} else if len(fields) == 4 && fields[0] == "ln" && fields[1] == "-sf" {
				linkTarget = fields[2]
				linkName = fields[3]
			}
		}
		if cdDir == "" || linkTarget == "" || linkName == "" {
			continue
		}

		// Canonicalize link location and target location
		linkRel := canonicalRelPath(filepath.Join(cdDir, linkName), usrBin, usrSbin, usrLib, usrLib64)
		var targetRel string
		if strings.HasPrefix(linkTarget, "/") {
			targetRel = canonicalRelPath(linkTarget, usrBin, usrSbin, usrLib, usrLib64)
		} else {
			targetRel = canonicalRelPath(filepath.Join(cdDir, linkTarget), usrBin, usrSbin, usrLib, usrLib64)
		}

		// Skip protected paths
		if isProtected("", linkRel) {
			continue
		}
		// Skip self-loops and usr-merge loops (e.g. usr/bin/tar -> /bin/tar or usr/bin/loginctl -> /usr/bin/loginctl)
		if linkRel == targetRel {
			continue
		}
		// Skip dangling symlinks (target does not exist on targetRoot)
		if _, err := os.Lstat(rootPath("/" + targetRel)); err != nil {
			continue
		}
		// Never overwrite an existing regular file with a symlink pointing to the same basename
		linkAbs := rootPath("/" + linkRel)
		if fi, err := os.Lstat(linkAbs); err == nil && fi.Mode().IsRegular() && filepath.Base(targetRel) == filepath.Base(linkRel) {
			continue
		}

		_ = os.MkdirAll(filepath.Dir(linkAbs), 0755)
		_ = os.Remove(linkAbs)
		if err := os.Symlink(linkTarget, linkAbs); err == nil {
			created = append(created, "/"+linkRel)
		}
	}
	return created, nil
}

func ensureLib64InLdSoConf() {
	conf := rootPath("/etc/ld.so.conf")
	b, err := os.ReadFile(conf)
	if err != nil {
		return
	}
	txt := string(b)
	var add []string
	for _, dir := range []string{"/lib64", "/usr/lib64"} {
		if !strings.Contains(txt, dir) {
			add = append(add, dir)
		}
	}
	if len(add) > 0 {
		if len(txt) > 0 && !strings.HasSuffix(txt, "\n") {
			txt += "\n"
		}
		txt += strings.Join(add, "\n") + "\n"
		_ = os.WriteFile(conf, []byte(txt), 0644)
	}
}

func runLdconfig() {
	ensureLib64InLdSoConf()
	if targetRoot == "/" {
		_ = exec.Command("ldconfig").Run()
	} else {
		_ = exec.Command("ldconfig", "-r", targetRoot).Run()
	}
}

// Keep buffered responses for subsequent per-package prompts.
var promptInput = bufio.NewReader(os.Stdin)

func confirmPrompt(prompt string, defaultYes bool) bool {
	fmt.Print(prompt)
	ans, err := promptInput.ReadString('\n')
	if err != nil {
		return false
	}
	ans = strings.ToLower(strings.TrimSpace(ans))
	if ans == "" {
		return defaultYes
	}
	return ans == "y" || ans == "yes"
}

func formatSize(bytes int64) string {
	if bytes < 1024 {
		return fmt.Sprintf("%d B", bytes)
	}
	if bytes < 1024*1024 {
		return fmt.Sprintf("%.1f KB", float64(bytes)/1024.0)
	}
	return fmt.Sprintf("%.2f MB", float64(bytes)/(1024.0*1024.0))
}

func saveRecord(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".record-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0644); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), path)
}

// Always visit children, including those of a current package. Only an
// explicit install forces reinstallation of the root at the same version.
func resolveDeps(idx *RepoIndex, inst map[string]InstalledRecord, names []string, reinstall bool) ([]Package, error) {
	byName := make(map[string]Package, len(idx.Packages))
	for _, p := range idx.Packages {
		if _, ok := byName[p.Name]; ok {
			return nil, fmt.Errorf("duplicate package %q in index", p.Name)
		}
		byName[p.Name] = p
	}
	explicit := make(map[string]bool, len(names))
	for _, n := range names {
		explicit[n] = reinstall
	}
	var order []Package
	seen := make(map[string]bool)
	var visit func(string, string) error
	visit = func(name, parent string) error {
		if seen[name] {
			return nil
		}
		p, ok := byName[name]
		if !ok {
			if parent != "" {
				return fmt.Errorf("%s requires %s, missing from repository", parent, name)
			}
			return fmt.Errorf("package %q not found", name)
		}
		seen[name] = true
		for _, dep := range p.Deps {
			if err := visit(dep, name); err != nil {
				return err
			}
		}
		rec, exists := inst[name]
		if explicit[name] || !exists || newer(p.Version, rec.Version) {
			order = append(order, p)
		}
		return nil
	}
	for _, n := range names {
		if err := visit(n, ""); err != nil {
			return nil, err
		}
	}
	return order, nil
}

func updatePlan(idx *RepoIndex, inst map[string]InstalledRecord, args []string) ([]Package, error) {
	cfg := loadWCLConfig()
	roots := append([]string(nil), args...)
	if len(args) == 0 || (len(args) == 1 && args[0] == "all") {
		roots = nil
		ignored := cfg.Pkg.IgnorePkg
		for _, p := range idx.Packages {
			if p.Category == "wcl" {
				for _, prev := range p.PreviousNames {
					if ignored[prev] {
						ignored[p.Name] = true
					}
				}
			}
		}
		for name := range inst {
			if ignored[name] {
				fmt.Printf("Skipping ignored package: %s\n", name)
				continue
			}
			if _, ok := findPkg(idx, name); ok {
				roots = append(roots, name)
			}
		}
	} else {
		for _, n := range args {
			if _, ok := inst[n]; !ok {
				return nil, fmt.Errorf("%s is not installed", n)
			}
		}
	}
	sort.Strings(roots)
	return resolveDeps(idx, inst, roots, false)
}

// Mark the plan before printing or starting download workers. Display roles
// are independent of installation reasons used for dependency removal.
func markPlan(plan []Package, requested []string, installed map[string]InstalledRecord, update bool) {
	all := update && (len(requested) == 0 || (len(requested) == 1 && requested[0] == "all"))
	targets := make(map[string]bool, len(requested))
	for _, name := range requested {
		targets[name] = true
	}
	for i := range plan {
		p := &plan[i]
		rec, exists := installed[p.Name]
		switch {
		case !all && targets[p.Name], all && rec.Reason == "explicit":
			p.displayColor = "38;5;251"
		case !all, !exists, rec.Reason == "dep":
			p.displayColor = "38;5;245"
		default:
			p.displayColor = ""
		}
	}
}

func (p Package) label(cfg *WCLConfig, text string) string {
	if p.displayColor == "" {
		return text
	}
	return colorize(cfg, p.displayColor, text)
}

func downloadPlan(plan []Package, cfg *WCLConfig) error {
	workers := cfg.Pkg.ParallelDownloads
	if workers < 1 {
		workers = 1
	}
	if workers == 1 || len(plan) <= 1 {
		for _, p := range plan {
			if _, err := downloadAndVerify(p, cfg, false, nil); err != nil {
				return err
			}
		}
		return nil
	}
	if workers > len(plan) {
		workers = len(plan)
	}
	if cfg.Pkg.ProgressStyle != "quiet" {
		fmt.Printf("Downloading %d packages (%d parallel)...\n", len(plan), workers)
	}
	return downloadParallel(plan, cfg, workers)
}

func installPlan(plan []Package, explicit map[string]bool) error {
	if os.Geteuid() != 0 {
		return errors.New("root privileges required (run with sudo)")
	}
	cfg := loadWCLConfig()
	// Fail on a missing archive or checksum mismatch before replacing files.
	if err := downloadPlan(plan, cfg); err != nil {
		return err
	}
	pkgNames := make([]string, 0, len(plan))
	for _, p := range plan {
		pkgNames = append(pkgNames, p.Name)
	}
	action := "update"
	if explicit != nil {
		action = "install"
	}
	runHooks(cfg, "pre", action, pkgNames)
	for _, p := range plan {
		reason := ""
		if explicit != nil {
			if explicit[p.Name] {
				reason = "explicit"
			} else {
				reason = "dep"
			}
		}
		if err := installPackage(p, reason, cfg); err != nil {
			return err
		}
	}
	if cfg.Pkg.RunLdconfig {
		runLdconfig()
	}
	runHooks(cfg, "post", action, pkgNames)
	return nil
}

func cmdInstall(names []string, autoYes bool) error {
	if len(names) == 0 {
		return errors.New("usage: fertege -a [-y] <pkg>...")
	}
	cfg := loadWCLConfig()
	idx, err := loadIndex()
	if err != nil {
		return err
	}
	inst := loadInstalled()
	if err := migrateNames(idx, inst, names); err != nil {
		return err
	}
	pkgs, err := resolveDeps(idx, inst, names, true)
	if err != nil {
		return err
	}
	var totalBytes int64
	for _, p := range pkgs {
		totalBytes += p.Size
	}
	markPlan(pkgs, names, inst, false)
	fmt.Println("Packages to install:")
	for _, p := range pkgs {
		fmt.Printf("  %s (%s) [%s]\n", p.label(cfg, p.Name), p.Version, formatSize(p.Size))
	}
	fmt.Printf("Total download size: %s\n", formatSize(totalBytes))
	if !autoYes && !cfg.Pkg.AutoConfirm && !confirmPrompt("You would install packages? [Y/n]: ", true) {
		fmt.Println("Aborted.")
		return nil
	}
	explicit := make(map[string]bool, len(names))
	for _, n := range names {
		explicit[n] = true
	}
	return installPlan(pkgs, explicit)
}

// Only recover empty records for exact repository filenames.
func recoverEmptyRecords(idx *RepoIndex, inst map[string]InstalledRecord) {
	for _, p := range idx.Packages {
		if _, ok := inst[p.Name]; ok || filepath.Base(p.Name) != p.Name || p.Name == "" {
			continue
		}
		st, err := os.Lstat(filepath.Join(installedDir(), p.Name+".json"))
		if err == nil && st.Mode().IsRegular() && st.Size() == 0 {
			inst[p.Name] = InstalledRecord{Name: p.Name, Version: "empty record"}
		}
	}
}

func cmdUpdate(args []string, autoYes bool, mode installMode, only bool) error {
	if err := cmdSync(); err != nil {
		return err
	}
	idx, err := loadIndex()
	if err != nil {
		return err
	}
	inst := loadInstalled()
	if err := migrateNames(idx, inst, args); err != nil {
		return err
	}
	recoverEmptyRecords(idx, inst)
	// Use the running system binary as a floor if its record is missing or stale.
	if targetRoot == "/" {
		if rec, ok := inst["fertege"]; !ok || newer(version+"-1", rec.Version) {
			if exe, e := os.Executable(); e == nil && exe == "/usr/bin/fertege" {
				inst["fertege"] = InstalledRecord{Name: "fertege", Version: version + "-1"}
			}
		}
	}
	if len(inst) == 0 {
		fmt.Println("No packages installed via fertege yet.")
		return nil
	}
	toUpdate, err := updatePlan(idx, inst, args)
	if err != nil {
		return err
	}
	if len(toUpdate) == 0 {
		fmt.Println("Everything is up to date.")
		return nil
	}
	var totalBytes int64
	cfg := loadWCLConfig()
	markPlan(toUpdate, args, inst, true)
	if mode != binaryInstall {
		return sourcePlan(toUpdate, inst, nil, autoYes, only, mode)
	}
	fmt.Println("Packages to update:")
	for _, p := range toUpdate {
		totalBytes += p.Size
		from := "new dependency"
		if old, ok := inst[p.Name]; ok {
			from = old.Version
		}
		fmt.Printf("  %s (%s -> %s) [%s]\n", p.label(cfg, p.Name), from, p.Version, formatSize(p.Size))
	}
	fmt.Printf("Total download size: %s\n", formatSize(totalBytes))
	if !autoYes && !cfg.Pkg.AutoConfirm && !confirmPrompt("You would update packages? [Y/n]: ", true) {
		fmt.Println("Aborted.")
		return nil
	}
	return installPlan(toUpdate, nil)
}

var topLevelSystemDirs = map[string]bool{
	"bin": true, "sbin": true, "lib": true, "lib64": true,
	"usr": true, "etc": true, "var": true, "opt": true,
	"boot": true, "dev": true, "proc": true, "sys": true,
	"run": true, "tmp": true, "home": true, "root": true,
	"mnt": true, "media": true, "srv": true,
}

func canPruneDir(pkgName, cleanAbs string) bool {
	if cleanAbs == "/" || cleanAbs == "." || cleanAbs == "" {
		return false
	}
	rel := strings.TrimPrefix(cleanAbs, "/")
	if rel == "" || topLevelSystemDirs[rel] {
		return false
	}
	if isProtected(pkgName, rel) {
		return false
	}
	if isSymlinkPath(rootPath(cleanAbs)) {
		return false
	}
	return true
}

func removeEmptyParentDirs(pkgName string, removedFiles []string) int {
	dirs := make(map[string]bool)
	for _, f := range removedFiles {
		dir := filepath.Dir(filepath.Clean("/" + strings.TrimPrefix(f, "/")))
		for canPruneDir(pkgName, dir) {
			dirs[dir] = true
			next := filepath.Dir(dir)
			if next == dir {
				break
			}
			dir = next
		}
	}
	sorted := make([]string, 0, len(dirs))
	for d := range dirs {
		sorted = append(sorted, d)
	}
	sort.Slice(sorted, func(i, j int) bool {
		return len(sorted[i]) > len(sorted[j])
	})
	pruned := 0
	for _, d := range sorted {
		if !canPruneDir(pkgName, d) {
			continue
		}
		if err := os.Remove(rootPath(d)); err == nil {
			pruned++
		}
	}
	return pruned
}

func removePackageRecord(name string, inst map[string]InstalledRecord) (int, int, bool, error) {
	recPath := filepath.Join(installedDir(), name+".json")
	b, err := os.ReadFile(recPath)
	if err != nil {
		return 0, 0, false, fmt.Errorf("package %q is not installed via fertege", name)
	}
	var rec InstalledRecord
	if err := json.Unmarshal(b, &rec); err != nil {
		return 0, 0, false, err
	}

	// Build set of files still owned by other installed packages.
	shared := make(map[string]bool)
	for otherName, otherRec := range inst {
		if otherName == name {
			continue
		}
		for _, f := range otherRec.Files {
			shared[filepath.Clean("/"+strings.TrimPrefix(f, "/"))] = true
		}
	}

	var deletedFiles []string
	removed := 0
	for _, f := range rec.Files {
		clean := filepath.Clean("/" + strings.TrimPrefix(f, "/"))
		rel := strings.TrimPrefix(clean, "/")
		if isProtected(name, rel) || shared[clean] {
			continue
		}
		if err := os.Remove(rootPath(clean)); err == nil {
			removed++
			deletedFiles = append(deletedFiles, clean)
		}
	}
	prunedDirs := removeEmptyParentDirs(name, deletedFiles)

	cacheRemoved := false
	if rec.Filename != "" {
		cacheFile := filepath.Join(cacheDir(), filepath.Base(rec.Filename))
		if err := os.Remove(cacheFile); err == nil {
			cacheRemoved = true
		}
	}

	_ = os.Remove(recPath)
	delete(inst, name)
	return removed, prunedDirs, cacheRemoved, nil
}

// Essential system packages that -rs will never auto-remove as unused dependencies.
var essentialPackages = map[string]bool{
	"fertege": true, "wcl-kernel": true, "wcl-kernel-devel": true,
	"aaa_base": true, "aaa_libraries": true, "aaa_terminfo": true,
	"glibc": true, "glibc-solibs": true, "bash": true, "coreutils": true,
	"tar": true, "xz": true, "gzip": true, "bzip2": true, "zstd": true,
	"util-linux": true, "e2fsprogs": true, "xfsprogs": true, "eudev": true,
	"sudo": true, "shadow": true, "openssl": true, "curl": true, "ca-certificates": true,
	"gcc": true, "binutils": true, "zlib": true, "ncurses": true, "readline": true,
	"grep": true, "sed": true, "gawk": true, "findutils": true, "diffutils": true,
	"iproute2": true, "dhcpcd": true, "wpa_supplicant": true, "openssh": true,
	"dbus": true, "elogind": true, "xorg-server": true, "my-dwm": true,
}

// resolveRemoveDeps computes the removal order for -rs: the requested packages plus
// any installed dependencies that are no longer needed by any remaining installed package.
func resolveRemoveDeps(idx *RepoIndex, inst map[string]InstalledRecord, names []string) ([]string, map[string]bool) {
	toRemove := make(map[string]bool)
	var order []string
	autoDeps := make(map[string]bool)

	for _, n := range names {
		if !toRemove[n] {
			toRemove[n] = true
			order = append(order, n)
		}
	}
	if idx == nil {
		return order, autoDeps
	}
	cfgHoldPkg := loadWCLConfig().Pkg.HoldPkg

	pkgDeps := make(map[string][]string, len(idx.Packages))
	for _, p := range idx.Packages {
		pkgDeps[p.Name] = p.Deps
	}

	changed := true
	for changed {
		changed = false
		needed := make(map[string]bool)
		for name := range inst {
			if toRemove[name] {
				continue
			}
			for _, dep := range pkgDeps[name] {
				needed[dep] = true
			}
		}

		var candidates []string
		seenCand := make(map[string]bool)
		for name := range toRemove {
			for _, dep := range pkgDeps[name] {
				if seenCand[dep] || toRemove[dep] {
					continue
				}
				seenCand[dep] = true
				rec, ok := inst[dep]
				if !ok {
					continue
				}
				if essentialPackages[dep] || cfgHoldPkg[dep] || rec.Reason == "explicit" || needed[dep] {
					continue
				}
				candidates = append(candidates, dep)
			}
		}
		sort.Strings(candidates)
		for _, dep := range candidates {
			toRemove[dep] = true
			autoDeps[dep] = true
			order = append(order, dep)
			changed = true
		}
	}
	return order, autoDeps
}

func cmdRemove(names []string, autoYes bool, removeDeps bool) error {
	if len(names) == 0 {
		if removeDeps {
			return errors.New("usage: fertege -rs [-y] <pkg>...")
		}
		return errors.New("usage: fertege -r [-y] <pkg>...")
	}
	if os.Geteuid() != 0 {
		return errors.New("root privileges required (run with sudo)")
	}
	cfg := loadWCLConfig()
	if cfg.Pkg.CleanOrphans {
		removeDeps = true
	}
	inst := loadInstalled()
	for _, name := range names {
		if _, ok := inst[name]; !ok {
			return fmt.Errorf("package %q is not installed via fertege", name)
		}
		if cfg.Pkg.HoldPkg[name] {
			return fmt.Errorf("package %q is protected by hold_pkg in /etc/wcl.conf", name)
		}
	}

	plan := names
	var autoDeps map[string]bool
	if removeDeps {
		idx, err := loadIndex()
		if err != nil {
			return err
		}
		plan, autoDeps = resolveRemoveDeps(idx, inst, names)
	}

	fmt.Println("Packages to remove:")
	for _, name := range plan {
		if autoDeps[name] {
			fmt.Printf("  %s (unused dependency)\n", name)
		} else {
			fmt.Printf("  %s\n", name)
		}
	}
	if !autoYes && !cfg.Pkg.AutoConfirm && !confirmPrompt("You would remove packages? [y/N]: ", false) {
		fmt.Println("Aborted.")
		return nil
	}
	runHooks(cfg, "pre", "remove", plan)
	for _, name := range plan {
		removed, prunedDirs, cacheRemoved, err := removePackageRecord(name, inst)
		if err != nil {
			return err
		}
		extra := ""
		if prunedDirs > 0 {
			extra += fmt.Sprintf(", %d empty dirs removed", prunedDirs)
		}
		if cacheRemoved {
			extra += ", cache cleared"
		}
		fmt.Printf("Removed %s (%d files deleted%s)\n", name, removed, extra)
		appendLog(cfg, "REMOVE", fmt.Sprintf("%s (%d files deleted)", name, removed))
	}
	if cfg.Pkg.RunLdconfig {
		runLdconfig()
	}
	runHooks(cfg, "post", "remove", plan)
	return nil
}

func usage() {
	fmt.Printf(`fertege %s - White Cat Linux package manager (repo: %s)

Usage:
  fertege [--root <dir>] [--config-file <path>] <command>

  sync                          Update local package index
  -l [--installed]              List available or installed packages
  -src [-y] [--build-only] <pkg>...    Require source builds, no binary fallback
  -gb, --binary <pkg>...               Download and install binaries, overriding use.src
  -s <query>                    Search packages by name or description
  -i <pkg>                      Show package details
  -a [-src|-gb] [-y] <pkg>...     Install packages (see [pkg] use.src)
  -au [-src|-gb] [-y] [pkg...|all]     Update packages and restore missing dependencies
  -r [-y] <pkg>...              Remove installed package files
  -rs [-y] <pkg>...             Remove packages and their unused dependencies
  --config | config             Show active /etc/wcl.conf settings
  --init-config                 Auto-detect system and generate /etc/wcl.conf
  edit                          Edit /etc/wcl.conf and apply changes (via make-wcl)
  apply [--dry-run] [--no-pkg]  Apply /etc/wcl.conf system settings (via make-wcl)
`, version, getRepoURL())
}

func runMakeWCLSubcommand(subcmd string, extraArgs []string) error {
	if targetRoot == "/" && os.Geteuid() != 0 {
		return errors.New("root privileges required (run with sudo)")
	}
	_ = ensureGlobalWCLConf(false)
	bin, err := exec.LookPath("make-wcl")
	if err != nil {
		fmt.Println("make-wcl is not installed; installing it from repository...")
		if instErr := cmdInstall([]string{"make-wcl"}, true); instErr != nil {
			return fmt.Errorf("failed to install make-wcl: %w", instErr)
		}
		bin, err = exec.LookPath("make-wcl")
		if err != nil {
			bin = "/usr/bin/make-wcl"
		}
	}
	cmdArgs := append([]string{subcmd}, extraArgs...)
	c := exec.Command(bin, cmdArgs...)
	c.Stdin = os.Stdin
	c.Stdout = os.Stdout
	c.Stderr = os.Stderr
	return c.Run()
}

func parseGlobalFlags(raw []string) []string {
	var out []string
	for i := 0; i < len(raw); i++ {
		a := raw[i]
		if a == "--root" && i+1 < len(raw) {
			targetRoot = filepath.Clean(raw[i+1])
			i++
			continue
		}
		if strings.HasPrefix(a, "--root=") {
			targetRoot = filepath.Clean(strings.TrimPrefix(a, "--root="))
			continue
		}
		if (a == "--config-file" || a == "-c") && i+1 < len(raw) {
			customConfigPath = raw[i+1]
			i++
			continue
		}
		if strings.HasPrefix(a, "--config-file=") {
			customConfigPath = strings.TrimPrefix(a, "--config-file=")
			continue
		}
		out = append(out, a)
	}
	return out
}

func splitYesFlag(args []string) ([]string, bool) {
	var clean []string
	autoYes := false
	for _, a := range args {
		if a == "-y" || a == "--yes" {
			autoYes = true
			continue
		}
		clean = append(clean, a)
	}
	return clean, autoYes
}

func main() {
	rest := parseGlobalFlags(os.Args[1:])
	if len(rest) < 1 {
		usage()
		os.Exit(1)
	}
	rest, source, only := splitSourceFlags(rest)
	cmd := rest[0]
	args, autoYes := splitYesFlag(rest[1:])
	var err error
	switch cmd {
	case "sync":
		_ = ensureGlobalWCLConf(false)
		err = cmdSync()
	case "-l", "list":
		installedOnly := len(args) > 0 && (args[0] == "--installed" || args[0] == "-i")
		err = cmdList(installedOnly)
	case "-s", "search":
		if len(args) < 1 {
			err = errors.New("usage: fertege -s <query>")
		} else {
			err = cmdSearch(args[0])
		}
	case "-i", "info":
		if len(args) < 1 {
			err = errors.New("usage: fertege -i <pkg>")
		} else {
			err = cmdInfo(args[0])
		}
	case "-a", "install", "-au", "update":
		_ = ensureGlobalWCLConf(false)
		args, mode, errMode := chooseMode(args, loadWCLConfig().Pkg.UseSrc, source)
		if errMode != nil {
			err = errMode
		} else if cmd == "-au" || cmd == "update" {
			err = cmdUpdate(args, autoYes, mode, only)
		} else if mode == binaryInstall {
			err = cmdInstall(args, autoYes)
		} else {
			err = cmdSource(args, autoYes, only, mode)
		}
	case "-r", "remove":
		_ = ensureGlobalWCLConf(false)
		err = cmdRemove(args, autoYes, false)
	case "-rs", "-Rs", "remove-deps":
		_ = ensureGlobalWCLConf(false)
		err = cmdRemove(args, autoYes, true)
	case "--config", "config":
		err = cmdShowConfig()
	case "--init-config", "init-config":
		if targetRoot == "/" && os.Geteuid() != 0 {
			err = errors.New("root privileges required (run with sudo)")
		} else {
			err = ensureGlobalWCLConf(true)
		}
	case "edit", "apply":
		err = runMakeWCLSubcommand(cmd, rest[1:])
	case "-h", "--help", "help":
		usage()
	case "-v", "--version", "version":
		fmt.Println(filepath.Base(os.Args[0]), version)
	default:
		usage()
		os.Exit(1)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}
