package nobrain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Session is one run's directory (docs/runtime.md has the layout).
type Session struct {
	Dir  string
	lock *os.File
}

// Meta is .state/meta.json: counters that survive a resume.
type Meta struct {
	Turn          int     `json:"turn"`
	ToolCalls     int     `json:"tool_calls"`
	Cost          float64 `json:"cost"`
	CostKnown     bool    `json:"cost_known"`
	Input         int     `json:"input_tokens"`
	Cached        int     `json:"cached_tokens"`
	Output        int     `json:"output_tokens"`
	LastContext   int     `json:"last_context_tokens"`
	SHA           string  `json:"transcript_sha"`
	SavedLen      int     `json:"transcript_len"`
	Edits         int     `json:"transcript_edits"`
	Reverts       int     `json:"transcript_reverts"`
	Compactions   int     `json:"compactions"`
	EditedPending bool    `json:"edited_pending"`
	EditTail      int     `json:"edit_tail"`
	ElapsedSec    float64 `json:"elapsed_sec"`
	LastTPS       float64 `json:"last_tps"` // output tokens per second from last model call
	Status        string  `json:"status"`
}

func NewSessionID() string { return time.Now().Format("20060102-150405") }

// OpenSession creates dir if needed and takes its lock (one run per session).
func OpenSession(dir string) (*Session, error) {
	for _, d := range []string{"log/outputs", ".state"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return nil, err
		}
	}
	f, err := os.OpenFile(filepath.Join(dir, ".state", "lock"), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, fmt.Errorf("session %s is in use by another run", dir)
	}
	return &Session{Dir: dir, lock: f}, nil
}

func (s *Session) Close() { s.lock.Close() }

func (s *Session) p(rel string) string { return filepath.Join(s.Dir, rel) }

// writeAtomic: a reader (the model, running cat) never sees half a file.
// SaveConfig writes the session's config.json (without the API key); the web reads model and effort from it.
func (s *Session) SaveConfig(cfg Config) error {
	cfg.APIKey = "" // never stored in the session dir
	b, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(s.p("config.json"), b)
}

func writeAtomic(path string, b []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (s *Session) loadMeta() (m Meta, err error) {
	b, err := os.ReadFile(s.p(".state/meta.json"))
	if err == nil {
		err = json.Unmarshal(b, &m)
	}
	return
}

func (s *Session) saveMeta(m Meta) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	return writeAtomic(s.p(".state/meta.json"), b)
}

// Meta returns the session's counters (zero before the first turn).
func (s *Session) Meta() Meta { m, _ := s.loadMeta(); return m }

// Undo drops the last message the user typed and everything after it from
// transcript.json; it returns that message, or "" when there is none.
func (s *Session) Undo() (string, error) {
	b, err := os.ReadFile(s.p("transcript.json"))
	if err != nil {
		return "", nil
	}
	var items []Item
	if err := json.Unmarshal(b, &items); err != nil {
		return "", err
	}
	for i := len(items) - 1; i >= 0; i-- {
		if it := items[i]; it.Role == "user" && len(it.Parts) > 0 && it.Parts[0].Type == "text" && !strings.HasPrefix(it.Parts[0].Text, "[harness]") {
			if err := writeAtomic(s.p("transcript.json"), marshalItems(items[:i])); err != nil {
				return "", err
			}
			return it.Parts[0].Text, nil
		}
	}
	return "", nil
}

func sha(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

// LatestSession is the newest session under root whose workdir is workdir.
func LatestSession(root, workdir string) (string, error) {
	if dirs := Sessions(root, workdir); len(dirs) > 0 {
		return dirs[0], nil
	}
	return "", fmt.Errorf("no session to continue for %s", workdir)
}

// Sessions are the session dirs under root whose workdir is workdir and that
// ran at least one turn, newest first.
func Sessions(root, workdir string) []string {
	files, _ := filepath.Glob(filepath.Join(root, "*", "config.json"))
	type c struct {
		dir string
		t   time.Time
	}
	var cs []c
	for _, f := range files {
		b, _ := os.ReadFile(f)
		var cfg struct{ Workdir string }
		if json.Unmarshal(b, &cfg) != nil || cfg.Workdir != workdir {
			continue
		}
		dir := filepath.Dir(f)
		st, err := os.Stat(filepath.Join(dir, ".state", "meta.json"))
		if err != nil {
			continue
		}
		cs = append(cs, c{dir, st.ModTime()})
	}
	sort.Slice(cs, func(i, j int) bool { return cs[i].t.After(cs[j].t) })
	dirs := make([]string, len(cs))
	for i, x := range cs {
		dirs[i] = x.dir
	}
	return dirs
}
