// Command loopy is a standalone CLI for the loop agent harness.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/minhnhat97kg/loopy"
	"github.com/minhnhat97kg/loopy/provider"
)

func main() {
	fs := flag.NewFlagSet("loopy", flag.ExitOnError)
	prompt := fs.String("p", "", "task; without it the task is read from stdin")
	cont := fs.Bool("c", false, "continue the latest session of this directory")
	interactive := fs.Bool("i", false, "interactive: read messages from stdin until EOF")
	model := fs.String("model", "", "model name, or PROVIDER/MODEL")
	prov := fs.String("provider", "", "provider: anthropic, openai-chat or a custom one")
	baseURL := fs.String("base-url", "", "API base URL, e.g. http://localhost:8000/v1 (an OpenAI-compatible server)")
	effort := fs.String("effort", "", "reasoning effort: none|low|medium|high")
	maxTurns := fs.Int("max-turns", 0, "stop after N turns")
	maxCost := fs.Float64("max-cost", 0, "stop after USD")
	listModels := fs.Bool("models", false, "list the provider's models and exit")
	if err := fs.Parse(os.Args[1:]); err != nil || fs.NArg() > 0 {
		os.Exit(2)
	}
	if *listModels {
		cfg, err := loopy.LoadConfig(loopy.RuntimeConfigPath())
		if err != nil {
			fmt.Fprintln(os.Stderr, "loopy:", err)
			os.Exit(1)
		}
		applyModel(&cfg, *prov, *model, *baseURL)
		os.Exit(printModels(cfg.Resolve()))
	}
	wd, _ := os.Getwd()
	task := *prompt
	st, _ := os.Stdin.Stat()
	stdinTTY := st != nil && st.Mode()&os.ModeCharDevice != 0
	if !*interactive && task == "" && !stdinTTY {
		b, _ := io.ReadAll(os.Stdin)
		task = strings.TrimSpace(string(b))
	}
	// With no task and a terminal on stdin, `loopy` starts the TUI directly.
	if !*interactive && task == "" && stdinTTY {
		*interactive = true
	}
	if !*interactive && task == "" && !*cont {
		fmt.Fprintln(os.Stderr, "loopy: no task; use -p PROMPT or pipe it on stdin")
		os.Exit(2)
	}
	s, cfg, p, err := openRun(runOpts{cont: *cont, wd: wd, model: *model, provider: *prov, baseURL: *baseURL, effort: *effort, maxTurns: *maxTurns, maxCost: *maxCost, allowNoKey: *interactive})
	if err != nil {
		fmt.Fprintln(os.Stderr, "loopy:", err)
		os.Exit(1)
	}
	defer s.Close()
	if *interactive {
		os.Exit(runInteractive(s, cfg, p, *cont, *prompt))
	}
	a, err := loopy.NewAgent(s, cfg, p, task, *cont)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loopy:", err)
		os.Exit(1)
	}
	a.Out = os.Stderr
	fmt.Fprintln(os.Stderr, "session:", s.Dir)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	res := a.Run(ctx)
	fmt.Fprintln(os.Stdout, res.Summary)
	if res.Status != "done" {
		fmt.Fprintln(os.Stderr, "loopy: ended with", res.Status)
		os.Exit(1)
	}
}

// applyModel applies -provider, -model (PROVIDER/MODEL too) and -base-url.
func applyModel(cfg *loopy.Config, prov, model, baseURL string) {
	if model != "" {
		if p, m := cfg.SplitModel(model); p != "" {
			prov, model = firstSet(prov, p), m
		}
		cfg.Model = model
	}
	if prov != "" {
		if prov != cfg.ProviderName() {
			cfg.BaseURL = ""
		}
		cfg.Provider = prov
	}
	if baseURL != "" {
		cfg.BaseURL = baseURL
	}
}

func firstSet(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

type runOpts struct {
	cont     bool
	wd       string
	model    string
	provider string
	baseURL  string
	effort   string
	maxTurns int
	maxCost  float64
	// allowNoKey starts without an API key (interactive: /login can add one).
	allowNoKey bool
}

// openRun picks the session dir (new, the latest of wd, or $FREEHAND_SESSION
// with -c), loads the config, builds the provider and locks the session.
func openRun(o runOpts) (*loopy.Session, loopy.Config, provider.Provider, error) {
	root := loopy.SessionsDir()
	dir := ""
	if o.cont {
		dir = os.Getenv("FREEHAND_SESSION")
	}
	if o.cont && dir == "" {
		var err error
		if dir, err = loopy.LatestSession(root, o.wd); err != nil {
			return nil, loopy.Config{}, nil, err
		}
	} else if dir == "" {
		dir = filepath.Join(root, loopy.NewSessionID())
	}
	paths := []string{loopy.RuntimeConfigPath()}
	if o.cont {
		paths = append(paths, filepath.Join(dir, "config.json"))
	}
	cfg, err := loopy.LoadConfig(paths...)
	if err != nil {
		return nil, loopy.Config{}, nil, err
	}
	if !o.cont {
		cfg.Workdir = o.wd
	}
	applyModel(&cfg, o.provider, o.model, o.baseURL)
	if o.effort != "" {
		cfg.Effort = o.effort
	}
	if o.maxTurns > 0 {
		cfg.MaxTurns = o.maxTurns
	}
	if o.maxCost > 0 {
		cfg.MaxCostUSD = &o.maxCost
	}
	cfg = cfg.Resolve()
	p, err := loopy.NewProvider(cfg)
	if errors.Is(err, loopy.ErrNoKey) && o.allowNoKey {
		p, err = missingKey{err}, nil
	}
	if err != nil {
		return nil, loopy.Config{}, nil, err
	}
	if !o.cont {
		if _, err := os.Stat(filepath.Join(dir, "transcript.json")); err == nil {
			return nil, loopy.Config{}, nil, fmt.Errorf("session %s exists; use -c to continue it", dir)
		}
	}
	s, err := loopy.OpenSession(dir)
	if err != nil {
		return nil, loopy.Config{}, nil, err
	}
	return s, cfg, p, nil
}

const help = `/new, /clear  start a new session
/model [M]    show or switch the model
/models [F]   list the provider's models (F filters)
/login [P]    save an API key (P: anthropic | openai-chat)
/logout [P]   remove a saved API key
/effort [E]   show or set reasoning effort (none|low|medium|high)
/think [on|off]  show or hide the model's reasoning
/compact      summarise the earlier conversation to free context
/context      context used, turns, cost
/quit, /exit  leave (Ctrl-D also works)
/help         this list

Tab completes commands, @file paths and model names; Up/Down recall history.`

// runInteractive runs one Agent per message until stdin ends. Ctrl-C cancels
// the current run only; while idle it is ignored.
func runInteractive(s *loopy.Session, cfg loopy.Config, p provider.Provider, resume bool, first string) int {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, os.Interrupt)
	defer signal.Stop(sigs)
	drainSigs := func() {
		select {
		case <-sigs:
		default:
		}
	}
	// The tty echoes the bracketed-paste markers as ^[[200~ unless control characters are echoed raw.
	stty := exec.Command("stty", "-echoctl")
	stty.Stdin = os.Stdin
	_ = stty.Run()
	in := bufio.NewReader(os.Stdin)
	var logw io.Writer = os.Stderr
	prompt := "› "
	showThink := true
	shownImages := map[string]bool{}
	if resume {
		processTranscriptImages(s.Dir, cfg.Workdir, shownImages, false)
	}
	var stream *streamer
	if isTTY(os.Stderr) && isTTY(os.Stdout) {
		stream = newStreamer(cfg.Workdir, shownImages)
		logw, prompt = &colorLog{w: os.Stderr, stream: stream}, cPurple+cBold+"› "+cReset
	}
	mc := &modelCache{}
	mc.reset(p)
	var ed *lineEditor
	if isTTY(os.Stdin) && isTTY(os.Stderr) {
		ed = newLineEditor(in, os.Stderr, cfg.Workdir, func() []string {
			ms := []string{cfg.Model}
			for k := range cfg.ModelOverrides {
				if _, m, ok := strings.Cut(k, "/"); ok {
					ms = append(ms, m)
				}
			}
			return append(ms, mc.cached()...)
		})
		meta := cfg.Model
		if cfg.Effort != "" {
			meta += " · effort " + cfg.Effort
		}
		fmt.Fprintf(os.Stderr, "%s%s%s %s· %s · / for commands%s\n", cBold, "loopy", cReset, cDim, meta, cReset)
		if _, ok := p.(missingKey); ok {
			fmt.Fprintf(os.Stderr, "%snot logged in to %s · /login to add an API key%s\n", cDim, cfg.ProviderName(), cReset)
		}
	}
	sessionDir := s.Dir
	msg := first
	for {
		if msg == "" {
			drainSigs()
			var line string
			var err error
			if ed != nil {
				line, err = ed.readLine(prompt)
			} else {
				fmt.Fprint(os.Stderr, "\x1b[?2004h"+prompt)
				line, err = readMessage(in)
			}
			if err == io.EOF {
				return 0
			}
			if err != nil {
				fmt.Fprintln(os.Stderr, "loopy:", err)
				return 1
			}
			msg = strings.TrimSpace(line)
			if msg == "" {
				continue
			}
			if msg == "/quit" || msg == "/exit" {
				return 0
			}
			if handled := loopyCommand(msg, &s, &cfg, &p, &resume, &showThink, stream, ed, mc); handled {
				if s.Dir != sessionDir {
					sessionDir = s.Dir
					shownImages = map[string]bool{}
					if stream != nil {
						stream.shownImages = shownImages
					}
					if resume {
						processTranscriptImages(s.Dir, cfg.Workdir, shownImages, false)
					}
				}
				msg = ""
				continue
			}
			showTextImages(os.Stderr, msg, cfg.Workdir, shownImages)
		}
		drainSigs()
		if mk, ok := p.(missingKey); ok {
			fmt.Fprintln(os.Stderr, "loopy:", mk.err)
			msg = ""
			continue
		}
		a, err := loopy.NewAgent(s, cfg, p, msg, resume)
		if err != nil {
			fmt.Fprintln(os.Stderr, "loopy:", err)
			return 1
		}
		resume, msg = true, ""
		a.Out = logw
		if stream != nil {
			a.OnText = stream.write
			a.OnReasoning = stream.think
			stream.startThinking()
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() {
			select {
			case <-sigs:
				cancel()
			case <-done:
			}
		}()
		before := s.Meta()
		res := a.Run(ctx)
		if stream != nil {
			stream.stopThinking()
		}
		close(done)
		cancel()
		after := s.Meta()
		if stream != nil && res.Status == "done" {
			stream.final(res.Summary)
		} else {
			if stream != nil {
				stream.endLine()
			}
			fmt.Fprintln(os.Stdout, res.Summary)
		}
		if res.Status != "done" {
			fmt.Fprintln(logw, "loopy: ended with", res.Status)
		}
		printTurnMeta(before, after)
		processTranscriptImages(s.Dir, cfg.Workdir, shownImages, true)
	}
}

func printTurnMeta(before, after loopy.Meta) {
	if !isTTY(os.Stderr) {
		return
	}
	var parts []string
	if after.LastContext > 0 {
		parts = append(parts, fmt.Sprintf("context %d", after.LastContext))
	}
	if n := after.Turn - before.Turn; n > 0 {
		if n == 1 {
			parts = append(parts, "1 turn")
		} else {
			parts = append(parts, fmt.Sprintf("%d turns", n))
		}
	}
	if n := after.ToolCalls - before.ToolCalls; n > 0 {
		if n == 1 {
			parts = append(parts, "1 tool")
		} else {
			parts = append(parts, fmt.Sprintf("%d tools", n))
		}
	}
	if len(parts) == 0 {
		return
	}
	fmt.Fprintf(os.Stderr, "%s  %s%s\n", cDim, strings.Join(parts, " · "), cReset)
}

func loopyCommand(msg string, s **loopy.Session, cfg *loopy.Config, p *provider.Provider, resume *bool, showThink *bool, stream *streamer, ed *lineEditor, mc *modelCache) bool {
	name, arg, _ := strings.Cut(msg, " ")
	arg = strings.TrimSpace(arg)
	switch name {
	case "/help":
		fmt.Fprintln(os.Stderr, help)
	case "/login":
		loginCommand(ed, arg, *s, cfg, p, mc)
	case "/logout":
		logoutCommand(arg, cfg, p, mc)
	case "/models":
		modelsCommand(arg, *cfg, mc)
	case "/new", "/clear":
		ns, err := loopy.OpenSession(filepath.Join(loopy.SessionsDir(), loopy.NewSessionID()))
		if err != nil {
			fmt.Fprintln(os.Stderr, "loopy:", err)
			return true
		}
		(*s).Close()
		*s, *resume = ns, false
		fmt.Fprintln(os.Stderr, "new session:", ns.Dir)
	case "/model":
		if arg == "" {
			fmt.Fprintln(os.Stderr, "model:", cfg.Model)
			break
		}
		c := *cfg
		if prov, m := c.SplitModel(arg); prov != "" {
			if prov != c.ProviderName() {
				c.BaseURL = "" // the new provider's own endpoint
			}
			c.Provider, arg = prov, m
		}
		c.Model = arg
		c = c.Resolve()
		np, err := loopy.NewProvider(c)
		if err != nil {
			fmt.Fprintln(os.Stderr, "model:", err)
			break
		}
		if c.ProviderName() != cfg.ProviderName() || c.BaseURL != cfg.BaseURL {
			mc.reset(np)
		}
		*cfg, *p = c, np
		_ = (*s).SaveConfig(c)
		fmt.Fprintf(os.Stderr, "model: %s · %s\n", c.Model, c.ProviderName())
	case "/effort":
		if arg == "" {
			if cfg.Effort == "" {
				fmt.Fprintln(os.Stderr, "effort: default")
			} else {
				fmt.Fprintln(os.Stderr, "effort:", cfg.Effort)
			}
			break
		}
		if arg == "default" {
			arg = ""
		}
		switch arg {
		case "", "none", "low", "medium", "high":
		default:
			fmt.Fprintln(os.Stderr, "effort: use none, low, medium or high")
			return true
		}
		c := *cfg
		c.Effort = arg
		c = c.Resolve()
		*cfg = c
		_ = (*s).SaveConfig(c)
		if c.Effort == "" {
			fmt.Fprintln(os.Stderr, "effort: default")
		} else {
			fmt.Fprintln(os.Stderr, "effort:", c.Effort)
		}
	case "/think":
		switch arg {
		case "":
			*showThink = !*showThink
		case "on":
			*showThink = true
		case "off":
			*showThink = false
		default:
			fmt.Fprintln(os.Stderr, "think: use on or off")
			return true
		}
		if stream != nil {
			stream.setThink(*showThink)
		}
		if *showThink {
			fmt.Fprintln(os.Stderr, "think: on")
		} else {
			fmt.Fprintln(os.Stderr, "think: off")
		}
	case "/compact":
		if !*resume {
			fmt.Fprintln(os.Stderr, "compact: nothing to compact")
			break
		}
		a, err := loopy.NewAgent(*s, *cfg, *p, "", true)
		if err == nil {
			a.Out = os.Stderr
			err = a.Compact(context.Background())
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, "compact:", err)
		} else {
			fmt.Fprintf(os.Stderr, "compacted: context %d tokens\n", (*s).Meta().LastContext)
		}
	case "/context":
		m, window := (*s).Meta(), 0
		if cfg.ContextWindow != nil {
			window = *cfg.ContextWindow
		}
		fmt.Fprintf(os.Stderr, "context %d / %d tokens · %d turns · %d tool calls · $%.4f\n", m.LastContext, window, m.Turn, m.ToolCalls, m.Cost)
	default:
		return false
	}
	return true
}

const (
	pasteStart = "\x1b[200~"
	pasteEnd   = "\x1b[201~"
)

// readMessage reads one message: a line, or a bracketed paste (possibly many
// lines) with its markers removed. io.EOF only when nothing was read.
func readMessage(r *bufio.Reader) (string, error) {
	line, err := r.ReadString('\n')
	if line == "" && err != nil {
		return "", err
	}
	if !strings.Contains(line, pasteStart) {
		return strings.TrimRight(line, "\r\n"), nil
	}
	buf := line
	for err == nil && !strings.Contains(buf, pasteEnd) {
		var next string
		next, err = r.ReadString('\n')
		buf += next
	}
	buf = strings.NewReplacer(pasteStart, "", pasteEnd, "").Replace(buf)
	return strings.TrimRight(buf, "\r\n"), nil
}
