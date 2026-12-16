package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/minhnhat97kg/loopy"
	"github.com/minhnhat97kg/loopy/provider"
)

// missingKey stands in for the provider until /login: loopy starts, but
// sending a message reports the missing key instead of calling a model.
type missingKey struct{ err error }

func (m missingKey) Call(context.Context, provider.Request) (*provider.Response, error) {
	return nil, m.err
}

// modelCache holds the provider's model list, fetched in the background so
// Tab completion never waits on the network.
type modelCache struct {
	mu     sync.Mutex
	models []string
	err    error
	done   chan struct{}
}

const modelsTimeout = 15 * time.Second

// reset forgets the list and starts fetching the models of p.
func (c *modelCache) reset(p provider.Provider) {
	done := make(chan struct{})
	c.mu.Lock()
	c.models, c.err, c.done = nil, nil, done
	c.mu.Unlock()
	go func() {
		defer close(done)
		var ms []string
		var err error
		if mk, ok := p.(missingKey); ok {
			err = mk.err
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), modelsTimeout)
			ms, err = provider.ListModels(ctx, p)
			cancel()
		}
		c.mu.Lock()
		if c.done == done {
			c.models, c.err = ms, err
		}
		c.mu.Unlock()
	}()
}

// cached is what has been fetched so far, without waiting.
func (c *modelCache) cached() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.models
}

// wait blocks until the current fetch ends.
func (c *modelCache) wait() ([]string, error) {
	c.mu.Lock()
	done := c.done
	c.mu.Unlock()
	if done == nil {
		return nil, errors.New("no model list")
	}
	<-done
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.models, c.err
}

var errCancelled = errors.New("cancelled")

// ask reads one answer with the line editor and keeps it out of the history.
func (e *lineEditor) ask(prompt string) (string, error) {
	n := len(e.history)
	s, err := e.readLine(prompt)
	if len(e.history) > n {
		e.history = e.history[:n]
	}
	return strings.TrimSpace(s), err
}

// readSecret reads a line without echoing it; it shows only how many
// characters were typed. Esc or Ctrl-C cancels.
func (e *lineEditor) readSecret(prompt string) (string, error) {
	f := os.Stdin
	old, err := term.MakeRaw(f.Fd())
	if err != nil {
		return "", err
	}
	defer term.Restore(f.Fd(), old)
	var buf []rune
	draw := func() {
		mask := ""
		if n := len(buf); n > 0 {
			mask = cDim + strings.Repeat("•", min(n, 12)) + fmt.Sprintf(" %d chars", n) + cReset
		}
		fmt.Fprint(e.out, "\r\x1b[2K"+prompt+mask)
	}
	draw()
	for {
		k, err := e.readKey()
		if err != nil {
			fmt.Fprint(e.out, "\r\n")
			return "", err
		}
		switch k.kind {
		case keyEnter:
			fmt.Fprint(e.out, "\r\n")
			return strings.TrimSpace(string(buf)), nil
		case keyCtrlC, keyEsc:
			fmt.Fprint(e.out, "\r\n")
			return "", errCancelled
		case keyEOF, keyCtrlD:
			if len(buf) == 0 {
				fmt.Fprint(e.out, "\r\n")
				return "", io.EOF
			}
		case keyBackspace:
			if len(buf) > 0 {
				buf = buf[:len(buf)-1]
			}
		case keyCtrlU, keyCtrlW:
			buf = nil
		case keyPaste:
			buf = append(buf, []rune(strings.TrimSpace(k.text))...)
		case keyRune:
			if k.r >= 0 {
				buf = append(buf, k.r)
			}
		}
		draw()
	}
}

// pickProvider resolves the /login argument, or asks for one from a list;
// the last entry adds a custom OpenAI-compatible endpoint.
func pickProvider(ed *lineEditor, arg string, cfg loopy.Config) (loopy.ProviderInfo, error) {
	if arg != "" {
		if info, ok := cfg.LookupProvider(arg); ok {
			return info, nil
		}
		return askCustom(ed, arg)
	}
	all := cfg.AllProviders()
	for i, p := range all {
		saved := ""
		if loopy.SavedKey(p.Name) != "" {
			saved = cDim + "  · key saved" + cReset
		}
		fmt.Fprintf(os.Stderr, "  %s%d%s  %-12s %s%s%s%s\n", cPurple+cBold, i+1, cReset, p.Name, cDim, p.Desc, cReset, saved)
	}
	fmt.Fprintf(os.Stderr, "  %s%d%s  %-12s %s%s%s\n", cPurple+cBold, len(all)+1, cReset, "custom…", cDim, "OpenAI-compatible server by base URL (splash, llama.cpp, vLLM, Ollama)", cReset)
	ans, err := ed.ask(fmt.Sprintf("provider [1-%d]: ", len(all)+1))
	if err != nil || ans == "" {
		return loopy.ProviderInfo{}, errCancelled
	}
	if n, err := strconv.Atoi(ans); err == nil && n >= 1 && n <= len(all)+1 {
		if n == len(all)+1 {
			return askCustom(ed, "")
		}
		return all[n-1], nil
	}
	if info, ok := cfg.LookupProvider(ans); ok {
		return info, nil
	}
	return askCustom(ed, ans)
}

// askCustom asks for a new custom provider: name, base URL and API type.
func askCustom(ed *lineEditor, name string) (loopy.ProviderInfo, error) {
	var err error
	if name == "" {
		if name, err = ed.ask("name (e.g. splash): "); err != nil || name == "" {
			return loopy.ProviderInfo{}, errCancelled
		}
	}
	if strings.ContainsAny(name, "/ ") {
		return loopy.ProviderInfo{}, fmt.Errorf("provider name %q must not contain / or spaces", name)
	}
	fmt.Fprintf(os.Stderr, "%snew provider %s%s\n", cDim, name, cReset)
	base, err := ed.ask("base URL (e.g. http://localhost:8000/v1): ")
	if err != nil || base == "" {
		return loopy.ProviderInfo{}, errCancelled
	}
	if !strings.Contains(base, "://") {
		base = "http://" + base
	}
	typ, err := ed.ask("API [openai-chat | anthropic] (Enter: openai-chat): ")
	if err != nil {
		return loopy.ProviderInfo{}, errCancelled
	}
	switch typ {
	case "", "openai", "openai-chat":
		typ = "openai-chat"
	case "anthropic":
	default:
		return loopy.ProviderInfo{}, fmt.Errorf("unknown API %q", typ)
	}
	return loopy.ProviderInfo{Name: name, Type: typ, BaseURL: strings.TrimRight(base, "/"), Desc: base}, nil
}

// loginCommand handles /login [provider]: pick a provider (or add a custom
// endpoint), read the key hidden, check it against the model list, save it,
// and offer to switch to the provider.
func loginCommand(ed *lineEditor, arg string, s *loopy.Session, cfg *loopy.Config, p *provider.Provider, mc *modelCache) {
	if ed == nil {
		fmt.Fprintln(os.Stderr, "login: needs a terminal; set ANTHROPIC_API_KEY / OPENAI_API_KEY instead")
		return
	}
	info, err := pickProvider(ed, arg, *cfg)
	if err != nil {
		if err != errCancelled {
			fmt.Fprintln(os.Stderr, "login:", err)
		}
		return
	}
	prompt := fmt.Sprintf("%s API key: ", info.Name)
	if info.Custom() {
		prompt = fmt.Sprintf("%s API key (Enter: none): ", info.Name)
	}
	key, err := ed.readSecret(prompt)
	if err != nil || (key == "" && !info.Custom()) {
		fmt.Fprintln(os.Stderr, "login: cancelled")
		return
	}
	// Check the key on the endpoint the config would use for this provider.
	base := ""
	if cfg.ProviderName() == info.Name {
		base = cfg.BaseURL
	}
	check := key
	if check == "" {
		check = cfg.KeyFor(info) // env or key_file of the provider
	}
	client, err := info.Client(check, base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "login:", err)
		return
	}
	fmt.Fprint(os.Stderr, cDim+"checking…"+cReset)
	ctx, cancel := context.WithTimeout(context.Background(), modelsTimeout)
	models, verr := provider.ListModels(ctx, client)
	cancel()
	fmt.Fprint(os.Stderr, "\r\x1b[2K")
	var pe *provider.Error
	if errors.As(verr, &pe) && (pe.Status == 401 || pe.Status == 403) {
		fmt.Fprintf(os.Stderr, "login: %s rejected the key (%d); not saved\n", info.Name, pe.Status)
		return
	}
	if info.Custom() {
		if _, inCfg := cfg.Providers[info.Name]; !inCfg {
			if err := loopy.SaveProvider(info); err != nil {
				fmt.Fprintln(os.Stderr, "login:", err)
				return
			}
		}
	}
	if err := loopy.SaveKey(info.Name, key); err != nil {
		fmt.Fprintln(os.Stderr, "login:", err)
		return
	}
	what := "key saved for " + info.Name
	if key == "" && check != "" {
		what = info.Name + " saved (key from env / key_file)"
	} else if key == "" {
		what = info.Name + " saved (no key)"
	}
	if verr != nil {
		fmt.Fprintf(os.Stderr, "login: %s (could not check it: %v)\n", what, verr)
	} else {
		fmt.Fprintf(os.Stderr, "login: %s · %d models available\n", what, len(models))
	}
	if info.Env != "" && os.Getenv(info.Env) != "" {
		fmt.Fprintf(os.Stderr, "login: note: $%s is set and is used instead of the saved key\n", info.Env)
	}
	if cfg.APIKey != "" {
		fmt.Fprintln(os.Stderr, "login: note: api_key in runtime.json is used instead of the saved key")
	}
	c := *cfg
	if c.ProviderName() != info.Name {
		ans, err := ed.ask(fmt.Sprintf("switch from %s to %s? [Y/n] ", c.ProviderName(), info.Name))
		if err != nil || (ans != "" && !strings.HasPrefix(strings.ToLower(ans), "y")) {
			fmt.Fprintf(os.Stderr, "login: still on %s · /model %s/NAME to switch later\n", c.ProviderName(), info.Name)
			return
		}
		c.Provider = info.Name
		if info.Custom() {
			c.BaseURL = "" // the provider's own base_url applies
		}
		if len(models) > 0 && !slices.Contains(models, c.Model) {
			c.Model = models[0]
		}
		c = c.Resolve()
	}
	np, err := loopy.NewProvider(c)
	if err != nil {
		fmt.Fprintln(os.Stderr, "login:", err)
		return
	}
	switched := c.Provider != cfg.Provider || c.Model != cfg.Model
	*cfg, *p = c, np
	mc.reset(np)
	if switched {
		_ = s.SaveConfig(c)
		fmt.Fprintf(os.Stderr, "model: %s · %s\n", c.Model, c.ProviderName())
	}
}

// logoutCommand handles /logout [provider]: forget the saved key, and the
// provider itself when it is a custom one added by /login.
func logoutCommand(arg string, cfg *loopy.Config, p *provider.Provider, mc *modelCache) {
	name := arg
	if name == "" {
		name = cfg.ProviderName()
	}
	info, ok := cfg.LookupProvider(name)
	if !ok {
		fmt.Fprintf(os.Stderr, "logout: unknown provider %q\n", name)
		return
	}
	_, saved := loopy.SavedProviders()[info.Name]
	if loopy.SavedKey(info.Name) == "" && !saved {
		fmt.Fprintf(os.Stderr, "logout: no saved key for %s\n", info.Name)
		return
	}
	if err := loopy.SaveKey(info.Name, ""); err != nil {
		fmt.Fprintln(os.Stderr, "logout:", err)
		return
	}
	if saved {
		if err := loopy.RemoveProvider(info.Name); err != nil {
			fmt.Fprintln(os.Stderr, "logout:", err)
			return
		}
		fmt.Fprintf(os.Stderr, "logout: removed provider %s and its key\n", info.Name)
	} else {
		fmt.Fprintf(os.Stderr, "logout: removed the saved key for %s\n", info.Name)
	}
	if cfg.ProviderName() == info.Name {
		np, err := loopy.NewProvider(*cfg)
		if err != nil {
			np = missingKey{err}
		}
		*p = np
		mc.reset(np)
	}
}

// modelsCommand handles /models [filter]: the provider's models, current one marked.
func modelsCommand(arg string, cfg loopy.Config, mc *modelCache) {
	ms, err := mc.wait()
	if err != nil {
		fmt.Fprintln(os.Stderr, "models:", err)
		return
	}
	n := 0
	for _, m := range ms {
		if arg != "" && !strings.Contains(m, arg) {
			continue
		}
		n++
		if m == cfg.Model {
			fmt.Fprintf(os.Stderr, "%s* %s%s\n", cPurple+cBold, m, cReset)
		} else {
			fmt.Fprintf(os.Stderr, "  %s\n", m)
		}
	}
	fmt.Fprintf(os.Stderr, "%s%d models · %s · /model NAME to switch%s\n", cDim, n, cfg.ProviderName(), cReset)
}

// printModels is `loopy -models`: list the configured provider's models.
func printModels(cfg loopy.Config) int {
	p, err := loopy.NewProvider(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loopy:", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), modelsTimeout)
	defer cancel()
	ms, err := provider.ListModels(ctx, p)
	if err != nil {
		fmt.Fprintln(os.Stderr, "loopy:", err)
		return 1
	}
	for _, m := range ms {
		fmt.Println(m)
	}
	return 0
}
