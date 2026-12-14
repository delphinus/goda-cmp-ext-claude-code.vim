package claudecode

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Shougo/goda-cmp.vim/cmp"
	"github.com/Shougo/goda-cmp.vim/cmp/cmptest"
)

func TestQuery(t *testing.T) {
	for _, tc := range []struct {
		input string
		start int
		q     string
		ok    bool
	}{
		{"@", 1, "", true},
		{"@dl/pdf", 1, "dl/pdf", true},
		{"see @src/", 5, "src/", true},
		{"a\t@x", 3, "x", true},
		{"foo@bar", 0, "", false}, // an e-mail address
		{"@dl/ done", 0, "", false},
	} {
		start, q, ok := query(tc.input)
		if start != tc.start || q != tc.q || ok != tc.ok {
			t.Errorf("query(%q) = %d, %q, %v; want %d, %q, %v", tc.input, start, q, ok, tc.start, tc.q, tc.ok)
		}
	}
}

func TestLastCwd(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	write(t, path, jsonl(t,
		map[string]any{"type": "user", "cwd": "/work/first"},
		map[string]any{"type": "user", "cwd": "/work/worktree"},
		map[string]any{"type": "file-history-snapshot"},
	))
	if got := lastCwd(path); got != "/work/worktree" {
		t.Errorf("lastCwd = %q", got)
	}
}

func TestFileItem(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a b.txt"), "")
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	it := fileItem("a b.txt", "a", dir)
	d, _ := it.UserData.(FileData)
	if it.Word != `"a b.txt"` || it.Abbr != "a b.txt" || it.FilterText != "a" || d.Full != filepath.Join(dir, "a b.txt") || d.Time.IsZero() {
		t.Errorf("file: %+v %+v", it, d)
	}
	if it := fileItem("sub/", "s", dir); it.Word != "sub/" || it.Kind != "Folder" {
		t.Errorf("dir: %+v", it)
	}
	if d, _ := fileItem("gone.txt", "g", dir).UserData.(FileData); d.Full != "" {
		t.Errorf("missing: %+v", d)
	}
}

// filesSetup writes settings with a fileSuggestion command that prints the
// query, the directory and a fixed path, so that the test sees what the
// command got.
func filesSetup(t *testing.T, dir string) {
	t.Helper()
	cmd := `read -r j; printf '%s\n' "$j" | sed 's/.*"cwd":"\([^"]*\)".*/\1/'; printf 'fixed.txt\n'`
	write(t, filepath.Join(dir, "settings.json"), string(must(json.Marshal(map[string]any{
		"fileSuggestion": map[string]any{"type": "command", "command": cmd},
	}))))
}

func TestFilesGather(t *testing.T) {
	t.Setenv("CLAUDE_PID", "") // the tests may run in Claude Code
	dir, host := setup(t)
	filesSetup(t, dir)
	// The session of the test process, named as an editor in another pane
	// names it, has moved to a worktree.
	worktree := t.TempDir()
	mine := filepath.Join(dir, "projects", notAlnum.ReplaceAllString("/work/mine", "-"), "mine.jsonl")
	write(t, mine, jsonl(t, map[string]any{"type": "user", "cwd": "/work/mine"}, map[string]any{"type": "user", "cwd": worktree}))
	h := pidsHost{host, []any{int64(os.Getpid())}}
	s := NewFiles(FilesParams{ConfigDir: dir})
	ctx := context.Background()
	c := &cmp.Context{Input: "see @fi"}
	if got := s.(*filesSource).CompletePosition(ctx, h, c); got != len("see @") {
		t.Errorf("CompletePosition = %d", got)
	}
	g, err := s.Gather(ctx, h, c)
	if err != nil {
		t.Fatal(err)
	}
	if g.Start != len("see @") || !g.Incomplete {
		t.Errorf("start %d, incomplete %v", g.Start, g.Incomplete)
	}
	// The command ran in the last directory of the session.
	if got := words(g); !slices.Equal(got, []string{worktree, "fixed.txt"}) {
		t.Errorf("words = %v", got)
	}
}

// A session that has sent no message yet has no transcript, and the
// source answers for it in the directory of the session.
func TestFilesNewSession(t *testing.T) {
	t.Setenv("CLAUDE_PID", "")
	dir := t.TempDir()
	filesSetup(t, dir)
	cwd := t.TempDir()
	write(t, filepath.Join(dir, "sessions", "new.json"), string(must(json.Marshal(map[string]any{
		"pid": os.Getpid(), "sessionId": "new", "cwd": cwd,
	}))))
	h := pidsHost{&cmptest.Host{Funcs: map[string]func(...any) (any, error){
		"getpid": func(...any) (any, error) { return int64(1 << 22), nil },
	}}, []any{int64(os.Getpid())}}
	s := NewFiles(FilesParams{ConfigDir: dir})
	c := &cmp.Context{Input: "@"}
	if got := s.(*filesSource).CompletePosition(context.Background(), h, c); got != len("@") {
		t.Fatalf("CompletePosition = %d", got)
	}
	g, err := s.Gather(context.Background(), h, c)
	if err != nil {
		t.Fatal(err)
	}
	if got := words(g); !slices.Equal(got, []string{cwd, "fixed.txt"}) {
		t.Errorf("words = %v", got)
	}
}

// Without a session of a prompt, the source answers in CLAUDE.md only.
func TestFilesMemoryFiles(t *testing.T) {
	t.Setenv("CLAUDE_PID", "")
	dir := t.TempDir()
	filesSetup(t, dir)
	cwd := t.TempDir()
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"/repo/CLAUDE.md", true},
		{"CLAUDE.local.md", true},
		{"/repo/main.go", false},
	} {
		h := &cmptest.Host{Funcs: map[string]func(...any) (any, error){
			"getpid":  func(...any) (any, error) { return int64(1 << 22), nil },
			"bufname": func(...any) (any, error) { return tc.name, nil },
			"getcwd":  func(...any) (any, error) { return cwd, nil },
		}}
		s := NewFiles(FilesParams{ConfigDir: dir})
		c := &cmp.Context{Input: "@"}
		got := s.(*filesSource).CompletePosition(context.Background(), h, c) >= 0
		if got != tc.want {
			t.Errorf("%s: answers %v; want %v", tc.name, got, tc.want)
		}
		if tc.want {
			g, err := s.Gather(context.Background(), h, c)
			if err != nil {
				t.Fatal(err)
			}
			if got := words(g); !slices.Equal(got, []string{cwd, "fixed.txt"}) {
				t.Errorf("%s: words = %v", tc.name, got)
			}
		}
	}
}

// A session started in the terminal of the editor (a descendant of it) does
// not make the source answer.
func TestPromptSessionSkipsDescendants(t *testing.T) {
	t.Setenv("CLAUDE_PID", "")
	dir := t.TempDir()
	write(t, filepath.Join(dir, "sessions", "child.json"), string(must(json.Marshal(map[string]any{
		"pid": os.Getpid(), "sessionId": "child", "cwd": "/work/child",
	}))))
	write(t, filepath.Join(dir, "projects", notAlnum.ReplaceAllString("/work/child", "-"), "child.jsonl"), jsonl(t, msg("user", "hi")))
	h := &cmptest.Host{Funcs: map[string]func(...any) (any, error){
		// The editor is the parent of the test: the session is its child.
		"getpid": func(...any) (any, error) { return int64(os.Getppid()), nil },
	}}
	s := NewFiles(FilesParams{ConfigDir: dir}).(*filesSource)
	if ss, named := s.promptSession(context.Background(), h); ss != nil || named {
		t.Errorf("promptSession = %+v, %v; want nil, false", ss, named)
	}
	// Named in g:goda_cmp_claude_code_pids, it counts.
	s = NewFiles(FilesParams{ConfigDir: dir}).(*filesSource)
	if ss, named := s.promptSession(context.Background(), pidsHost{h, []any{int64(os.Getpid())}}); ss == nil || ss.id != "child" || !named {
		t.Errorf("with the pid named: %+v, %v", ss, named)
	}
}

// Claude Code writes the file of a session a few seconds after it starts,
// and the editor may be opened with it. Until then, the source answers in
// the directory of the editor when the editor names the process of the
// session, and it finds the session as soon as the file is written.
func TestFilesBeforeSessionFile(t *testing.T) {
	t.Setenv("CLAUDE_PID", "")
	dir := t.TempDir()
	filesSetup(t, dir)
	editorCwd, sessionCwd := t.TempDir(), t.TempDir()
	h := pidsHost{&cmptest.Host{Funcs: map[string]func(...any) (any, error){
		"getpid":  func(...any) (any, error) { return int64(1 << 22), nil },
		"bufname": func(...any) (any, error) { return "/tmp/prompt.md", nil },
		"getcwd":  func(...any) (any, error) { return editorCwd, nil },
	}}, []any{int64(os.Getpid())}}
	s := NewFiles(FilesParams{ConfigDir: dir})
	ctx := context.Background()
	c := &cmp.Context{Input: "@"}
	gather := func() []string {
		t.Helper()
		if got := s.(*filesSource).CompletePosition(ctx, h, c); got != len("@") {
			t.Fatalf("CompletePosition = %d", got)
		}
		g, err := s.Gather(ctx, h, c)
		if err != nil {
			t.Fatal(err)
		}
		return words(g)
	}
	if got := gather(); !slices.Equal(got, []string{editorCwd, "fixed.txt"}) {
		t.Errorf("before the file: words = %v", got)
	}
	write(t, filepath.Join(dir, "sessions", "new.json"), string(must(json.Marshal(map[string]any{
		"pid": os.Getpid(), "sessionId": "new", "cwd": sessionCwd,
	}))))
	// Right after, within promptCacheTime.
	if got := gather(); !slices.Equal(got, []string{sessionCwd, "fixed.txt"}) {
		t.Errorf("after the file: words = %v", got)
	}
}

func TestFileSuggestionCommand(t *testing.T) {
	dir := t.TempDir()
	if got := fileSuggestionCommand(dir); got != "" {
		t.Errorf("no settings: %q", got)
	}
	write(t, filepath.Join(dir, "settings.json"), `{"fileSuggestion":{"type":"command","command":"x --y"}}`)
	if got := fileSuggestionCommand(dir); got != "x --y" {
		t.Errorf("command: %q", got)
	}
}
