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
	"maps"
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
	// preloaded is closed when the transcripts read at the start are read.
	preloaded chan struct{}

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
	s := &source{p: p, cache: newTranscriptCache(), preloaded: make(chan struct{})}
	go s.preload()
	return s
}

// readers is how many transcripts are read at once.
const readers = 4

// preload reads the transcripts of the running sessions in the background
// when the source is made, as the editor starts. The first read of a large
// transcript takes a while, and an editor opened to write a prompt (Ctrl-G,
// editprompt) starts each time: without it, the read would begin with the
// first word typed. With RelatedOnly, which sessions to read is not known
// yet, and nothing is read.
func (s *source) preload() {
	defer close(s.preloaded)
	if s.p.RelatedOnly {
		return
	}
	s.read(context.Background(), withTranscript(findSessions(s.p.ConfigDir)))
}

// read returns the transcripts of sessions, read and split into words at once
// by a few readers.
// The transcript of a session that cannot be read is nil.
func (s *source) read(ctx context.Context, sessions []session) []*transcript {
	ts := make([]*transcript, len(sessions))
	sem := make(chan struct{}, readers)
	var wg sync.WaitGroup
	for i, se := range sessions {
		if s.p.RelatedOnly && !se.related {
			continue
		}
		wg.Go(func() {
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			if t, err := s.cache.get(se.transcript, limits{text: s.p.TextBytes, scan: s.p.ScanBytes}); err == nil {
				t.wordList() // split the words here, at once too
				ts[i] = t
			}
		})
	}
	wg.Wait()
	return ts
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
	sessions := withTranscript(findSessions(s.p.ConfigDir))
	if len(sessions) == 0 {
		return g, nil
	}
	s.markRelated(ctx, h, sessions)
	sortSessions(sessions)

	// The transcripts being read at the start are read once.
	select {
	case <-s.preloaded:
	case <-ctx.Done():
		return g, context.Cause(ctx)
	}
	ts := s.read(ctx, sessions)
	if err := ctx.Err(); err != nil {
		return g, context.Cause(ctx)
	}
	seen := map[string]bool{}
	for i, se := range sessions {
		t := ts[i]
		if t == nil {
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

// findSessions returns the running sessions. The transcript of a session
// is "" until its first message: Claude Code writes the transcript then.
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
		se := session{pid: sf.Pid, id: sf.SessionID, cwd: sf.Cwd, name: sf.Name}
		if path := findTranscript(configDir, sf.SessionID, sf.Cwd); path != "" {
			if st, err := os.Stat(path); err == nil {
				se.transcript, se.modTime = path, st.ModTime()
			}
		}
		ss = append(ss, se)
	}
	return ss
}

// withTranscript returns the sessions that have a transcript.
func withTranscript(ss []session) []session {
	return slices.DeleteFunc(ss, func(se session) bool { return se.transcript == "" })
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

// origin is where a run of lines of the text came from: a block of a
// message, such as a text, the input of a tool or its result.
type origin struct {
	// who is "You", "Claude" or the name of a tool.
	who string
	// result is true for the result of a tool, whose name is found by useID.
	result bool
	useID  string
	time   time.Time
}

type transcript struct {
	size    int64
	modTime time.Time
	// consumed is the offset after the last complete line read. Claude Code
	// only appends to a transcript, so the next read starts here.
	consumed int64
	// lines are the lines of the text, the oldest first, origins where each
	// came from, and textBytes their total length.
	lines     []string
	origins   []*origin
	textBytes int
	// title is the title of the conversation that Claude Code gives it.
	title string
	// tools are the names of the tools used, by the id of the use.
	tools map[string]string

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
	x := extract(data[:end])
	t := &transcript{
		consumed:  old.consumed + int64(end),
		lines:     append(slices.Clone(old.lines), x.lines...),
		origins:   append(slices.Clone(old.origins), x.origins...),
		textBytes: old.textBytes + x.textBytes,
		title:     firstNonEmpty(x.title, old.title),
		tools:     maps.Clone(old.tools),
	}
	if t.tools == nil {
		t.tools = map[string]string{}
	}
	maps.Copy(t.tools, x.tools)
	// Drop the oldest lines beyond the limit.
	drop := 0
	for drop < len(t.lines)-1 && t.textBytes-len(t.lines[drop]) >= l.text {
		t.textBytes -= len(t.lines[drop])
		drop++
	}
	t.lines, t.origins = t.lines[drop:], t.origins[drop:]
	return t, nil
}

// readBackwards reads a transcript from the end until l.text bytes of the
// text are found, or l.scan bytes are read. Lines that carry no text (images,
// requests to the API, attachments) are skipped without being counted.
func readBackwards(f *os.File, size int64, l limits) (*transcript, error) {
	var groups []*extracted // the text of each line of the transcript, the newest first
	title := ""
	tools := map[string]string{}
	text := 0
	add := func(line []byte) {
		x := newExtracted()
		x.addLine(line)
		if title == "" {
			title = x.title
		}
		maps.Copy(tools, x.tools)
		if len(x.lines) > 0 {
			groups = append(groups, x)
			text += x.textBytes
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
	t := &transcript{consumed: max(consumed, 0), textBytes: text, title: title, tools: tools}
	for i := len(groups) - 1; i >= 0; i-- {
		t.lines = append(t.lines, groups[i].lines...)
		t.origins = append(t.origins, groups[i].origins...)
	}
	return t, nil
}

type entry struct {
	Type      string    `json:"type"`
	AITitle   string    `json:"aiTitle"`
	Timestamp time.Time `json:"timestamp"`
	Message   *struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
}

var (
	markerAssistant = []byte(`"type":"assistant"`)
	markerUser      = []byte(`"type":"user"`)
	markerTitle     = []byte(`"type":"ai-title"`)
)

// extracted is the text taken from lines of a transcript.
type extracted struct {
	lines     []string
	origins   []*origin
	textBytes int
	title     string
	tools     map[string]string
}

func newExtracted() *extracted {
	return &extracted{tools: map[string]string{}}
}

// extract returns the text of the lines of a transcript.
func extract(data []byte) *extracted {
	x := newExtracted()
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		x.addLine(line)
	}
	return x
}

// addLine adds the text of a line of a transcript that is shown in the
// conversation: the messages, the inputs of the tools and their results.
// Thinking is left out, as it is not shown either, and so are images. A line
// with the title of the conversation sets the title.
func (x *extracted) addLine(line []byte) {
	// Some lines carry the whole system prompt; look before decoding.
	isTitle := bytes.Contains(line, markerTitle)
	if !isTitle && !bytes.Contains(line, markerAssistant) && !bytes.Contains(line, markerUser) {
		return
	}
	var e entry
	if json.Unmarshal(line, &e) != nil {
		return
	}
	switch {
	case e.Type == "ai-title":
		if e.AITitle != "" {
			x.title = e.AITitle
		}
	case e.Message != nil && (e.Type == "assistant" || e.Type == "user"):
		who := "You"
		if e.Type == "assistant" {
			who = "Claude"
		}
		x.addContent(e.Message.Content, origin{who: who, time: e.Timestamp})
	}
}

// addContent adds the text of the content of a message.
func (x *extracted) addContent(raw json.RawMessage, o origin) {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		x.addText(&o, s)
		return
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) != nil {
		return
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			x.addText(&o, b.Text)
		case "tool_use":
			if b.ID != "" && b.Name != "" {
				x.tools[b.ID] = b.Name
			}
			var v any
			if json.Unmarshal(b.Input, &v) == nil {
				x.addText(&origin{who: b.Name, time: o.time}, appendStrings(nil, v)...)
			}
		case "tool_result":
			x.addContent(b.Content, origin{result: true, useID: b.ToolUseID, time: o.time})
		}
	}
}

// addText adds the lines of texts, which come from o.
func (x *extracted) addText(o *origin, texts ...string) {
	for _, t := range texts {
		for l := range strings.Lines(t) {
			if l = strings.TrimRight(l, "\r\n"); strings.TrimSpace(l) != "" {
				x.lines = append(x.lines, l)
				x.origins = append(x.origins, o)
				x.textBytes += len(l)
			}
		}
	}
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

// previewWidth is the width of a line of the preview, in display cells. The
// line of the word is cut around the word, the others at the end. pum.vim
// makes the preview window a third of the screen wide at most, and a long line
// would take several of its few rows.
const previewWidth = 60

// renderCommand draws the preview with treesitter and conceals the markup
// (lua/goda_cmp_claude_code/preview.lua). pum.vim runs it in the preview
// window; without it, the ** and the ``` lines are shown as they are.
const renderCommand = "lua pcall(function() require'goda_cmp_claude_code.preview'.render() end)"

// now is time.Now, replaced in the tests.
var now = time.Now

// Preview shows the title of the conversation, by whom and when the word was
// said and where, in a line, and the lines around the word in the same
// message or the same input or result of a tool. The preview window can be
// a few rows high (half the screen at most in pum.vim), so the title takes a
// line only.
func (s *source) Preview(_ context.Context, _ sdk.Host, a cmp.DoneArgs) (cmp.Preview, error) {
	d, ok := a.Item.UserData.(Data)
	if !ok {
		return cmp.Preview{}, nil
	}
	t := d.src
	if t == nil || d.Line >= len(t.lines) {
		return cmp.Preview{}, nil
	}
	o := t.origins[d.Line]
	header := []string{"**" + escapeMarkdown(firstNonEmpty(t.title, d.Session)) + "**"}
	if w := t.who(o); w != "" {
		header = append(header, w)
	}
	if !o.time.IsZero() {
		header = append(header, formatTime(o.time, now()))
	}
	if d.Cwd != "" {
		header = append(header, escapeMarkdown(tildify(d.Cwd)))
	}
	contents := []string{strings.Join(header, " · "), "```text"}
	from, to := d.Line, d.Line
	for from > 0 && d.Line-from < s.p.ContextLines && t.origins[from-1] == o {
		from--
	}
	for to < len(t.lines)-1 && to-d.Line < s.p.ContextLines && t.origins[to+1] == o {
		to++
	}
	for i := from; i <= to; i++ {
		// A tab takes more than the one cell it is counted as.
		l := strings.ReplaceAll(t.lines[i], "\t", "    ")
		if i == d.Line {
			contents = append(contents, around(l, a.Item.Word, previewWidth))
		} else {
			contents = append(contents, head(l, previewWidth))
		}
	}
	contents = append(contents, "```")
	return cmp.Preview{Kind: cmp.PreviewMarkdown, Contents: contents, Command: renderCommand}, nil
}

var markdownSpecial = strings.NewReplacer(`\`, `\\`, "*", `\*`, "_", `\_`, "`", "\\`", "[", `\[`, "]", `\]`, "<", `\<`)

// escapeMarkdown escapes the characters that Markdown would take as markup.
func escapeMarkdown(s string) string { return markdownSpecial.Replace(s) }

// who tells who said the text from o: "You", "Claude", the input of a tool
// or its result.
func (t *transcript) who(o *origin) string {
	switch {
	case o.result:
		if name := t.tools[o.useID]; name != "" {
			return "result of " + name
		}
		return "result of a tool"
	case o.who == "You" || o.who == "Claude":
		return o.who
	case o.who != "":
		return "input of " + o.who
	}
	return ""
}

// formatTime formats t in the local time zone, leaving out the date of today
// and the year of this year.
func formatTime(t, now time.Time) string {
	t, now = t.Local(), now.Local()
	switch {
	case t.Year() == now.Year() && t.YearDay() == now.YearDay():
		return t.Format("15:04")
	case t.Year() == now.Year():
		return t.Format("1/2 15:04")
	}
	return t.Format("2006-01-02 15:04")
}

func tildify(p string) string {
	if home, _ := os.UserHomeDir(); home != "" && (p == home || strings.HasPrefix(p, home+string(filepath.Separator))) {
		return "~" + p[len(home):]
	}
	return p
}

// cellWidth is the width of r in display cells, 2 for the wide characters of
// East Asia (roughly).
func cellWidth(r rune) int {
	switch {
	case r < 0x1100:
		return 1
	case r <= 0x115f, r >= 0x2e80 && r <= 0xa4cf, r >= 0xac00 && r <= 0xd7a3,
		r >= 0xf900 && r <= 0xfaff, r >= 0xfe30 && r <= 0xfe4f, r >= 0xff00 && r <= 0xff60,
		r >= 0xffe0 && r <= 0xffe6, r >= 0x1f300 && r <= 0x1f64f, r >= 0x1f900 && r <= 0x1f9ff,
		r >= 0x20000 && r <= 0x3fffd:
		return 2
	}
	return 1
}

func displayWidth(s string) int {
	n := 0
	for _, r := range s {
		n += cellWidth(r)
	}
	return n
}

// head cuts l to width cells, marking the cut with "…".
func head(l string, width int) string {
	if displayWidth(l) <= width {
		return l
	}
	n := 0
	for i, r := range l {
		if n+cellWidth(r) > width-1 {
			return l[:i] + "…"
		}
		n += cellWidth(r)
	}
	return l
}

// around cuts l to width cells around the first place of word, marking the
// cuts with "…".
func around(l, word string, width int) string {
	if displayWidth(l) <= width {
		return l
	}
	start := -1
	for _, m := range wordRe.FindAllStringIndex(l, -1) {
		if strings.TrimRight(l[m[0]:m[1]], "-") == word {
			start = m[0]
			break
		}
	}
	if start < 0 {
		start = strings.Index(l, word)
	}
	if start < 0 {
		return head(l, width)
	}
	end := start + len(word)
	// Give the room left to both sides, the left a third of it: what follows
	// the word tells more about it.
	room := width - 2 - displayWidth(word)
	left := l[:start]
	if w := displayWidth(left); w > room/3 {
		keep := room / 3
		if rest := displayWidth(l[end:]); rest < room-keep {
			keep = room - rest
		}
		if w > keep {
			n := 0
			i := len(left)
			for i > 0 {
				r, size := utf8.DecodeLastRuneInString(left[:i])
				if n+cellWidth(r) > keep {
					break
				}
				n += cellWidth(r)
				i -= size
			}
			left = "…" + left[i:]
		}
	}
	return left + word + head(l[end:], width-displayWidth(left)-displayWidth(word))
}

// firstNonEmpty returns the first of ss that is not empty.
func firstNonEmpty(ss ...string) string {
	for _, s := range ss {
		if s != "" {
			return s
		}
	}
	return ""
}

var (
	_ cmp.Source             = (*source)(nil)
	_ cmp.StreamSource       = (*source)(nil)
	_ cmp.CompletePositioner = (*source)(nil)
	_ cmp.Previewer          = (*source)(nil)
)
