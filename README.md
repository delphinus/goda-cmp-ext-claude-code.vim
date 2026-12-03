# goda-cmp-ext-claude-code.vim

[日本語](README.ja.md)

> [!NOTE]
> goda-cmp.vim itself is under active development, so the API of this plugin
> may change to follow it.

A source for [goda-cmp.vim](https://github.com/Shougo/goda-cmp.vim) that
completes the words of the [Claude Code](https://claude.com/claude-code)
conversations running on your machine: the messages, the inputs of the tools
(commands, paths) and their results.

Claude Code draws on the alternate screen of the terminal, so what has
scrolled off is not in the scrollback. A source that reads the panes of the
terminal sees the visible part only. This source reads the transcripts of the
sessions instead, and uses no feature of a terminal: it works in kitty,
WezTerm, tmux or the terminal of Neovim alike.

- Every running session is read. Those related to the editor come first: an
  ancestor of the process of Neovim (Neovim opened as the external editor of
  the prompt with `Ctrl-G`) and a descendant of it (Claude Code started in
  the terminal of Neovim, as claudecode.nvim and claude-code.nvim do). An
  editor in another pane can name the processes of its sessions in
  `g:goda_cmp_claude_code_pids` (see below). So is the session in
  `$CLAUDE_PID`, which Claude Code sets for the processes it starts: an editor
  opened in another pane with the environment of Claude Code (kitty's
  `launch --copy-env`) finds its session with it. The others follow, the most
  recently written first.
- Each transcript is read from the end until enough text is found
  (`TextBytes`). Lines that carry no text (images, requests to the API,
  attachments) are skipped without being counted, so a transcript full of
  screenshots still gives its recent conversation. What is appended later is
  read and added, not the whole tail again. The transcripts are read in the
  background as soon as the source is made, when the editor starts (except
  with `RelatedOnly`): an editor started each time to write a prompt
  (`Ctrl-G`, editprompt) has read them by the time you type. Thinking is not read, as it is
  not shown in the conversation either.
- A word is a run of ASCII letters, digits, `_` and `-`, starting with a
  letter or a digit, as in
  [goda-cmp-ext-ripgrep.vim](https://github.com/delphinus/goda-cmp-ext-ripgrep.vim).
  The candidate from `Neovimの設定` is `Neovim`, not the whole sentence.
- The preview shows the title that Claude Code gives the conversation, the
  directory, when the word was said and by whom (you, Claude, or the input
  or the result of which tool), and the lines around the word. They are
  taken from the same message (the same input or result of a tool) only. A
  long line is cut around the word. In the preview window of pum.vim, the
  Lua bundled with the plugin draws it with treesitter and conceals the
  markup (`**` and the ` ``` ` lines).

## How the sessions are found

A running session of Claude Code writes `sessions/<pid>.json` under its
configuration directory (`$CLAUDE_CONFIG_DIR`, or `~/.claude`), with the id of
the session and its working directory. The transcript is
`projects/<project>/<session id>.jsonl`. The source reads the sessions whose
process is alive.

The parent of a process is read from the kernel: `sysctl` on macOS and
`/proc/<pid>/stat` on Linux. The other systems of Unix run
`ps -o ppid= -p <pid>` (POSIX), and keep the answer for a few seconds. On
Windows, the sessions are read, but none is related to the editor.

Neither file is a documented interface of Claude Code, and they may change.
When they cannot be read, the source answers nothing.

## Installation

Install it with your plugin manager next to goda-cmp.vim. With
`g:goda#workspace` (goda-pm.vim sets it), `goda#build()` builds your
configuration with the installed plugin. Otherwise, add it to the Go module of
your configuration:

```sh
go get github.com/delphinus/goda-cmp-ext-claude-code.vim
```

On a system of Unix other than macOS and Linux, `ps` must be in `$PATH` (to
find the sessions related to the editor).

## Configuration

In the `main.go` of your configuration:

```go
import (
	"github.com/Shougo/goda-cmp.vim/cmp"

	"github.com/delphinus/goda-cmp-ext-claude-code.vim/ext/source/claudecode"
)

func main() {
	b := cmp.New()
	// ...
	b.AddSource(claudecode.New(claudecode.Params{}))
	b.PatchGlobal(cmp.Config{
		Sources: []string{"around", "buffer", "claude_code"},
		SourceOptions: map[string]cmp.SourceOption{
			"claude_code": {MinAutoCompleteLength: new(3)},
		},
	})
	b.Main()
}
```

### Params

| Field | Default | Description |
|---|---|---|
| `ConfigDir` | `$CLAUDE_CONFIG_DIR`, or `"~/.claude"` | The configuration directory of Claude Code. |
| `TextBytes` | `262144` (256 KiB) | How much text is kept from each transcript. Lines with no text are not counted. |
| `ScanBytes` | `33554432` (32 MiB) | How far from the end a transcript is read to find `TextBytes` of the text, counted by reads of 1 MiB. |
| `RelatedOnly` | `false` | Offer the words of the sessions related to the editor only. |
| `ContextLines` | `2` | The lines shown above and below the word in the preview, within the same message. |
| `RelatedScoreOffset` | `0` | Added to the score of the words of the sessions related to the editor, by a post filter that sorts all the candidates together (`sorterglobal` of [goda-cmp-ext-fuzzy.vim](https://github.com/delphinus/goda-cmp-ext-fuzzy.vim) reads `ScoreOffset()` of the UserData). Without it, the order within this source is lost once the candidates are sorted by how well they match. |

### The sessions of an editor in another pane

An editor that runs beside Claude Code, in another pane of the terminal, is
neither an ancestor nor a descendant of it. Set the pids of the processes of
its sessions (or of the shells they run in) in `g:goda_cmp_claude_code_pids`:
they and their descendants are related to the editor. With kitty:

```lua
local id = "12" -- the kitty window of Claude Code
vim.system({ "kitten", "@", "ls", "--match", "id:" .. id }, { text = true }, function(r)
  local ok, os_windows = pcall(vim.json.decode, r.stdout or "")
  local w = ok and os_windows[1] and os_windows[1].tabs[1].windows[1]
  if w then
    vim.schedule(function()
      vim.g.goda_cmp_claude_code_pids = { w.pid }
    end)
  end
end)
```

`claudecode.Data` in the UserData of each candidate has the name and the
directory of the session, the path of the transcript and the line of the
word.

## License

MIT, see LICENSE.
