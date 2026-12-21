package claudecode

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Shougo/goda-cmp.vim/cmp"
	"github.com/Shougo/goda-cmp.vim/cmp/cmptest"
)

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func jsonl(t *testing.T, entries ...any) string {
	t.Helper()
	var b strings.Builder
	for _, e := range entries {
		j, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(j)
		b.WriteByte('\n')
	}
	return b.String()
}

func msg(typ string, content any) map[string]any {
	return map[string]any{"type": typ, "message": map[string]any{"role": typ, "content": content}}
}

// conversation is a transcript with every kind of line the source meets.
func conversation(t *testing.T) string {
	return jsonl(t,
		map[string]any{"type": "api-request-blob", "content": "systemPromptWord"},
		msg("user", "promptWord from the user"),
		msg("assistant", []any{map[string]any{"type": "thinking", "thinking": "thinkingWord"}}),
		msg("assistant", []any{map[string]any{"type": "text", "text": "answerWord\nsecondLine"}}),
		map[string]any{"type": "ai-title", "aiTitle": "old title"},
		map[string]any{"type": "ai-title", "aiTitle": "A title"},
		msg("assistant", []any{map[string]any{"type": "tool_use", "id": "use1", "name": "Bash", "input": map[string]any{
			"command":     "ls toolInputWord",
			"description": "List files",
		}}}),
		msg("user", []any{map[string]any{"type": "tool_result", "tool_use_id": "use1", "content": "toolResultWord"}}),
		msg("user", []any{map[string]any{"type": "tool_result", "content": []any{
			map[string]any{"type": "text", "text": "blockResultWord"},
			map[string]any{"type": "image", "source": "imageWord"},
		}}}),
	)
}

func TestExtract(t *testing.T) {
	x := extract([]byte(conversation(t)))
	got := x.lines
	want := []string{
		"promptWord from the user",
		"answerWord",
		"secondLine",
		"ls toolInputWord",
		"List files",
		"toolResultWord",
		"blockResultWord",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	tr := &transcript{tools: x.tools}
	var who []string
	for _, o := range x.origins {
		who = append(who, tr.who(o))
	}
	wantWho := []string{"You", "Claude", "Claude", "input of Bash", "input of Bash", "result of Bash", "result of a tool"}
	if !slices.Equal(who, wantWho) {
		t.Errorf("who: got %q, want %q", who, wantWho)
	}
	if x.origins[1] != x.origins[2] || x.origins[2] == x.origins[3] {
		t.Error("the lines of a block must share their origin, and only them")
	}
	if x.title != "A title" {
		t.Errorf("title: got %q", x.title)
	}
}

func openTemp(t *testing.T, text string) (*os.File, int64) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "t.jsonl")
	write(t, path, text)
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f, int64(len(text))
}

// blob is a line with no text, like an image or a request to the API.
func blob(n int) map[string]any {
	return map[string]any{"type": "api-request-blob", "content": strings.Repeat("z", n)}
}

func TestReadBackwards(t *testing.T) {
	text := jsonl(t,
		msg("user", "first message"),
		blob(300),
		msg("assistant", []any{map[string]any{"type": "text", "text": "second\nthird"}}),
		blob(50),
		msg("user", []any{map[string]any{"type": "tool_result", "content": []any{
			map[string]any{"type": "image", "source": map[string]any{"data": strings.Repeat("i", 400)}},
			map[string]any{"type": "text", "text": "fourth"},
		}}}),
	)
	want := []string{"first message", "second", "third", "fourth"}
	defer func(n int) { readChunk = n }(readChunk)
	// Lines that cross the boundaries of the reads.
	for _, chunk := range []int{1, 7, 64, 333, 1 << 20} {
		readChunk = chunk
		f, size := openTemp(t, text)
		tr, err := readBackwards(f, size, limits{text: 1 << 20, scan: 1 << 30})
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(tr.lines, want) || tr.consumed != size {
			t.Errorf("chunk %d: got %q, consumed %d of %d", chunk, tr.lines, tr.consumed, size)
		}
		// A line being written at the end is left for the next read.
		f, size = openTemp(t, text+`{"type":"user","mess`)
		tr, _ = readBackwards(f, size, limits{text: 1 << 20, scan: 1 << 30})
		if !slices.Equal(tr.lines, want) || tr.consumed != int64(len(text)) {
			t.Errorf("chunk %d, partial: got %q, consumed %d", chunk, tr.lines, tr.consumed)
		}
	}

	// Only the text is counted: the newest lines up to the limit.
	readChunk = 1 << 20
	f, size := openTemp(t, text)
	tr, _ := readBackwards(f, size, limits{text: len("fourth") + 1, scan: 1 << 30})
	if want := []string{"second", "third", "fourth"}; !slices.Equal(tr.lines, want) {
		t.Errorf("text limit: got %q", tr.lines)
	}
	// Not further than the scan limit (counted by the reads).
	readChunk = 64
	tr, _ = readBackwards(f, size, limits{text: 1 << 20, scan: 600})
	if slices.Contains(tr.lines, "first message") || !slices.Contains(tr.lines, "fourth") {
		t.Errorf("scan limit: got %q", tr.lines)
	}
}

func TestAppendTail(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "t.jsonl")
	c := newTranscriptCache()
	l := limits{text: len("aaaa") + len("bbbb"), scan: 1 << 30}
	write(t, path, jsonl(t, msg("user", "aaaa"))+`{"type":"user","message":{"content":"bb`)
	tr, err := c.get(path, l)
	if err != nil || !slices.Equal(tr.lines, []string{"aaaa"}) {
		t.Fatalf("got %q %v", tr.lines, err)
	}
	// The line being written is completed, and another is added: the
	// oldest is dropped beyond the limit.
	write(t, path, jsonl(t, msg("user", "aaaa"))+`{"type":"user","message":{"content":"bbbb"}}`+"\n"+jsonl(t, msg("user", "cccc")))
	tr2, _ := c.get(path, l)
	if !slices.Equal(tr2.lines, []string{"bbbb", "cccc"}) {
		t.Errorf("got %q", tr2.lines)
	}
	// The earlier text is not changed, for the candidates that refer to it.
	if !slices.Equal(tr.lines, []string{"aaaa"}) {
		t.Errorf("earlier: got %q", tr.lines)
	}
	// Another file (shorter) is read again.
	write(t, path, jsonl(t, msg("user", "dd")))
	tr3, _ := c.get(path, l)
	if !slices.Equal(tr3.lines, []string{"dd"}) {
		t.Errorf("rewritten: got %q", tr3.lines)
	}
}

func TestParseStat(t *testing.T) {
	for in, want := range map[string]int{
		"123 (fish) S 45 123 123 0 -1": 45,
		"123 (a (b) c) R 678 1 1":      678,
		"123 (no fields)":              0,
		"garbage":                      0,
		"123 (bad ppid) S x 1":         0,
	} {
		got, ok := parseStat([]byte(in))
		if got != want || ok != (want != 0) {
			t.Errorf("%q: got %d %v, want %d", in, got, ok, want)
		}
	}
}

func TestAncestors(t *testing.T) {
	if ppid, ok := parentOf(context.Background(), os.Getpid()); !ok || ppid != os.Getppid() {
		t.Fatalf("parentOf: got %d %v, want %d", ppid, ok, os.Getppid())
	}
	if a := ancestors(context.Background(), os.Getpid()); !a[os.Getppid()] || a[os.Getpid()] || a[1] {
		t.Errorf("ancestors: %v", a)
	}
	if _, ok := parentOf(context.Background(), 1<<22+12345); ok {
		t.Error("parentOf of no process")
	}
}

func TestFindTranscript(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "projects", "-Users-me-my-project", "abc.jsonl")
	write(t, path, "")
	if got := findTranscript(dir, "abc", "/Users/me/my.project"); got != path {
		t.Errorf("got %q", got)
	}
	// The session moved to another directory.
	if got := findTranscript(dir, "abc", "/elsewhere"); got != path {
		t.Errorf("moved: got %q", got)
	}
	if got := findTranscript(dir, "none", "/Users/me/my.project"); got != "" {
		t.Errorf("none: got %q", got)
	}
}

// setup writes two running sessions: one of this process (a descendant of
// the editor, whose pid is the parent of this process) and one of pid 1
// (unrelated), and one of a process that has ended.
func setup(t *testing.T) (string, *cmptest.Host) {
	t.Helper()
	dir := t.TempDir()
	session := func(pid int, id, cwd, text string, mod time.Time) {
		write(t, filepath.Join(dir, "sessions", id+".json"), string(must(json.Marshal(map[string]any{
			"pid": pid, "sessionId": id, "cwd": cwd, "name": "session " + id,
		}))))
		path := filepath.Join(dir, "projects", notAlnum.ReplaceAllString(cwd, "-"), id+".jsonl")
		write(t, path, text)
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	// The unrelated one is newer, but the related one comes first.
	session(os.Getpid(), "mine", "/work/mine", jsonl(t, msg("user", "relatedWord sharedWord")), now.Add(-time.Hour))
	session(1, "other", "/work/other", jsonl(t, msg("user", "otherWord sharedWord")), now)
	session(1<<22+12345, "ended", "/work/ended", jsonl(t, msg("user", "endedWord")), now)
	h := &cmptest.Host{Funcs: map[string]func(...any) (any, error){
		"getpid": func(...any) (any, error) { return int64(os.Getppid()), nil },
	}}
	return dir, h
}

// pidsHost answers the Vim variable g:goda_cmp_claude_code_pids with pids.
type pidsHost struct {
	*cmptest.Host
	pids []any
}

func (h pidsHost) Eval(ctx context.Context, expr string) (any, error) {
	if strings.Contains(expr, PidsVar) {
		return h.pids, nil
	}
	return h.Host.Eval(ctx, expr)
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func words(g cmp.Gathered) []string {
	var out []string
	for _, it := range g.Items {
		out = append(out, it.Word)
	}
	return out
}

func TestGather(t *testing.T) {
	dir, h := setup(t)
	s := New(Params{ConfigDir: dir})
	g, err := s.Gather(context.Background(), h, &cmp.Context{Input: "see rel"})
	if err != nil {
		t.Fatal(err)
	}
	if g.Start != len("see ") {
		t.Errorf("start: %d", g.Start)
	}
	// Each word once, the related session first, the ended one left out.
	want := []string{"relatedWord", "sharedWord", "otherWord"}
	if got := words(g); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if d := g.Items[2].UserData.(Data); d.Session != "session other" || d.Cwd != "/work/other" {
		t.Errorf("data: %+v", d)
	}

	// A pid in g:goda_cmp_claude_code_pids makes pid 1 related. Both are
	// related, so the newer one comes first.
	g, _ = New(Params{ConfigDir: dir, RelatedOnly: true}).Gather(context.Background(), pidsHost{h, []any{int64(1)}}, &cmp.Context{Input: "x"})
	if got, want := words(g), []string{"otherWord", "sharedWord", "relatedWord"}; !slices.Equal(got, want) {
		t.Errorf("pids, related only: got %q, want %q", got, want)
	}

	// So does $CLAUDE_PID.
	t.Setenv("CLAUDE_PID", "1")
	g, _ = New(Params{ConfigDir: dir, RelatedOnly: true}).Gather(context.Background(), h, &cmp.Context{Input: "x"})
	if got, want := words(g), []string{"otherWord", "sharedWord", "relatedWord"}; !slices.Equal(got, want) {
		t.Errorf("CLAUDE_PID: got %q, want %q", got, want)
	}
	t.Setenv("CLAUDE_PID", "")

	g, _ = New(Params{ConfigDir: dir, RelatedOnly: true}).Gather(context.Background(), h, &cmp.Context{Input: "x"})
	if got, want := words(g), []string{"relatedWord", "sharedWord"}; !slices.Equal(got, want) {
		t.Errorf("related only: got %q, want %q", got, want)
	}

	// Nothing to read.
	g, err = New(Params{ConfigDir: t.TempDir()}).Gather(context.Background(), h, &cmp.Context{Input: "x"})
	if err != nil || len(g.Items) != 0 {
		t.Errorf("empty: %v %q", err, words(g))
	}
}

func TestScoreOffset(t *testing.T) {
	dir, h := setup(t)
	type offsetter interface{ ScoreOffset() int }
	g, _ := New(Params{ConfigDir: dir, RelatedScoreOffset: 10}).Gather(context.Background(), h, &cmp.Context{Input: "x"})
	got := map[string]int{}
	for _, it := range g.Items {
		d := it.UserData.(Data)
		got[it.Word] = it.UserData.(offsetter).ScoreOffset()
		if d.Related != (got[it.Word] == 10) {
			t.Errorf("%s: related %v, offset %d", it.Word, d.Related, got[it.Word])
		}
	}
	want := map[string]int{"relatedWord": 10, "sharedWord": 10, "otherWord": 0}
	if !maps.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// 0 by default.
	g, _ = New(Params{ConfigDir: dir}).Gather(context.Background(), h, &cmp.Context{Input: "x"})
	for _, it := range g.Items {
		if o := it.UserData.(offsetter).ScoreOffset(); o != 0 {
			t.Errorf("%s: %d", it.Word, o)
		}
	}
}

func TestGatherReadsAgain(t *testing.T) {
	dir, h := setup(t)
	s := New(Params{ConfigDir: dir, RelatedOnly: true})
	if _, err := s.Gather(context.Background(), h, &cmp.Context{Input: "x"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "projects", "-work-mine", "mine.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(jsonl(t, msg("assistant", []any{map[string]any{"type": "text", "text": "newWord"}})))
	f.Close()
	g, _ := s.Gather(context.Background(), h, &cmp.Context{Input: "x"})
	if got := words(g); !slices.Contains(got, "newWord") || got[0] != "newWord" {
		t.Errorf("got %q", got)
	}
}

func TestTextBytes(t *testing.T) {
	dir, h := setup(t)
	path := filepath.Join(dir, "projects", "-work-mine", "mine.jsonl")
	// The blob is not counted, so oldWord is kept with a small TextBytes.
	write(t, path, jsonl(t, msg("user", "veryOldWord padding padding"), msg("user", "oldWord"), blob(10000), msg("user", "newWord")))
	g, _ := New(Params{ConfigDir: dir, RelatedOnly: true, TextBytes: len("oldWord") + len("newWord")}).Gather(context.Background(), h, &cmp.Context{Input: "x"})
	if got, want := words(g), []string{"newWord", "oldWord"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestGatherCanceled(t *testing.T) {
	dir, h := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(Params{ConfigDir: dir}).Gather(ctx, h, &cmp.Context{Input: "x"}); err == nil {
		t.Error("no error")
	}
}

func TestPreview(t *testing.T) {
	dir, h := setup(t)
	path := filepath.Join(dir, "projects", "-work-mine", "mine.jsonl")
	at := func(m map[string]any, ts string) map[string]any {
		m["timestamp"] = ts
		return m
	}
	write(t, path, jsonl(t,
		map[string]any{"type": "ai-title", "aiTitle": "Some work"},
		at(msg("user", "before"), "2026-12-03T01:00:00Z"),
		at(msg("assistant", []any{map[string]any{"type": "text", "text": "a\nb\nc\ntargetWord\nd\ne\nf"}}), "2026-12-03T01:02:00Z"),
		at(msg("user", "after"), "2026-12-03T01:03:00Z"),
	))
	defer func(f func() time.Time) { now = f }(now)
	now = func() time.Time { return time.Date(2026, 12, 3, 1, 5, 0, 0, time.UTC) }
	s := New(Params{ConfigDir: dir, RelatedOnly: true, ContextLines: 2})
	g, _ := s.Gather(context.Background(), h, &cmp.Context{Input: "x"})
	preview := func(word string) []string {
		t.Helper()
		i := slices.Index(words(g), word)
		if i < 0 {
			t.Fatalf("got %q", words(g))
		}
		p, err := s.(cmp.Previewer).Preview(context.Background(), nil, cmp.DoneArgs{Item: g.Items[i]})
		if err != nil || p.Kind != cmp.PreviewMarkdown || p.Command != renderCommand {
			t.Fatal(p, err)
		}
		return p.Contents
	}
	clock := time.Date(2026, 12, 3, 1, 2, 0, 0, time.UTC).Local().Format("15:04")
	want := []string{"**Some work** · Claude · " + clock + " · /work/mine", "```text", "b", "c", "targetWord", "d", "e", "```"}
	if got := preview("targetWord"); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	// The lines of another message are left out.
	if got := preview("after"); !slices.Equal(got[1:], []string{"```text", "after", "```"}) {
		t.Errorf("got %q", got)
	}
}

func TestEscapeMarkdown(t *testing.T) {
	if got, want := escapeMarkdown("a*b_c`d[e]<f>\\"), `a\*b\_c\`+"`"+`d\[e\]\<f>\\`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestFormatTime(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.Local)
	for in, want := range map[time.Time]string{
		time.Date(2026, 12, 3, 9, 5, 0, 0, time.Local):  "09:05",
		time.Date(2026, 11, 30, 9, 5, 0, 0, time.Local): "11/30 09:05",
		time.Date(2025, 12, 3, 9, 5, 0, 0, time.Local):  "2025-12-03 09:05",
	} {
		if got := formatTime(in, now); got != want {
			t.Errorf("%v: got %q, want %q", in, got, want)
		}
	}
}

func TestSplitWords(t *testing.T) {
	got := splitWords("Neovimの設定 goda-cmp a x- _under 1st foo-- 日本語")
	want := []string{"Neovim", "goda-cmp", "under", "1st", "foo"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPrefixStart(t *testing.T) {
	for in, want := range map[string]int{"see rel": 4, "設定rel": len("設定"), "rel-": 0, "see ": 4, "": 0} {
		if got := prefixStart(in); got != want {
			t.Errorf("%q: got %d, want %d", in, got, want)
		}
	}
}

func TestHead(t *testing.T) {
	if got := head("short", 10); got != "short" {
		t.Errorf("got %q", got)
	}
	if got := head(strings.Repeat("あ", 10), 9); got != "ああああ…" {
		t.Errorf("got %q", got)
	}
}

func TestAround(t *testing.T) {
	l := strings.Repeat("x ", 50) + "target-word " + strings.Repeat("y ", 50)
	got := around(l, "target-word", 40, nil)
	if !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "…") || !strings.Contains(got, "target-word") || displayWidth(got) > 40 {
		t.Errorf("got %q (%d)", got, displayWidth(got))
	}
	// The left side takes less than the right.
	if i := strings.Index(got, "target"); i > 20 {
		t.Errorf("got %q", got)
	}
	// Near the end, the left side takes the room the right does not use.
	got = around(strings.Repeat("あ", 50)+"word", "word", 30, nil)
	if !strings.HasPrefix(got, "…") || !strings.HasSuffix(got, "word") || displayWidth(got) > 30 || displayWidth(got) < 28 {
		t.Errorf("got %q (%d)", got, displayWidth(got))
	}
	// A whole word is found, not a part of another.
	got = around("wordy "+strings.Repeat("z", 60)+" word "+strings.Repeat("z", 60), "word", 30, nil)
	if !strings.Contains(got, " word ") {
		t.Errorf("got %q", got)
	}
}

func TestCut(t *testing.T) {
	text := "許可リストに足してもらうよう申請する"
	cuts := cutsOf(text, []any{"許可リストに", "足して", "もらうよう申請する"})
	// Cut at the end of a phrase, not in the middle of 足して.
	if got, want := cut(text, 16, cuts), "許可リストに…"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// Without phrases, in the middle.
	if got, want := cut(text, 16, nil), "許可リストに足…"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// A cut that would give up more than a third of the width is not used.
	l := "abcdefghijklmnopqrstuvwxyz0123456789 x"
	if got, want := cut(l, 20, cutsOf(l, nil)), "abcdefghijklmnopqrs…"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	// Without phrases, a line is cut at a space.
	l = "the quick brown fox jumps over the lazy dog"
	if got, want := cut(l, 22, cutsOf(l, nil)), "the quick brown fox…"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestCutsOf(t *testing.T) {
	if got, want := cutsOf("ab cd", []any{"ab", " cd"}), []int{2, 3}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got, want := cutsOf("あいうえお", []any{"あい", "うえお"}), []int{len("あい")}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	// Phrases that are not the text are not used.
	if got := cutsOf("あいうえお", []any{"あい", "うえ"}); len(got) != 0 {
		t.Errorf("got %v", got)
	}
}

func TestAroundCuts(t *testing.T) {
	l := "文章が続いていて、そのあとで targetWord というものについて説明している"
	phrases := []any{"文章が", "続いていて、", "そのあとで", " targetWord ", "というものに", "ついて", "説明している"}
	// The right side ends at the end of a phrase.
	if got, want := around(l, "targetWord", 36, cutsOf(l, phrases)), "…あとで targetWord というものに…"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
	if got, want := around(l, "targetWord", 36, nil), "…あとで targetWord というものについ…"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestPreviewLayout(t *testing.T) {
	dir, h := setup(t)
	path := filepath.Join(dir, "projects", "-work-mine", "mine.jsonl")
	line := "前置きの文章がここに長く続いていて、そのあとで targetWord というものについて説明している"
	write(t, path, jsonl(t,
		map[string]any{"type": "ai-title", "aiTitle": "とても長いタイトルの会話でプレビューの幅には収まらない"},
		msg("assistant", []any{map[string]any{"type": "text", "text": line}}),
	))
	var sent []string
	h.Funcs["luaeval"] = func(args ...any) (any, error) {
		if args[0] != layoutExpr {
			t.Errorf("got %v", args[0])
		}
		sent, _ = args[1].([]string)
		return map[string]any{"width": int64(30)}, nil
	}
	s := New(Params{ConfigDir: dir, RelatedOnly: true})
	g, _ := s.Gather(context.Background(), h, &cmp.Context{Input: "x"})
	i := slices.Index(words(g), "targetWord")
	if i < 0 {
		t.Fatalf("got %q", words(g))
	}
	p, err := s.(cmp.Previewer).Preview(context.Background(), h, cmp.DoneArgs{Item: g.Items[i]})
	if err != nil {
		t.Fatal(err)
	}
	if len(sent) != 2 || sent[1] != line {
		t.Errorf("sent %q", sent)
	}
	unescape := strings.NewReplacer(`\`, "", "**", "")
	for _, l := range p.Contents {
		if w := displayWidth(unescape.Replace(l)); w > 30 {
			t.Errorf("%q is %d cells wide", l, w)
		}
	}
	if !strings.Contains(p.Contents[2], "targetWord") {
		t.Errorf("got %q", p.Contents)
	}
	// An editor that cannot tell leaves the width as it was.
	h.Funcs["luaeval"] = func(...any) (any, error) { return nil, errors.New("no lua") }
	if w, _ := s.(*source).layout(context.Background(), h, []string{"x"}); w != previewWidth {
		t.Errorf("got %d", w)
	}
}
