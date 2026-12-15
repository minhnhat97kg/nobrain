package nobrain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

const (
	capBytes   = 4 << 20 // a file larger than this is sent as head + tail
	halfBytes  = 2 << 20
	maxTimeout = 86400
)

var errCancelled = errors.New("cancelled")

// filterEnv applies the shell_environment_policy.
func filterEnv(env []string, p EnvPolicy) []string {
	core := map[string]bool{"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true, "LANG": true, "TERM": true, "TMPDIR": true}
	var out []string
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		if p.Inherit == "none" || p.Inherit == "core" && !core[k] {
			continue
		}
		drop := false
		for _, pat := range p.Exclude {
			if ok, _ := path.Match(strings.ToUpper(pat), strings.ToUpper(k)); ok {
				drop = true
			}
		}
		if !drop {
			out = append(out, kv)
		}
	}
	for k, v := range p.Set {
		out = append(out, k+"="+v)
	}
	return out
}

// runBash runs command in its own process group with output going to file out
// (never held in memory) and returns the tail line. Cancel or timeout kills
// the whole group.
func runBash(ctx context.Context, command, dir string, env []string, timeout time.Duration, out string) (string, error) {
	shell, err := exec.LookPath("bash")
	if err != nil {
		shell = "sh"
	}
	f, err := os.Create(out)
	if err != nil {
		return "", err
	}
	defer f.Close()
	cmd := exec.Command(shell, "-lc", command)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, env, f, f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		return "", err
	}
	kill := func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case err := <-done:
		kill() // stragglers the command left behind
		code := 0
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return fmt.Sprintf("[exit %d, %.1fs]", code, time.Since(start).Seconds()), nil
	case <-timer.C:
		kill()
		<-done
		return fmt.Sprintf("[killed after %ds timeout]", int(timeout.Seconds())), nil
	case <-ctx.Done():
		kill()
		<-done
		return "", errCancelled
	}
}

// readCapped is the output file as the model may see it: whole when small,
// else the first and last 2 MB around a marker.
func readCapped(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, _ := f.Stat()
	if st.Size() <= capBytes {
		b, err := io.ReadAll(f)
		return string(b), err
	}
	head, tail := make([]byte, halfBytes), make([]byte, halfBytes)
	if _, err := io.ReadFull(f, head); err != nil {
		return "", err
	}
	if _, err := f.ReadAt(tail, st.Size()-halfBytes); err != nil {
		return "", err
	}
	return fmt.Sprintf("%s…[%d bytes omitted here; full output: %s]…%s", head, st.Size()-2*halfBytes, p, tail), nil
}

// truncateMiddle keeps the first and last max/2 bytes; the marker names the file.
func truncateMiddle(s string, max int, file string) string {
	if len(s) <= max {
		return s
	}
	keep := max / 2
	h, t := keep, len(s)-keep
	for h > 0 && !utf8.RuneStart(s[h]) {
		h--
	}
	for t < len(s) && !utf8.RuneStart(s[t]) {
		t++
	}
	return fmt.Sprintf("%s\n…[%d bytes omitted here; full output: %s]…\n%s", s[:h], t-h, file, s[t:])
}
