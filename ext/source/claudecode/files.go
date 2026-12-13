package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Shougo/goda-cmp.vim/cmp"
	"github.com/Shougo/goda.vim/sdk"
)

// FilesParams configures the source "claude_files". The zero value of each
// field is replaced by its default.
type FilesParams struct {
	// ConfigDir is the configuration directory of Claude Code (default
	// $CLAUDE_CONFIG_DIR, or ~/.claude). "~" is expanded.
	ConfigDir string
	// MemoryFiles are the names of the buffers where the source answers
	// without a session of a prompt (default CLAUDE.md and CLAUDE.local.md,
	// where @path imports a file).
	MemoryFiles []string
	// Timeout bounds the command of fileSuggestion (default 5 seconds, as
	// Claude Code waits).
	Timeout time.Duration
}

// FileData is the UserData of a candidate of "claude_files".
type FileData struct {
	// Full is the absolute path, empty when the file could not be stat'ed.
	Full string
	// Time is when the status of the file last changed (ctime): when it was
	// put where it is.
	Time time.Time
	Dir  bool
}

// FilesForceCompletionPattern is the source option (ForceCompletionPattern)
// that starts the completion of "claude_files" at an @ at the start of the
// line or after a space. An @ in an e-mail address is left alone.
const FilesForceCompletionPattern = `(?:^|\s)@\S*`

var mention = regexp.MustCompile(`(?:^|\s)@(\S*)$`)

// promptCacheTime is how long the session of a prompt is kept: it is looked
// for on every keystroke after an @. Only a session found is kept: Claude
// Code writes the file of a session a few seconds after it starts, and the
// editor may be opened with it.
const promptCacheTime = 2 * time.Second

type filesSource struct {
	p   FilesParams
	rel *source // the pid of the editor

	mu       sync.Mutex
	cachedAt time.Time
	prompt   *session
	named    bool
}

// NewFiles returns the source "claude_files", which completes the path after
// an @ with the candidates Claude Code shows for it: it runs the command of
// fileSuggestion in the settings of Claude Code the same way. It answers in
// an editor writing a prompt of Claude Code (see promptSession), and in the
// buffers named in MemoryFiles.
func NewFiles(p FilesParams) cmp.Source {
	if p.ConfigDir == "" {
		p.ConfigDir = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	if p.ConfigDir == "" {
		p.ConfigDir = "~/.claude"
	}
	p.ConfigDir = expand(p.ConfigDir)
	if p.MemoryFiles == nil {
		p.MemoryFiles = []string{"CLAUDE.md", "CLAUDE.local.md"}
	}
	if p.Timeout <= 0 {
		p.Timeout = 5 * time.Second
	}
	return &filesSource{p: p, rel: &source{}}
}

func (*filesSource) Name() string { return "claude_files" }

// query returns where the path after @ starts and the path typed so far.
func query(input string) (int, string, bool) {
	m := mention.FindStringSubmatchIndex(input)
	if m == nil {
		return 0, "", false
	}
	return m[2], input[m[2]:], true
}

// CompletePosition is right after the @, which the candidates do not
// replace.
func (s *filesSource) CompletePosition(ctx context.Context, h sdk.Host, c *cmp.Context) int {
	start, _, ok := query(c.Input)
	if !ok {
		return -1
	}
	if _, ok := s.target(ctx, h, c.Bufnr); !ok {
		return -1
	}
	return start
}

func (s *filesSource) Gather(ctx context.Context, h sdk.Host, c *cmp.Context) (cmp.Gathered, error) {
	// The command narrows and sorts the candidates by what is typed, so ask
	// again on every keystroke.
	g := cmp.Gathered{Start: len(c.Input), Incomplete: true}
	start, q, ok := query(c.Input)
	if !ok {
		return g, nil
	}
	cwd, ok := s.target(ctx, h, c.Bufnr)
	if !ok {
		return g, nil
	}
	g.Start = start
	command := fileSuggestionCommand(s.p.ConfigDir)
	if command == "" {
		return g, nil
	}
	if cwd == "" {
		v, _ := h.Call(ctx, "getcwd")
		cwd, _ = v.(string)
	}
	paths, err := runFileSuggestion(ctx, command, q, cwd, s.p.Timeout)
	if err != nil {
		// A command that fails shows nothing in Claude Code either.
		return g, nil
	}
	for _, p := range paths {
		g.Items = append(g.Items, fileItem(p, q, cwd))
	}
	return g, nil
}

// target tells whether the source answers in the buffer, and the directory
// of the session of the prompt ("" to use the one of the editor).
func (s *filesSource) target(ctx context.Context, h sdk.Host, bufnr int) (string, bool) {
	ss, named := s.promptSession(ctx, h)
	if ss != nil {
		// A session that has sent no message yet has no transcript: its
		// directory is the one in the file of the session.
		cwd := lastCwd(ss.transcript)
		if cwd == "" {
			cwd = ss.cwd
		}
		return cwd, true
	}
	if named {
		// The editor names the process of a session, but Claude Code has not
		// written the file of the session yet (it does a few seconds after
		// it starts): answer in the directory of the editor.
		return "", true
	}
	v, err := h.Call(ctx, "bufname", bufnr)
	if err != nil {
		return "", false
	}
	name, _ := v.(string)
	return "", name != "" && slices.Contains(s.p.MemoryFiles, filepath.Base(name))
}

// promptSession returns the session the editor writes a prompt for, or nil:
// the session of an ancestor of the editor (Neovim opened with Ctrl-G), the
// one in $CLAUDE_PID, or one in g:goda_cmp_claude_code_pids or a descendant
// of them (an editor in another pane). A session started in the terminal of
// Neovim (a descendant of the editor) is not counted: the @ of the other
// buffers of the editor is not written for Claude Code. When there are
// some, the most recently written comes first. named tells whether
// $CLAUDE_PID or g:goda_cmp_claude_code_pids names a process.
func (s *filesSource) promptSession(ctx context.Context, h sdk.Host) (ss *session, named bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.cachedAt) < promptCacheTime {
		return s.prompt, s.named
	}
	s.rel.pidOnce.Do(func() {
		if v, err := h.Call(ctx, "getpid"); err == nil {
			s.rel.pid = toInt(v)
		}
	})
	roots := map[int]bool{}
	if pid, err := strconv.Atoi(os.Getenv("CLAUDE_PID")); err == nil && pid > 0 {
		roots[pid] = true
	}
	if v, err := h.Eval(ctx, "get(g:, '"+PidsVar+"', [])"); err == nil {
		if l, ok := v.([]any); ok {
			for _, e := range l {
				if pid := toInt(e); pid > 0 {
					roots[pid] = true
				}
			}
		}
	}
	var editorAncestors map[int]bool
	if s.rel.pid > 0 {
		editorAncestors = ancestors(ctx, s.rel.pid)
	}
	var found []session
	for _, ss := range findSessions(s.p.ConfigDir) {
		ok := editorAncestors[ss.pid] || roots[ss.pid]
		for a := range ancestors(ctx, ss.pid) {
			if ok {
				break
			}
			ok = roots[a]
		}
		if ok {
			found = append(found, ss)
		}
	}
	sortSessions(found)
	if len(found) == 0 {
		return nil, len(roots) > 0
	}
	s.prompt, s.named, s.cachedAt = &found[0], len(roots) > 0, time.Now()
	return s.prompt, s.named
}

// lastCwdBytes is how far from the end a transcript is read for its last
// working directory.
const lastCwdBytes = 256 << 10

// lastCwd returns the working directory in the last line of the transcript
// that has one: where the session is now, after a cd or a worktree.
func lastCwd(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return ""
	}
	off := max(st.Size()-lastCwdBytes, 0)
	b := make([]byte, st.Size()-off)
	if _, err := f.ReadAt(b, off); err != nil && err != io.EOF {
		return ""
	}
	lines := bytes.Split(b, []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		if !bytes.Contains(lines[i], []byte(`"cwd"`)) {
			continue
		}
		var e struct {
			Cwd string `json:"cwd"`
		}
		if json.Unmarshal(lines[i], &e) == nil && e.Cwd != "" {
			return e.Cwd
		}
	}
	return ""
}

// fileSuggestionCommand returns the command of fileSuggestion in the user
// settings of Claude Code (settings.json in configDir), or "". The settings
// of a project are not read.
func fileSuggestionCommand(configDir string) string {
	b, err := os.ReadFile(filepath.Join(configDir, "settings.json"))
	if err != nil {
		return ""
	}
	var s struct {
		FileSuggestion struct {
			Type    string `json:"type"`
			Command string `json:"command"`
		} `json:"fileSuggestion"`
	}
	if json.Unmarshal(b, &s) != nil || s.FileSuggestion.Type != "command" {
		return ""
	}
	return s.FileSuggestion.Command
}

// runFileSuggestion runs the command as Claude Code does: the query as JSON
// on the standard input, a path per line on the standard output.
func runFileSuggestion(ctx context.Context, command, q, cwd string, timeout time.Duration) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	in, err := json.Marshal(map[string]string{"query": q, "cwd": cwd})
	if err != nil {
		return nil, err
	}
	c := exec.CommandContext(ctx, "/bin/sh", "-c", command)
	c.Dir = cwd
	c.Stdin = bytes.NewReader(in)
	out, err := c.Output()
	if err != nil {
		return nil, err
	}
	var paths []string
	for l := range strings.SplitSeq(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			paths = append(paths, l)
		}
	}
	return paths, nil
}

// fileItem is a candidate.
//
// The prompt goes to Claude Code as it is, so a path with a space is put as
// @"…", which Claude Code reads as one path. The menu shows it without the
// quotes (Abbr).
//
// The command has already narrowed and sorted the candidates, so FilterText
// is what is typed: every candidate gets the same score from a matcher or a
// post filter that sorts the candidates of all the sources (sorterglobal of
// goda-cmp-ext-fuzzy.vim), and a stable sort keeps the order.
func fileItem(p, q, cwd string) cmp.Item {
	word := p
	if strings.ContainsAny(p, " \t") {
		word = `"` + p + `"`
	}
	it := cmp.Item{Word: word, Abbr: p, Kind: "File", FilterText: q, Dup: 1}
	full := strings.TrimSuffix(p, "/")
	switch {
	case full == "~" || strings.HasPrefix(full, "~/"):
		full = expand(full)
	case !filepath.IsAbs(full):
		full = filepath.Join(cwd, full)
	}
	d := FileData{}
	if st, err := os.Stat(full); err == nil {
		d = FileData{Full: full, Time: ctime(st), Dir: st.IsDir()}
		if d.Dir {
			it.Kind = "Folder"
		}
	}
	it.UserData = d
	return it
}

var (
	_ cmp.Source             = (*filesSource)(nil)
	_ cmp.CompletePositioner = (*filesSource)(nil)
)
