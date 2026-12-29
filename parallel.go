// SPDX-License-Identifier: BSD-2-Clause

package main

import (
	"fmt"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

type transfer struct {
	warnings strings.Builder
	pkg      Package
	start    time.Time
	bytes    atomic.Int64
	network  bool // read only after the worker returns
}

func (t *transfer) Write(p []byte) (int, error) {
	t.bytes.Add(int64(len(p)))
	return len(p), nil
}

func progressRow(cfg *WCLConfig, p Package, width int, size, rate int64, fraction float64, cached bool) string {
	name := strings.Map(func(r rune) rune {
		if r < 32 || r > 126 {
			return '?'
		}
		return r
	}, p.Name)
	pct := "  ?%"
	if fraction >= 0 {
		pct = fmt.Sprintf("%3d%%", int(min(1.0, fraction)*100))
	}
	if width < 12 {
		return pct[:min(len(pct), max(0, width))]
	}
	info := ""
	if width >= 44 {
		info = fmt.Sprintf(" %10s", formatSize(size))
	}
	if width >= 64 {
		speed := formatSize(rate) + "/s"
		if cached {
			speed = "cached"
		}
		info += fmt.Sprintf(" %12s", speed)
	}
	if len(info) > width-16 {
		info = ""
	}
	space := width - len(info) - 8
	labelWidth := min(28, space/2)
	if len(name) > labelWidth {
		name = name[:labelWidth-1] + "~"
	}
	n := space - labelWidth
	filled := int(max(0.0, min(1.0, fraction)) * float64(n))
	bar := strings.Repeat("=", filled) + strings.Repeat(" ", n-filled)
	return p.label(cfg, name) + strings.Repeat(" ", labelWidth-len(name)) + info + " [" + bar + "] " + pct
}

func speed(n int64, start time.Time) int64 {
	return int64(float64(n) / max(time.Since(start).Seconds(), 0.001))
}

func liveProgress(cfg *WCLConfig) bool {
	return (cfg.Pkg.ProgressStyle == "bar" || cfg.Pkg.ProgressStyle == "") && columns() > 0
}

// Workers count bytes. Only the scheduler moves the cursor or prints rows.
func downloadParallel(plan []Package, cfg *WCLConfig, workers int) error {
	type result struct {
		t   *transfer
		err error
	}
	results := make(chan result, workers)
	active := make([]*transfer, 0, workers)
	start := time.Now()
	var firstErr error
	var total, complete, received int64
	known := true
	for _, p := range plan {
		total += p.Size
		known = known && p.Size > 0
	}
	next, done, lines := 0, 0, 0
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	live := liveProgress(cfg)
	var finished, warnings string
	for {
		for firstErr == nil && next < len(plan) && len(active) < workers {
			t := &transfer{pkg: plan[next], start: time.Now()}
			active = append(active, t)
			next++
			go func() {
				_, err := downloadAndVerify(t.pkg, cfg, true, t)
				results <- result{t, err}
			}()
		}
		if live {
			w, h := terminalSize()
			w--
			var out strings.Builder
			if lines > 0 {
				fmt.Fprintf(&out, "\033[%dA\r\033[J", lines)
			}
			lines = 0
			if warnings != "" {
				fmt.Print(out.String())
				out.Reset()
				fmt.Fprint(os.Stderr, warnings)
				warnings = ""
			}
			out.WriteString(finished)
			finished = ""
			if firstErr == nil {
				transferred := received
				ready := complete
				for i, t := range active {
					n := t.bytes.Load()
					transferred += n
					ready += min(n, t.pkg.Size)
					if i >= h-2 {
						continue
					}
					frac := -1.0
					if t.pkg.Size > 0 {
						frac = float64(n) / float64(t.pkg.Size)
					}
					out.WriteString(progressRow(cfg, t.pkg, w, n, speed(n, t.start), frac, false) + "\n")
					lines++
				}
				frac := float64(done) / float64(len(plan))
				if known {
					frac = float64(ready) / float64(total)
				}
				title := fmt.Sprintf("Total (%d/%d)", done, len(plan))
				out.WriteString(progressRow(cfg, Package{Name: title}, w, transferred, speed(transferred, start), frac, false) + "\n")
				lines++
			}
			fmt.Print(out.String())
		}
		if len(active) == 0 {
			return firstErr
		}
		select {
		case <-ticker.C:
			continue
		case r := <-results:
			t := r.t
			if live {
				warnings = t.warnings.String()
			} else if t.warnings.Len() > 0 {
				fmt.Fprint(os.Stderr, t.warnings.String())
			}
			for i, item := range active {
				if item == t {
					active = append(active[:i], active[i+1:]...)
					break
				}
			}
			if r.err != nil {
				if firstErr == nil {
					firstErr = r.err
				}
				continue
			}
			done++
			p := t.pkg
			complete += p.Size
			n := t.bytes.Load()
			received += n
			if live {
				size := n
				if !t.network {
					size = p.Size
				}
				finished = progressRow(cfg, p, columns()-1, size, speed(n, t.start), 1, !t.network) + "\n"
			} else if cfg.Pkg.ProgressStyle != "quiet" {
				fmt.Printf("  Downloaded %s (%s)\n", p.label(cfg, p.Filename), formatSize(p.Size))
			}
		}
	}
}
