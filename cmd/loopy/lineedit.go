package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"

	"github.com/minhnhat97kg/loopy"
)

// A small raw-mode line editor for the interactive loop: history, cursor
// movement, bracketed paste and slash-command/model completion.

type keyKind int

const (
	keyRune keyKind = iota
	keyEnter
	keyBackspace
	keyDelete
	keyUp
	keyDown
	keyLeft
	keyRight
	keyHome
	keyEnd
	keyTab
	keyShiftTab
	keyCtrlC
	keyCtrlD
	keyCtrlU
	keyCtrlK
	keyCtrlW
	keyPaste
	keyEsc
	keyEOF
)

type key struct {
	kind keyKind
	r    rune
	text string
}

type candidate struct {
	insert string
	label  string
	desc   string
}

type commandInfo struct {
	name string
	desc string
	arg  bool // completes with a trailing space
}

var slashCommands = []commandInfo{
	{"/help", "show commands", false},
	{"/model", "show or switch model", true},
	{"/models", "list the provider's models", false},
	{"/login", "save an API key", true},
	{"/logout", "remove a saved API key", true},
	{"/effort", "set reasoning effort", true},
	{"/think", "show or hide reasoning", true},
	{"/new", "start a new session", false},
	{"/clear", "start a new session", false},
	{"/compact", "summarise old context", false},
	{"/context", "context, turns and cost", false},
	{"/quit", "leave", false},
	{"/exit", "leave", false},
}

type lineEditor struct {
	in        *bufio.Reader
	out       io.Writer
	workdir   string
	models    func() []string
	buf       []rune
	cur       int
	history   []string
	histIdx   int
	draft     string
	cands     []candidate
	sel       int
	popup     bool
	drawnRows int
	drawnCur  int
}

func newLineEditor(in *bufio.Reader, out io.Writer, workdir string, models func() []string) *lineEditor {
	return &lineEditor{in: in, out: out, workdir: workdir, models: models}
}

// readLine edits one line in raw mode. EOF is returned only on Ctrl-D or when
// the input stream ends with an empty line.
func (e *lineEditor) readLine(prompt string) (string, error) {
	f := os.Stdin
	old, err := term.MakeRaw(f.Fd())
	if err != nil {
		return "", err
	}
	restored := false
	restore := func() {
		if !restored {
			term.Restore(f.Fd(), old)
			restored = true
		}
	}
	defer restore()

	e.buf, e.cur, e.sel, e.drawnRows, e.drawnCur = nil, 0, 0, 0, 0
	e.histIdx = len(e.history)
	e.refresh()
	e.draw(prompt)

	for {
		k, err := e.readKey()
		if err != nil {
			e.erase()
			restore()
			return "", err
		}
		switch k.kind {
		case keyEOF:
			if len(e.buf) == 0 {
				e.erase()
				restore()
				return "", io.EOF
			}
			e.deleteForward()
		case keyCtrlC:
			e.buf, e.cur = nil, 0
			e.refresh()
		case keyCtrlD:
			if len(e.buf) == 0 {
				e.erase()
				restore()
				return "", io.EOF
			}
			e.deleteForward()
		case keyEnter:
			msg := string(e.buf)
			if strings.TrimSpace(msg) != "" {
				if len(e.history) == 0 || e.history[len(e.history)-1] != msg {
					e.history = append(e.history, msg)
				}
			}
			e.erase()
			restore()
			if msg != "" {
				fmt.Fprint(e.out, prompt+msg+"\n")
			}
			return msg, nil
		case keyPaste:
			e.insertString(k.text)
		case keyRune:
			e.insertRune(k.r)
		case keyBackspace:
			e.backspace()
		case keyDelete:
			e.deleteForward()
		case keyLeft:
			if e.cur > 0 {
				e.cur--
			}
		case keyRight:
			if e.cur < len(e.buf) {
				e.cur++
			}
		case keyHome:
			e.cur = 0
		case keyEnd:
			e.cur = len(e.buf)
		case keyCtrlU:
			e.buf = append([]rune{}, e.buf[e.cur:]...)
			e.cur = 0
			e.refresh()
		case keyCtrlK:
			e.buf = e.buf[:e.cur]
			e.refresh()
		case keyCtrlW:
			e.deleteWord()
		case keyTab:
			if e.popup && len(e.cands) > 0 {
				e.accept(e.cands[e.sel])
			}
		case keyShiftTab:
			if e.popup && len(e.cands) > 1 {
				e.sel = (e.sel - 1 + len(e.cands)) % len(e.cands)
			}
		case keyUp:
			if e.popup && len(e.cands) > 0 {
				e.sel = (e.sel - 1 + len(e.cands)) % len(e.cands)
			} else {
				e.historyUp()
			}
		case keyDown:
			if e.popup && len(e.cands) > 0 {
				e.sel = (e.sel + 1) % len(e.cands)
			} else {
				e.historyDown()
			}
		case keyEsc:
			// ignore a lone escape
		}
		e.draw(prompt)
	}
}

func (e *lineEditor) accept(c candidate) {
	e.buf = []rune(c.insert)
	e.cur = len(e.buf)
	e.sel = 0
	e.refresh()
}

func (e *lineEditor) insertRune(r rune) {
	if r < 0 || r == utf8.RuneError {
		return
	}
	if r == '\r' {
		return
	}
	e.buf = append(e.buf, 0)
	copy(e.buf[e.cur+1:], e.buf[e.cur:])
	e.buf[e.cur] = r
	e.cur++
	e.refresh()
}

func (e *lineEditor) insertString(s string) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	rs := []rune(s)
	n := len(rs)
	if n == 0 {
		return
	}
	out := make([]rune, len(e.buf)+n)
	copy(out, e.buf[:e.cur])
	copy(out[e.cur:], rs)
	copy(out[e.cur+n:], e.buf[e.cur:])
	e.buf = out
	e.cur += n
	e.refresh()
}

func (e *lineEditor) backspace() {
	if e.cur == 0 {
		return
	}
	e.buf = append(e.buf[:e.cur-1], e.buf[e.cur:]...)
	e.cur--
	e.refresh()
}

func (e *lineEditor) deleteForward() {
	if e.cur >= len(e.buf) {
		return
	}
	e.buf = append(e.buf[:e.cur], e.buf[e.cur+1:]...)
	e.refresh()
}

func (e *lineEditor) deleteWord() {
	if e.cur == 0 {
		return
	}
	i := e.cur
	for i > 0 && unicode.IsSpace(e.buf[i-1]) {
		i--
	}
	for i > 0 && !unicode.IsSpace(e.buf[i-1]) {
		i--
	}
	e.buf = append(e.buf[:i], e.buf[e.cur:]...)
	e.cur = i
	e.refresh()
}

func (e *lineEditor) historyUp() {
	if len(e.history) == 0 || e.histIdx == 0 {
		return
	}
	if e.histIdx == len(e.history) {
		e.draft = string(e.buf)
	}
	e.histIdx--
	e.buf = []rune(e.history[e.histIdx])
	e.cur = len(e.buf)
	e.refresh()
}

func (e *lineEditor) historyDown() {
	if e.histIdx >= len(e.history) {
		return
	}
	e.histIdx++
	if e.histIdx == len(e.history) {
		e.buf = []rune(e.draft)
	} else {
		e.buf = []rune(e.history[e.histIdx])
	}
	e.cur = len(e.buf)
	e.refresh()
}

// refresh recomputes the completion popup for the current input.
func (e *lineEditor) refresh() {
	prev := e.cands
	e.cands = e.complete(string(e.buf))
	e.popup = len(e.cands) > 0
	if len(prev) != len(e.cands) || e.sel >= len(e.cands) {
		e.sel = 0
	}
}

// atToken returns the rune range and query of an @file token around the cursor.
func (e *lineEditor) atToken() (start, end int, query string, ok bool) {
	if e.cur > len(e.buf) {
		return 0, 0, "", false
	}
	i := e.cur - 1
	for i >= 0 && !unicode.IsSpace(e.buf[i]) {
		i--
	}
	start = i + 1
	end = start
	for end < len(e.buf) && !unicode.IsSpace(e.buf[end]) {
		end++
	}
	if start >= len(e.buf) || e.buf[start] != '@' || end <= start+0 {
		return 0, 0, "", false
	}
	return start, end, string(e.buf[start+1 : end]), true
}

func (e *lineEditor) replaceRange(start, end int, text string) string {
	out := make([]rune, 0, len(e.buf)-(end-start)+len([]rune(text)))
	out = append(out, e.buf[:start]...)
	out = append(out, []rune(text)...)
	out = append(out, e.buf[end:]...)
	return string(out)
}

func (e *lineEditor) completeFile(start, end int, query string) []candidate {
	dir, base := "", query
	if i := strings.LastIndex(query, "/"); i >= 0 {
		dir, base = query[:i+1], query[i+1:]
	}
	root := e.workdir
	if root == "" {
		root = "."
	}
	search := filepath.Join(root, dir)
	if filepath.IsAbs(dir) {
		search = dir
	}
	entries, err := os.ReadDir(search)
	if err != nil {
		return nil
	}
	var dirs, files []candidate
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasPrefix(name, base) {
			continue
		}
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(base, ".") {
			continue
		}
		rel := dir + name
		if ent.IsDir() {
			rel += "/"
			dirs = append(dirs, candidate{
				insert: e.replaceRange(start, end, "@"+rel),
				label:  rel,
				desc:   "dir",
			})
		} else {
			files = append(files, candidate{
				insert: e.replaceRange(start, end, "@"+rel),
				label:  rel,
				desc:   "file",
			})
		}
	}
	sort.SliceStable(dirs, func(i, j int) bool { return dirs[i].label < dirs[j].label })
	sort.SliceStable(files, func(i, j int) bool { return files[i].label < files[j].label })
	out := append(dirs, files...)
	if len(out) > 50 {
		out = out[:50]
	}
	return out
}

func (e *lineEditor) complete(line string) []candidate {
	if start, end, query, ok := e.atToken(); ok {
		return e.completeFile(start, end, query)
	}
	if !strings.HasPrefix(line, "/") {
		return nil
	}
	if !strings.Contains(line, " ") {
		var out []candidate
		for _, c := range slashCommands {
			if !strings.HasPrefix(c.name, line) {
				continue
			}
			if c.name == line {
				continue // already typed exactly
			}
			ins := c.name
			if c.arg {
				ins += " "
			}
			out = append(out, candidate{insert: ins, label: c.name, desc: c.desc})
		}
		return out
	}
	cmd, arg, _ := strings.Cut(line, " ")
	prefix := strings.TrimLeft(arg, " ")
	var out []candidate
	switch cmd {
	case "/model":
		seen := map[string]bool{}
		for _, m := range e.models() {
			if m == "" || !strings.HasPrefix(m, prefix) || seen[m] {
				continue
			}
			seen[m] = true
			out = append(out, candidate{insert: "/model " + m, label: m, desc: "model"})
		}
		sort.SliceStable(out, func(i, j int) bool { return out[i].label < out[j].label })
	case "/login", "/logout":
		for _, p := range (loopy.Config{}).AllProviders() {
			if strings.HasPrefix(p.Name, prefix) {
				out = append(out, candidate{insert: cmd + " " + p.Name, label: p.Name, desc: p.Desc})
			}
		}
	case "/effort":
		for _, level := range []string{"none", "low", "medium", "high"} {
			if strings.HasPrefix(level, prefix) {
				out = append(out, candidate{insert: "/effort " + level, label: level, desc: "reasoning effort"})
			}
		}
	case "/think":
		for _, level := range []string{"on", "off"} {
			if strings.HasPrefix(level, prefix) {
				out = append(out, candidate{insert: "/think " + level, label: level, desc: "thinking display"})
			}
		}
	}
	return out
}

func (e *lineEditor) erase() {
	if e.drawnRows == 0 {
		return
	}
	var b strings.Builder
	b.WriteString("\r")
	if e.drawnCur > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", e.drawnCur)
	}
	b.WriteString("\x1b[J")
	io.WriteString(e.out, b.String())
	e.drawnRows, e.drawnCur = 0, 0
}

func (e *lineEditor) draw(prompt string) {
	e.erase()
	cols := termWidth(e.out) - 1 // leave the last cell empty so rows never auto-wrap
	if cols < 4 {
		cols = 4
	}
	lines, curCol := e.render(prompt, cols)
	var b strings.Builder
	b.WriteString(lines[0])
	for _, l := range lines[1:] {
		// Raw mode disables ONLCR, so move to column 0 explicitly.
		b.WriteString("\r\n")
		b.WriteString(l)
	}
	// Move back up to the input line and place the cursor.
	if last := len(lines) - 1; last > 0 {
		fmt.Fprintf(&b, "\x1b[%dA", last)
	}
	b.WriteString("\r")
	if curCol > 0 {
		fmt.Fprintf(&b, "\x1b[%dC", curCol)
	}
	io.WriteString(e.out, b.String())
	e.drawnRows = len(lines)
	e.drawnCur = 0
}

// render returns the input line, optional completion rows, and the cursor
// column on the input line. Every row is truncated so nothing wraps.
func (e *lineEditor) render(prompt string, cols int) ([]string, int) {
	pw := ansi.StringWidth(prompt)
	avail := cols - pw
	if avail < 1 {
		avail = 1
	}

	// Cell width of each display rune (newlines are shown as spaces).
	widths := make([]int, len(e.buf))
	disp := make([]rune, len(e.buf))
	for i, r := range e.buf {
		if r == '\n' || r == '\t' {
			r = ' '
		}
		disp[i] = r
		w := ansi.StringWidth(string(r))
		if w < 0 {
			w = 0
		}
		widths[i] = w
	}

	start, end := 0, len(disp)
	total := 0
	for _, w := range widths {
		total += w
	}
	if total > avail {
		// Keep the cursor visible, preferring the text before it.
		start = e.cur
		used := 0
		for start > 0 {
			w := widths[start-1]
			if used+w > avail-1 {
				break
			}
			used += w
			start--
		}
		end = e.cur
		for end < len(disp) {
			w := widths[end]
			if used+w > avail {
				break
			}
			used += w
			end++
		}
	}
	curOff := 0
	for i := start; i < e.cur; i++ {
		curOff += widths[i]
	}
	visible := string(disp[start:end])
	line0 := prompt + visible

	lines := []string{line0}
	if e.popup {
		// Keep the input row plus the popup inside the terminal so scrolling
		// never pushes the prompt off-screen.
		maxRows := termHeight(e.out) - 1
		if maxRows < 1 {
			maxRows = 1
		}
		if maxRows > 8 {
			maxRows = 8
		}
		from := 0
		if e.sel >= maxRows {
			from = e.sel - maxRows + 1
		}
		to := len(e.cands)
		if to > from+maxRows {
			to = from + maxRows
		}
		for i := from; i < to; i++ {
			c := e.cands[i]
			mark := "  "
			label := c.label
			desc := c.desc
			if i == e.sel {
				mark = cPurple + "▸ " + cReset
				label = cBold + c.label + cReset
			} else {
				label = cDim + c.label + cReset
			}
			row := mark + label
			if desc != "" {
				row += "  " + cDim + desc + cReset
			}
			lines = append(lines, ansi.Truncate(row, cols, ""))
		}
	}
	return lines, pw + curOff
}

func (e *lineEditor) readKey() (key, error) {
	r, _, err := e.in.ReadRune()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return key{kind: keyEOF}, nil
		}
		return key{}, err
	}
	switch r {
	case 0x1b:
		return e.readEscape()
	case '\r', '\n':
		return key{kind: keyEnter}, nil
	case 0x7f, 0x08:
		return key{kind: keyBackspace}, nil
	case '\t':
		return key{kind: keyTab}, nil
	case 0x03:
		return key{kind: keyCtrlC}, nil
	case 0x04:
		return key{kind: keyCtrlD}, nil
	case 0x01:
		return key{kind: keyHome}, nil
	case 0x02:
		return key{kind: keyLeft}, nil
	case 0x05:
		return key{kind: keyEnd}, nil
	case 0x06:
		return key{kind: keyRight}, nil
	case 0x0b:
		return key{kind: keyCtrlK}, nil
	case 0x15:
		return key{kind: keyCtrlU}, nil
	case 0x17:
		return key{kind: keyCtrlW}, nil
	case 0x10:
		return key{kind: keyUp}, nil
	case 0x0e:
		return key{kind: keyDown}, nil
	}
	if r < 0x20 {
		return key{kind: keyRune, r: -1}, nil // ignore other control chars
	}
	return key{kind: keyRune, r: r}, nil
}

func (e *lineEditor) readEscape() (key, error) {
	r, _, err := e.in.ReadRune()
	if err != nil {
		return key{kind: keyEsc}, nil
	}
	if r != '[' && r != 'O' {
		return key{kind: keyEsc}, nil
	}
	seq := ""
	for len(seq) < 32 {
		c, _, err := e.in.ReadRune()
		if err != nil {
			return key{kind: keyEsc}, nil
		}
		seq += string(c)
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '~' {
			break
		}
	}
	if seq == "200~" {
		var b strings.Builder
		for {
			c, _, err := e.in.ReadRune()
			if err != nil {
				break
			}
			if c == 0x1b {
				// expect [201~
				tail := ""
				for len(tail) < 4 {
					nc, _, err := e.in.ReadRune()
					if err != nil {
						break
					}
					tail += string(nc)
				}
				if tail == "[201~" {
					break
				}
				b.WriteRune(c)
				b.WriteString(tail)
				continue
			}
			b.WriteRune(c)
		}
		return key{kind: keyPaste, text: b.String()}, nil
	}
	switch seq {
	case "A":
		return key{kind: keyUp}, nil
	case "B":
		return key{kind: keyDown}, nil
	case "C":
		return key{kind: keyRight}, nil
	case "D":
		return key{kind: keyLeft}, nil
	case "H", "1~", "7~":
		return key{kind: keyHome}, nil
	case "F", "4~", "8~":
		return key{kind: keyEnd}, nil
	case "3~":
		return key{kind: keyDelete}, nil
	case "Z":
		return key{kind: keyShiftTab}, nil
	}
	return key{kind: keyEsc}, nil
}
