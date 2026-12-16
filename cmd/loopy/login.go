package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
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

// pickProvider resolves the /login argument, or asks for one from a list.
func pickProvider(ed *lineEditor, arg string) (loopy.ProviderInfo, error) {
	if arg != "" {
		if info, ok := loopy.ProviderByName(arg); ok {
			return info, nil
		}
		return loopy.ProviderInfo{}, fmt.Errorf("unknown provider %q (anthropic | openai-chat)", arg)
	}
	for i, p := range loopy.Providers {
		saved := ""
		if loopy.SavedKey(p.Name) != "" {
			saved = cDim + "  · key saved" + cReset
		}
		fmt.Fprintf(os.Stderr, "  %s%d%s  %-12s %s%s%s%s\n", cPurple+cBold, i+1, cReset, p.Name, cDim, p.Desc, cReset, saved)
	}
	ans, err := ed.ask(fmt.Sprintf("provider [1-%d]: ", len(loopy.Providers)))
	if err != nil {
		return loopy.ProviderInfo{}, errCancelled
	}
	if n, err := strconv.Atoi(ans); err == nil && n >= 1 && n <= len(loopy.Providers) {
		return loopy.Providers[n-1], nil
	}
	if info, ok := loopy.ProviderByName(ans); ok {
		return info, nil
	}
	if ans == "" {
		return loopy.ProviderInfo{}, errCancelled
	}
	return loopy.ProviderInfo{}, fmt.Errorf("unknown provider %q", ans)
}

// loginCommand handles /login [provider]: pick a provider, read the key
// hidden, check it against the provider's model list and save it.
func loginCommand(ed *lineEditor, arg string, cfg *loopy.Config, p *provider.Provider, mc *modelCache) {
	if ed == nil {
		fmt.Fprintln(os.Stderr, "login: needs a terminal; set ANTHROPIC_API_KEY / OPENAI_API_KEY instead")
		return
	}
	info, err := pickProvider(ed, arg)
	if err != nil {
		if err != errCancelled {
			fmt.Fprintln(os.Stderr, "login:", err)
		}
		return
	}
	key, err := ed.readSecret(fmt.Sprintf("%s API key: ", info.Name))
	if err != nil || key == "" {
		fmt.Fprintln(os.Stderr, "login: cancelled")
		return
	}
	// Check the key on the endpoint the config would use for this provider.
	base := ""
	if cfg.ProviderName() == info.Name {
		base = cfg.BaseURL
	}
	client, err := loopy.ClientFor(info.Name, key, base)
	if err != nil {
		fmt.Fprintln(os.Stderr, "login:", err)
		return
	}
	fmt.Fprint(os.Stderr, cDim+"checking key…"+cReset)
	ctx, cancel := context.WithTimeout(context.Background(), modelsTimeout)
	models, verr := provider.ListModels(ctx, client)
	cancel()
	fmt.Fprint(os.Stderr, "\r\x1b[2K")
	var pe *provider.Error
	if errors.As(verr, &pe) && (pe.Status == 401 || pe.Status == 403) {
		fmt.Fprintf(os.Stderr, "login: %s rejected the key (%d); not saved\n", info.Name, pe.Status)
		return
	}
	if err := loopy.SaveKey(info.Name, key); err != nil {
		fmt.Fprintln(os.Stderr, "login:", err)
		return
	}
	if verr != nil {
		fmt.Fprintf(os.Stderr, "login: key saved for %s (could not check it: %v)\n", info.Name, verr)
	} else {
		fmt.Fprintf(os.Stderr, "login: key saved for %s · %d models available\n", info.Name, len(models))
	}
	if os.Getenv(info.Env) != "" {
		fmt.Fprintf(os.Stderr, "login: note: $%s is set and is used instead of the saved key\n", info.Env)
	}
	if cfg.ProviderName() != info.Name {
		fmt.Fprintf(os.Stderr, "login: current model %s uses %s; switch with /model\n", cfg.Model, cfg.ProviderName())
		return
	}
	if cfg.APIKey != "" {
		fmt.Fprintln(os.Stderr, "login: note: api_key in runtime.json is used instead of the saved key")
	}
	np, err := loopy.NewProvider(*cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, "login:", err)
		return
	}
	*p = np
	mc.reset(np)
}

// logoutCommand handles /logout [provider]: forget the saved key.
func logoutCommand(arg string, cfg *loopy.Config, p *provider.Provider, mc *modelCache) {
	name := arg
	if name == "" {
		name = cfg.ProviderName()
	}
	info, ok := loopy.ProviderByName(name)
	if !ok {
		fmt.Fprintf(os.Stderr, "logout: unknown provider %q\n", name)
		return
	}
	if loopy.SavedKey(info.Name) == "" {
		fmt.Fprintf(os.Stderr, "logout: no saved key for %s\n", info.Name)
		return
	}
	if err := loopy.SaveKey(info.Name, ""); err != nil {
		fmt.Fprintln(os.Stderr, "logout:", err)
		return
	}
	fmt.Fprintf(os.Stderr, "logout: removed the saved key for %s\n", info.Name)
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
