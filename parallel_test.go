// SPDX-License-Identifier: BSD-2-Clause
package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestProgressWidth(t *testing.T) {
	cfg := defaultWCLConfig()
	cfg.Pkg.Color = "never"
	for w := 1; w <= 160; w++ {
		row := progressRow(cfg, Package{Name: strings.Repeat("x", 100)}, w, 1234567, 567890, .5, false)
		if len(row) > w || (w >= 12 && !strings.HasSuffix(row, "50%")) {
			t.Fatalf("%d: %q", w, row)
		}
	}
}

func TestParallelProgress(t *testing.T) {
	old := targetRoot
	targetRoot = t.TempDir()
	defer func() { targetRoot = old }()
	var requests atomic.Int32
	both := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 2 {
			close(both)
		}
		select {
		case <-both:
		case <-time.After(2 * time.Second):
			http.Error(w, "serial", 400)
			return
		}
		if r.URL.Path == "/missing" {
			http.NotFound(w, r)
			return
		}
		for i := 0; i < 8; i++ {
			fmt.Fprint(w, strings.Repeat("a", 4096))
			w.(http.Flusher).Flush()
			if r.URL.Path == "/nfacct" {
				time.Sleep(40 * time.Millisecond)
			} else {
				time.Sleep(20 * time.Millisecond)
			}
		}
	}))
	defer server.Close()
	cfg := defaultWCLConfig()
	cfg.Pkg.Mirrors = []string{server.URL}
	cfg.Pkg.CustomRepo = ""
	cfg.Pkg.ParallelDownloads = 2
	cfg.Pkg.AllowInsecureHTTP = true
	cfg.Pkg.Retries = 0
	plan := []Package{{Name: "libnetfilter_acct", Filename: "lib.txz", URL: "lib", Size: 32768}, {Name: "nfacct", Filename: "nfacct.txz", URL: "nfacct", Size: 32768}}
	markPlan(plan, []string{"nfacct"}, nil, false)
	for i := 0; i < 2; i++ {
		if err := downloadPlan(plan, cfg); err != nil {
			t.Fatal(err)
		}
		for _, p := range plan {
			data, err := os.ReadFile(filepath.Join(cacheDir(), p.Filename))
			if err != nil || string(data) != strings.Repeat("a", 32768) {
				t.Fatal(p.Name, err)
			}
		}
	}
	if requests.Load() != 2 {
		t.Fatal("cache miss")
	}
	plan[1] = Package{Name: "missing", Filename: "missing.txz", URL: "missing"}
	if err := downloadPlan(plan, cfg); err == nil {
		t.Fatal("expected failure")
	}
}

func TestSinglePackageProgress(t *testing.T) {
	old := targetRoot
	targetRoot = t.TempDir()
	defer func() { targetRoot = old }()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "abcd")
		w.(http.Flusher).Flush()
		time.Sleep(120 * time.Millisecond)
		fmt.Fprint(w, "efgh")
	}))
	defer server.Close()
	cfg := defaultWCLConfig()
	cfg.Pkg.Mirrors = []string{server.URL}
	cfg.Pkg.AllowInsecureHTTP = true
	cfg.Pkg.CustomRepo = ""
	plan := []Package{{Name: "nfacct", Filename: "nfacct.txz", URL: "nfacct", Size: 8}}
	markPlan(plan, []string{"nfacct"}, nil, false)
	if err := downloadPlan(plan, cfg); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(filepath.Join(cacheDir(), plan[0].Filename)); err != nil || string(data) != "abcdefgh" {
		t.Fatal("bad download", err)
	}
}
