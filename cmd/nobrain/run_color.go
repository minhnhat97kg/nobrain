package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/glamour"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
)

// Colours of the interactive loop; plain output when the stream is not a terminal.
const (
	cReset  = "\x1b[0m"
	cDim    = "\x1b[2m"
	cBold   = "\x1b[1m"
	cGreen  = "\x1b[32m"
	cYellow = "\x1b[33m"
	cRed    = "\x1b[31m"
	cPurple = "\x1b[35m"
)

func isTTY(w io.Writer) bool {
	f, ok := w.(*os.File)
	return ok && term.IsTerminal(f.Fd())
}

func termWidth(w io.Writer) int {
	if f, ok := w.(*os.File); ok {
		if c, _, err := term.GetSize(f.Fd()); err == nil && c > 0 {
			return c
		}
	}
	return 100
}

var turnLine = regexp.MustCompile(`^\[turn (\d+)\] (\w+): (.*)$`)

// colorLog restyles the loop's activity lines: a coloured dot per tool call
// with its command highlighted, the harness footer dimmed, notes in yellow.
type colorLog struct {
	mu     sync.Mutex
	w      io.Writer
	buf    []byte
	stream *streamer
}

func (c *colorLog) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.buf = append(c.buf, p...)
	for {
		i := bytes.IndexByte(c.buf, '\n')
		if i < 0 {
			break
		}
		if c.stream != nil {
			c.stream.endLine()
		}
		if line := styleLine(string(c.buf[:i])); line != "" {
			io.WriteString(c.w, line+"\n")
		}
		c.buf = c.buf[i+1:]
	}
	return len(p), nil
}

func styleLine(l string) string {
	if m := turnLine.FindStringSubmatch(l); m != nil {
		return cGreen + "● " + cReset + cBold + m[2] + cReset + " " + m[3]
	}
	if strings.HasPrefix(l, "[harness] turn ") {
		return "" // turn metadata is shown once at the end of the reply
	}
	if strings.HasPrefix(l, "[harness]") {
		return cYellow + l + cReset
	}
	if strings.HasPrefix(l, "nobrain:") {
		return cRed + l + cReset
	}
	return l
}

var (
	glamMu    sync.Mutex
	glamWidth int
	glam      *glamour.TermRenderer
)

// renderReply renders the model's markdown reply: headers, bold, lists,
// inline code and highlighted code blocks. The raw text on any failure.
func renderReply(md string, width int) string {
	glamMu.Lock()
	defer glamMu.Unlock()
	if glam == nil || glamWidth != width {
		r, err := glamour.NewTermRenderer(glamour.WithStandardStyle("dark"), glamour.WithWordWrap(width-2), glamour.WithEmoji())
		if err != nil {
			return md
		}
		glam, glamWidth = r, width
	}
	out, err := glam.Render(md)
	if err != nil {
		return md
	}
	return strings.Trim(out, "\n")
}

// streamer prints the reply as it streams, then swaps it for the rendered
// markdown when it is the final reply and still fits on the screen.
type streamer struct {
	mu          sync.Mutex
	w           io.Writer // answer stream (stdout)
	ew          io.Writer // reasoning/status stream (stderr)
	text        strings.Builder
	thinkActive bool
	statusShown bool
	stop        chan struct{}
	workdir     string
	shownImages map[string]bool
	showThink   bool
}

func newStreamer(workdir string, shown map[string]bool) *streamer {
	return &streamer{w: os.Stdout, ew: os.Stderr, workdir: workdir, shownImages: shown, showThink: true}
}

func (s *streamer) setThink(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.showThink = on
	if !on {
		s.endThink()
	}
}

// startThinking shows a dim "thinking" placeholder if the first token takes a while.
func (s *streamer) startThinking() {
	stop := make(chan struct{})
	s.mu.Lock()
	s.stop = stop
	s.statusShown, s.thinkActive = false, false
	s.mu.Unlock()
	go func() {
		select {
		case <-time.After(300 * time.Millisecond):
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.stop != stop || s.text.Len() > 0 || s.thinkActive || !s.showThink {
				return
			}
			io.WriteString(s.ew, cDim+"✻ thinking…"+cReset)
			s.statusShown = true
		case <-stop:
		}
	}()
}

func (s *streamer) clearStatus() {
	if s.statusShown {
		io.WriteString(s.ew, "\r\x1b[2K")
		s.statusShown = false
	}
}

func (s *streamer) stopThinking() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stop != nil {
		close(s.stop)
		s.stop = nil
	}
	s.clearStatus()
}

// think streams the model's reasoning in dim text on stderr.
func (s *streamer) think(t string) {
	if t == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.showThink {
		return
	}
	s.clearStatus()
	if !s.thinkActive {
		io.WriteString(s.ew, cDim+"✻ ")
		s.thinkActive = true
	}
	io.WriteString(s.ew, cDim+t+cReset)
}

func (s *streamer) endThink() {
	if s.thinkActive {
		io.WriteString(s.ew, cReset+"\n")
		s.thinkActive = false
	}
}

func (s *streamer) write(t string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearStatus()
	s.endThink()
	s.text.WriteString(t)
	io.WriteString(s.w, t)
}

// endLine closes a streamed piece before an activity line (a tool call follows the text).
func (s *streamer) endLine() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearStatus()
	s.endThink()
	if t := s.text.String(); t != "" && !strings.HasSuffix(t, "\n") {
		io.WriteString(s.w, "\n")
	}
	s.text.Reset()
}

// final prints the finished reply: rendered over the streamed copy when it can be erased.
func (s *streamer) final(reply string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearStatus()
	s.endThink()
	streamed := s.text.String()
	s.text.Reset()
	cols, rows := termWidth(s.w), termHeight(s.w)
	if streamed != "" {
		n := screenRows(streamed, cols)
		if strings.TrimSpace(streamed) != strings.TrimSpace(reply) || n >= rows {
			// ponytail: a reply taller than the screen stays raw; its top is in scrollback and cannot be redrawn.
			if !strings.HasSuffix(streamed, "\n") {
				io.WriteString(s.w, "\n")
			}
			if block := renderChatImages(localImages(reply, s.workdir), s.shownImages, cols, rows); block != "" {
				io.WriteString(s.w, block+"\n")
			}
			return
		}
		up := n - 1 // back to the reply's first row (CSI 0A would still move one row)
		if strings.HasSuffix(streamed, "\n") {
			up = n
		}
		if up > 0 {
			fmt.Fprintf(s.w, "\x1b[%dA", up)
		}
		io.WriteString(s.w, "\r\x1b[J") // clear from there down
	}
	out := renderReply(reply, cols)
	out += renderChatImages(localImages(reply, s.workdir), s.shownImages, cols-2, rows)
	io.WriteString(s.w, out+"\n")
}

// screenRows is how many terminal rows text takes at cols columns.
func screenRows(text string, cols int) int {
	n := 0
	for _, l := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		n += max(1, (ansi.StringWidth(l)+cols-1)/cols)
	}
	return n
}

func termHeight(w io.Writer) int {
	if f, ok := w.(*os.File); ok {
		if _, r, err := term.GetSize(f.Fd()); err == nil && r > 0 {
			return r
		}
	}
	return 24
}
