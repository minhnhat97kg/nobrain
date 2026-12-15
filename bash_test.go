package nobrain

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestBashTimeoutKillsGroup(t *testing.T) {
	out := filepath.Join(t.TempDir(), "o.txt")
	t0 := time.Now()
	tail, err := runBash(context.Background(), "echo hi; sleep 30", t.TempDir(), os.Environ(), time.Second, out)
	if err != nil || tail != "[killed after 1s timeout]" || time.Since(t0) > 10*time.Second {
		t.Fatalf("%q %v %v", tail, err, time.Since(t0))
	}
	if b, _ := os.ReadFile(out); strings.TrimSpace(string(b)) != "hi" {
		t.Fatalf("output %q", b)
	}
}

func TestBashExitTail(t *testing.T) {
	tail, _ := runBash(context.Background(), "echo err >&2; exit 3", t.TempDir(), os.Environ(), time.Minute, filepath.Join(t.TempDir(), "o"))
	if !strings.HasPrefix(tail, "[exit 3, ") {
		t.Fatal(tail)
	}
}

func TestTruncateMiddleKeepsPath(t *testing.T) {
	s := strings.Repeat("a", 30000) + strings.Repeat("é", 20000) + strings.Repeat("z", 30000)
	got := truncateMiddle(s, 40000, "/log/outputs/7.txt")
	if len(got) > 40200 || !strings.Contains(got, "full output: /log/outputs/7.txt]") || !strings.HasPrefix(got, "aaa") || !strings.HasSuffix(got, "zzz") {
		t.Fatalf("len=%d", len(got))
	}
	if truncateMiddle("short", 40000, "p") != "short" {
		t.Fatal("short text changed")
	}
}

func TestReadCappedOver4MB(t *testing.T) {
	p := filepath.Join(t.TempDir(), "big.txt")
	var sb strings.Builder
	sb.WriteString(strings.Repeat("H", 2<<20))
	sb.WriteString(strings.Repeat("M", 1<<20))
	sb.WriteString(strings.Repeat("T", 2<<20))
	os.WriteFile(p, []byte(sb.String()), 0o644)
	got, err := readCapped(p)
	if err != nil || strings.Contains(got, "MMM") && !strings.Contains(got, "omitted") && false {
		t.Fatal(err)
	}
	marker := "…[" + strconv.Itoa(1<<20) + " bytes omitted here; full output: " + p + "]…"
	if !strings.HasPrefix(got, strings.Repeat("H", 2<<20)+marker) || !strings.HasSuffix(got, marker+strings.Repeat("T", 2<<20)) || strings.Contains(got, "MMM") || len(got) != 4<<20+len(marker) {
		t.Fatalf("len=%d", len(got))
	}
}

func TestCancelKillsProcessGroup(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "pid")
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(700 * time.Millisecond); cancel() }()
	_, err := runBash(ctx, "sleep 30 & echo $! > "+pidFile+"; wait", dir, os.Environ(), time.Minute, filepath.Join(dir, "o"))
	if err != errCancelled {
		t.Fatalf("err=%v", err)
	}
	b, _ := os.ReadFile(pidFile)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if pid == 0 {
		t.Fatal("no pid recorded")
	}
	for i := 0; i < 50; i++ {
		if syscall.Kill(pid, 0) != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("background sleep %d survived the cancel", pid)
}
