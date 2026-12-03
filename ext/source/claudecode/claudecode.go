// Package claudecode is a source "claude_code" for goda-cmp.vim that
// completes the words of the Claude Code conversations running on the
// machine: the messages, the inputs of the tools and their results.
//
// Claude Code draws on the alternate screen of the terminal, so what has
// scrolled off is not in the scrollback, and a source reading the panes of
// the terminal sees the visible part only. This source reads the
// transcripts instead. It uses no feature of a terminal, so it works in any
// terminal and in the terminal of Neovim itself.
//
// A running session of Claude Code writes sessions/<pid>.json under its
// configuration directory ($CLAUDE_CONFIG_DIR, or ~/.claude), with the id of
// the session and its working directory. The transcript is
// projects/<project>/<session id>.jsonl, where <project> is the working
// directory with every character but ASCII letters and digits replaced by -.
// Neither is a documented interface of Claude Code: when they cannot be
// read, the source answers nothing.
//
// A word is a run of ASCII letters, digits, _ and -, starting with a letter
// or a digit, as in goda-cmp-ext-ripgrep.vim. The conversations are often in
// a language that puts no space between words, and a word boundary of
// Unicode would take a whole sentence as one word: the candidate from
// 「Neovimの設定」 is Neovim. A trailing - is not a part of a word.
//
// The sessions related to the editor come first: an ancestor of the process
// of the editor (Neovim opened as the external editor of the prompt) and a
// descendant of it (Claude Code started in the terminal of Neovim). An editor
// in another pane can name the processes of its sessions in the Vim variable
// g:goda_cmp_claude_code_pids (a list of pids): they and their descendants
// are related too. So is the session in $CLAUDE_PID, which Claude Code sets
// for the processes it starts: an editor of the prompt opened in another pane
// with the environment of Claude Code (kitty's launch --copy-env) is neither
// an ancestor nor a descendant of it. The others follow, the most recently
// written first.
//
// The parent of a process is read from the kernel (sysctl on macOS, /proc on
// Linux), or from `ps -o ppid= -p <pid>` on the other systems of Unix. On
// Windows, no session is related.
package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Shougo/goda-cmp.vim/cmp"
	"github.com/Shougo/goda.vim/sdk"
)

// Params configures the source. The zero value of each field is replaced by
// its default.
type Params struct {
	// ConfigDir is the configuration directory of Claude Code (default
	// $CLAUDE_CONFIG_DIR, or ~/.claude). "~" is expanded.
	ConfigDir string
	// TextBytes is how much text is kept from each transcript, in bytes
	// (default 256 KiB): the transcript is read from the end until this much
	// of the text is found. Lines that carry no text (images, requests to
	// the API, attachments) are not counted. What is appended later is read
	// and added, and the oldest text is dropped beyond this.
	TextBytes int
	// ScanBytes is how far from the end a transcript is read to find
	// TextBytes of the text, in bytes (default 32 MiB), counted by reads of
	// 1 MiB. It bounds the first read of a transcript full of images.
	ScanBytes int64
	// RelatedOnly offers the words of the sessions related to the editor
	// only (an ancestor or a descendant of its process).
	RelatedOnly bool
	// ContextLines is the number of lines shown above and below the word in
	// the preview (default 2).
	ContextLines int
	// RelatedScoreOffset is added to the score of the words of the sessions
	// related to the editor by a post filter that sorts the candidates of all
	// the sources together, such as sorterglobal of goda-cmp-ext-fuzzy.vim
	// (Data has ScoreOffset). Default 0: the order within this source is lost
	// once the candidates are sorted by how well they match.
	RelatedScoreOffset int
}

// Data is the UserData of a candidate: where the word was found.
type Data struct {
	// Session is the name of the session (its title), or its id.
	Session string
	// Cwd is the working directory of the session.
	Cwd string
	// Transcript is the path of the transcript.
	Transcript string
	// Line is the index of the line of the text where the word was found,
	// in the text the source took from the transcript.
	Line int
	// Related is true when the session is related to the editor.
	Related bool

	offset int
	// src is the text the line belongs to: the text of the transcript read
	// later may have lost its oldest lines.
	src *transcript
}

// ScoreOffset is Params.RelatedScoreOffset for the words of a related
// session, and 0 for the others. sorterglobal of goda-cmp-ext-fuzzy.vim adds
// it to the score.
func (d Data) ScoreOffset() int { return d.offset }

type source struct {
	p     Params
	cache *transcriptCache

	pidOnce sync.Once
	pid     int
}

// New returns the source "claude_code".
func New(p Params) cmp.Source {
	if p.ConfigDir == "" {
		p.ConfigDir = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	if p.ConfigDir == "" {
		p.ConfigDir = "~/.claude"
	}
	p.ConfigDir = expand(p.ConfigDir)
	if p.TextBytes <= 0 {
		p.TextBytes = 256 * 1024
	}
	if p.ScanBytes <= 0 {
		p.ScanBytes = 32 << 20
	}
	if p.ContextLines <= 0 {
		p.ContextLines = 2
	}
	return &source{p: p, cache: newTranscriptCache()}
}

func (*source) Name() string { return "claude_code" }

var (
	wordBefore = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9_-]*$`)
	wordRe     = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9_-]*`)
)

// prefixStart returns the byte offset in input where the word before the
// cursor starts, or len(input) when there is none.
func prefixStart(input string) int {
	if loc := wordBefore.FindStringIndex(input); loc != nil {
		return loc[0]
	}
	return len(input)
}

// CompletePosition is where the ASCII word before the cursor starts.
func (*source) CompletePosition(_ context.Context, _ sdk.Host, c *cmp.Context) int {
	if start := prefixStart(c.Input); start < len(c.Input) {
		return start
	}
	return -1
}

// splitWords returns the ASCII words of a line, without a trailing -, and
// longer than one byte.
func splitWords(line string) []string {
	var ws []string
	for _, w := range wordRe.FindAllString(line, -1) {
		if w = strings.TrimRight(w, "-"); len(w) > 1 {
			ws = append(ws, w)
		}
	}
	return ws
}

func expand(p string) string {
	if home, _ := os.UserHomeDir(); home != "" && (p == "~" || strings.HasPrefix(p, "~/")) {
		p = filepath.Join(home, p[1:])
	}
	return filepath.Clean(p)
}

// GatherStream emits the result of Gather once. As a StreamSource, the
// source is not dropped from the completion when the first read of large
// transcripts takes longer than hideTimeout.
func (s *source) GatherStream(ctx context.Context, h sdk.Host, c *cmp.Context, emit func(cmp.Gathered) error) error {
	g, err := s.Gather(ctx, h, c)
	if err != nil {
		return err
	}
	return emit(g)
}

func (s *source) Gather(ctx context.Context, h sdk.Host, c *cmp.Context) (cmp.Gathered, error) {
	g := cmp.Gathered{Start: prefixStart(c.Input)}
	sessions := findSessions(s.p.ConfigDir)
	if len(sessions) == 0 {
		return g, nil
	}
	s.markRelated(ctx, h, sessions)
	sortSessions(sessions)

	seen := map[string]bool{}
	for _, se := range sessions {
		if s.p.RelatedOnly && !se.related {
			continue
		}
		if err := ctx.Err(); err != nil {
			return g, context.Cause(ctx)
		}
		t, err := s.cache.get(se.transcript, limits{text: s.p.TextBytes, scan: s.p.ScanBytes})
		if err != nil {
			continue
		}
		for _, w := range t.wordList() {
			if seen[w.text] {
				continue
			}
			seen[w.text] = true
			g.Items = append(g.Items, cmp.Item{
				Word: w.text,
				Kind: "Text",
				UserData: Data{
					Session:    se.title(),
					Cwd:        se.cwd,
					Transcript: se.transcript,
					Line:       w.line,
					Related:    se.related,
					offset:     relatedOffset(se.related, s.p.RelatedScoreOffset),
					src:        t,
				},
			})
		}
	}
	return g, nil
}

// PidsVar is the Vim variable in which an editor names the processes of its
// sessions: they and their descendants are related to the editor.
const PidsVar = "goda_cmp_claude_code_pids"

// maxDepth bounds the walk to the ancestors of a process.
const maxDepth = 64

// markRelated sets session.related: whether the process of the session is
// an ancestor or a descendant of the process of the editor, or one of the
// processes in g:goda_cmp_claude_code_pids or a descendant of them.
func (s *source) markRelated(ctx context.Context, h sdk.Host, sessions []session) {
	s.pidOnce.Do(func() {
		if v, err := h.Call(ctx, "getpid"); err == nil {
			s.pid = toInt(v)
		}
	})
	roots := map[int]bool{}
	if s.pid > 0 {
		roots[s.pid] = true
	}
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
	if len(roots) == 0 {
		return
	}
	var editorAncestors map[int]bool
	if s.pid > 0 {
		editorAncestors = ancestors(ctx, s.pid)
	}
	for i := range sessions {
		pid := sessions[i].pid
		if editorAncestors[pid] || roots[pid] {
			sessions[i].related = true
			continue
		}
		for a := range ancestors(ctx, pid) {
			if roots[a] {
				sessions[i].related = true
				break
			}
		}
	}
}

// ancestors returns the ancestors of pid, without pid and init (1).
func ancestors(ctx context.Context, pid int) map[int]bool {
	r := map[int]bool{}
	for range maxDepth {
		ppid, ok := parentOf(ctx, pid)
		if !ok || ppid <= 1 || r[ppid] {
			break
		}
		r[ppid] = true
		pid = ppid
	}
	return r
}

func relatedOffset(related bool, offset int) int {
	if related {
		return offset
	}
	return 0
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int64:
		return int(n)
	case uint64:
		return int(n)
	case float64:
		return int(n)
	}
	return 0
}

type session struct {
	pid        int
	id         string
	cwd        string
	name       string
	transcript string
	modTime    time.Time
	related    bool
}

func (s session) title() string {
	if s.name != "" {
		return s.name
	}
	return s.id
}

// sortSessions puts the related sessions first, then the most recently
// written transcripts.
func sortSessions(ss []session) {
	slices.SortStableFunc(ss, func(a, b session) int {
		if a.related != b.related {
			if a.related {
				return -1
			}
			return 1
		}
		return b.modTime.Compare(a.modTime)
	})
}

type sessionFile struct {
	Pid       int    `json:"pid"`
	SessionID string `json:"sessionId"`
	Cwd       string `json:"cwd"`
	Name      string `json:"name"`
}

// findSessions returns the running sessions that have a transcript.
func findSessions(configDir string) []session {
	files, _ := filepath.Glob(filepath.Join(configDir, "sessions", "*.json"))
	var ss []session
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var sf sessionFile
		if json.Unmarshal(b, &sf) != nil || sf.Pid <= 0 || sf.SessionID == "" || !alive(sf.Pid) {
			continue
		}
		path := findTranscript(configDir, sf.SessionID, sf.Cwd)
		if path == "" {
			continue
		}
		st, err := os.Stat(path)
		if err != nil {
			continue
		}
		ss = append(ss, session{
			pid:        sf.Pid,
			id:         sf.SessionID,
			cwd:        sf.Cwd,
			name:       sf.Name,
			transcript: path,
			modTime:    st.ModTime(),
		})
	}
	return ss
}

var notAlnum = regexp.MustCompile(`[^A-Za-z0-9]`)

// findTranscript returns the path of the transcript of the session, or ""
// when there is none.
func findTranscript(configDir, id, cwd string) string {
	projects := filepath.Join(configDir, "projects")
	name := id + ".jsonl"
	if cwd != "" {
		p := filepath.Join(projects, notAlnum.ReplaceAllString(cwd, "-"), name)
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	// The session may have moved to another directory.
	matches, _ := filepath.Glob(filepath.Join(projects, "*", name))
	if len(matches) > 0 {
		return matches[0]
	}
	return ""
}

type wordAt struct {
	text string
	line int
}

type transcript struct {
	size    int64
	modTime time.Time
	// consumed is the offset after the last complete line read. Claude Code
	// only appends to a transcript, so the next read starts here.
	consumed int64
	// lines are the lines of the text, the oldest first, and textBytes their
	// total length.
	lines     []string
	textBytes int

	once  sync.Once
	words []wordAt
}

// wordList returns the words of the text, each once, the most recent first.
func (t *transcript) wordList() []wordAt {
	t.once.Do(func() {
		seen := map[string]bool{}
		for i := len(t.lines) - 1; i >= 0; i-- {
			for _, w := range splitWords(t.lines[i]) {
				if !seen[w] {
					seen[w] = true
					t.words = append(t.words, wordAt{text: w, line: i})
				}
			}
		}
	})
	return t.words
}

type transcriptCache struct {
	mu sync.Mutex
	m  map[string]*transcript
}

func newTranscriptCache() *transcriptCache {
	return &transcriptCache{m: map[string]*transcript{}}
}

// limits bounds how much of a transcript is kept and read.
type limits struct {
	// text is the length of the text to keep, in bytes.
	text int
	// scan is how far from the end a transcript is read, in bytes.
	scan int64
}

// readChunk is the size of a read when a transcript is read backwards.
var readChunk = 1 << 20

// get returns the text of the transcript. What has been appended since the
// last read is read and added; a transcript shorter than what was read
// (another file) is read again.
func (c *transcriptCache) get(path string, l limits) (*transcript, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	old, ok := c.m[path]
	c.mu.Unlock()
	if ok && old.size == st.Size() && old.modTime.Equal(st.ModTime()) {
		return old, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var t *transcript
	if ok && st.Size() >= old.size {
		t, err = appendTail(f, old, st.Size(), l)
	} else {
		t, err = readBackwards(f, st.Size(), l)
	}
	if err != nil {
		return nil, err
	}
	t.size, t.modTime = st.Size(), st.ModTime()
	c.mu.Lock()
	c.m[path] = t
	c.mu.Unlock()
	return t, nil
}

// appendTail returns a new transcript with the lines appended after
// old.consumed, keeping the newest l.text bytes of the text.
func appendTail(f *os.File, old *transcript, size int64, l limits) (*transcript, error) {
	data := make([]byte, size-old.consumed)
	if _, err := f.ReadAt(data, old.consumed); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	// A line being written has no newline yet; read it next time.
	end := bytes.LastIndexByte(data, '\n') + 1
	t := &transcript{consumed: old.consumed + int64(end)}
	t.lines = slices.Clone(old.lines)
	t.textBytes = old.textBytes
	for _, tl := range extract(data[:end]) {
		t.lines = append(t.lines, tl)
		t.textBytes += len(tl)
	}
	// Drop the oldest lines beyond the limit.
	drop := 0
	for drop < len(t.lines)-1 && t.textBytes-len(t.lines[drop]) >= l.text {
		t.textBytes -= len(t.lines[drop])
		drop++
	}
	t.lines = t.lines[drop:]
	return t, nil
}

// readBackwards reads a transcript from the end until l.text bytes of the
// text are found, or l.scan bytes are read. Lines that carry no text (images,
// requests to the API, attachments) are skipped without being counted.
func readBackwards(f *os.File, size int64, l limits) (*transcript, error) {
	var groups [][]string // the text of each line of the transcript, the newest first
	text := 0
	add := func(line []byte) {
		if tl := extractLine(line); len(tl) > 0 {
			groups = append(groups, tl)
			for _, s := range tl {
				text += len(s)
			}
		}
	}
	pos := size
	var carry []byte // the head of a line whose start has not been read yet
	consumed := int64(-1)
	for pos > 0 && size-pos < l.scan && text < l.text {
		n := min(int64(readChunk), pos)
		buf := make([]byte, n, n+int64(len(carry)))
		if _, err := f.ReadAt(buf, pos-n); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		pos -= n
		buf = append(buf, carry...)
		carry = nil
		if consumed < 0 {
			// A line being written at the end has no newline yet; read it
			// next time.
			i := bytes.LastIndexByte(buf, '\n')
			if i < 0 {
				if pos > 0 {
					carry = buf
					continue
				}
				consumed = 0
				break
			}
			consumed = pos + int64(i) + 1
			buf = buf[:i+1]
		}
		// The first line of buf may lack its start, unless it is the start of
		// the file.
		first := 0
		if pos > 0 {
			first = bytes.IndexByte(buf, '\n') + 1
			if first == 0 {
				carry = buf
				continue
			}
			carry = buf[:first-1]
		}
		lines := bytes.Split(buf[first:], []byte("\n"))
		for i := len(lines) - 1; i >= 0 && text < l.text; i-- {
			add(lines[i])
		}
	}
	if pos == 0 && len(carry) > 0 && text < l.text {
		add(carry)
	}
	t := &transcript{consumed: max(consumed, 0), textBytes: text}
	for i := len(groups) - 1; i >= 0; i-- {
		t.lines = append(t.lines, groups[i]...)
	}
	return t, nil
}

type entry struct {
	Type    string `json:"type"`
	Message *struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type block struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Input   json.RawMessage `json:"input"`
	Content json.RawMessage `json:"content"`
}

var (
	markerAssistant = []byte(`"type":"assistant"`)
	markerUser      = []byte(`"type":"user"`)
)

// extractLine returns the lines of the text of a line of a transcript that
// is shown in the conversation: the messages, the inputs of the tools and
// their results. Thinking is left out, as it is not shown either, and so are
// images.
func extractLine(line []byte) []string {
	// Some lines carry the whole system prompt; look before decoding.
	if !bytes.Contains(line, markerAssistant) && !bytes.Contains(line, markerUser) {
		return nil
	}
	var e entry
	if json.Unmarshal(line, &e) != nil || e.Message == nil || (e.Type != "assistant" && e.Type != "user") {
		return nil
	}
	var lines []string
	for _, t := range appendContent(nil, e.Message.Content) {
		for l := range strings.Lines(t) {
			if l = strings.TrimRight(l, "\r\n"); strings.TrimSpace(l) != "" {
				lines = append(lines, l)
			}
		}
	}
	return lines
}

// extract returns the lines of the text of the lines of a transcript.
func extract(data []byte) []string {
	var lines []string
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		lines = append(lines, extractLine(line)...)
	}
	return lines
}

func appendContent(texts []string, raw json.RawMessage) []string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return append(texts, s)
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) != nil {
		return texts
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			texts = append(texts, b.Text)
		case "tool_use":
			var v any
			if json.Unmarshal(b.Input, &v) == nil {
				texts = appendStrings(texts, v)
			}
		case "tool_result":
			texts = appendContent(texts, b.Content)
		}
	}
	return texts
}

// appendStrings appends the strings in a decoded JSON value, such as the
// command and the path in the input of a tool.
func appendStrings(texts []string, v any) []string {
	switch x := v.(type) {
	case string:
		texts = append(texts, x)
	case []any:
		for _, e := range x {
			texts = appendStrings(texts, e)
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			texts = appendStrings(texts, x[k])
		}
	}
	return texts
}

// maxPreviewLine cuts a long line of the preview.
const maxPreviewLine = 500

// Preview shows the lines around the place where the word was found.
func (s *source) Preview(_ context.Context, _ sdk.Host, a cmp.DoneArgs) (cmp.Preview, error) {
	d, ok := a.Item.UserData.(Data)
	if !ok {
		return cmp.Preview{}, nil
	}
	t := d.src
	if t == nil || d.Line >= len(t.lines) {
		return cmp.Preview{}, nil
	}
	header := "`" + d.Session + "`"
	if d.Cwd != "" {
		header += " " + tildify(d.Cwd)
	}
	contents := []string{header, "", "```"}
	from := max(d.Line-s.p.ContextLines, 0)
	to := min(d.Line+s.p.ContextLines, len(t.lines)-1)
	for _, l := range t.lines[from : to+1] {
		contents = append(contents, cut(l))
	}
	contents = append(contents, "```")
	return cmp.Preview{Kind: cmp.PreviewMarkdown, Contents: contents}, nil
}

func tildify(p string) string {
	if home, _ := os.UserHomeDir(); home != "" && (p == home || strings.HasPrefix(p, home+string(filepath.Separator))) {
		return "~" + p[len(home):]
	}
	return p
}

func cut(l string) string {
	if len(l) <= maxPreviewLine {
		return l
	}
	n := maxPreviewLine
	for n > 0 && !utf8.RuneStart(l[n]) {
		n--
	}
	return l[:n] + "…"
}

var (
	_ cmp.Source             = (*source)(nil)
	_ cmp.StreamSource       = (*source)(nil)
	_ cmp.CompletePositioner = (*source)(nil)
	_ cmp.Previewer          = (*source)(nil)
)
