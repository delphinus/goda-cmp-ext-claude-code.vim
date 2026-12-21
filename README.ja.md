# goda-cmp-ext-claude-code.vim

[English](README.md)

> [!NOTE]
> goda-cmp.vim 自体が開発の途中のため、それに合わせてこのプラグインの API も変わることがあります。

[goda-cmp.vim](https://github.com/Shougo/goda-cmp.vim) 用のソース。手元で動いている [Claude Code](https://claude.com/claude-code) の会話にある語 (発言・ツールの入力のコマンドやパス・ツールの結果) を補完する。

Claude Code は端末の代替スクリーンに描画するので、画面から流れた分はスクロールバックに残らない。端末のペインを読むソースでは、いま見えている分しか取れない。このソースはセッションの会話ログを読み、端末の機能は使わないので、kitty・WezTerm・tmux・Neovim のターミナルのどれでも同じように動く。

- 動いているセッションはすべて読む。エディタと関わりのあるセッションを先に並べる。Neovim のプロセスの祖先 (`Ctrl-G` でプロンプトの外部エディタとして開いた Neovim) と子孫 (claudecode.nvim や claude-code.nvim のように Neovim のターミナルで起動した Claude Code) がそれに当たる。別のペインのエディタは、`g:goda_cmp_claude_code_pids` で自分のセッションのプロセスを伝えられる (後述)。`$CLAUDE_PID` のセッションも同じく扱う。Claude Code が起動するプロセスにはこれが入っているので、Claude Code の環境を受け継いで別のペインに開いたエディタ (kitty の `launch --copy-env`) は、これで自分のセッションが分かる。残りは、新しく書かれたものから並べる。
- 会話ログは、文が十分に集まるまで末尾から遡って読む (`TextBytes`)。文を持たない行 (画像・API の要求の記録・添付) は数えずに飛ばすので、スクリーンショットだらけの会話ログでも最近の会話を拾える。あとから書き足された分は、末尾を読み直さずにその分だけ読み足す。エディタが起動してソースが作られた時点で、裏で会話ログを読み始める (`RelatedOnly` のときを除く)。プロンプトを書くために毎回起動するエディタ (`Ctrl-G` や editprompt) でも、打ち始める頃には読み終わっている。thinking は会話の画面にも出ないので読まない。
- 語は、英字か数字で始まる ASCII の英数字・`_`・`-` の連なり。[goda-cmp-ext-ripgrep.vim](https://github.com/delphinus/goda-cmp-ext-ripgrep.vim) と同じ。`Neovimの設定` から出る候補は文全体ではなく `Neovim` になる。
- プレビューには、Claude Code が付けた会話のタイトル、ディレクトリ・時刻・発言者 (自分・Claude・どのツールの入力か結果か) と、その語の前後の行を出す。前後の行は同じ発言 (同じツールの入力や結果) の中からだけ取る。長い行は語の周りだけを切り出す。pum.vim のプレビューウィンドウでは、同梱の Lua が treesitter で描き、マークアップ (`**` や ` ``` ` の行) を隠す。
- Neovim と pum.vim では、ウィンドウが狭くても各行が 1 行に収まるよう、プレビューのウィンドウの幅に合わせて行を切る。切るのは空白の位置か、[budoux.lua](https://github.com/delphinus/budoux.lua) が入っていれば、空白を入れずに書かれた文の文節の切れ目で、語の途中では切らない。それ以外の環境では 60 桁で切る。

## セッションの見つけ方

Claude Code のセッションは、動いているあいだ設定ディレクトリ (`$CLAUDE_CONFIG_DIR`、無ければ `~/.claude`) の下に `sessions/<pid>.json` を書き、そこにセッションの id と作業ディレクトリが入っている。会話ログは `projects/<プロジェクト>/<セッションの id>.jsonl`。このソースは、プロセスが生きているセッションだけを読む。

プロセスの親は、macOS では `sysctl`、Linux では `/proc/<pid>/stat` で OS から直接読む。ほかの Unix では `ps -o ppid= -p <pid>` (POSIX) を使い、結果を数秒のあいだ覚えておく。Windows ではセッションは読むが、エディタと関わりのあるものとしては扱わない。

どちらのファイルも Claude Code の公開された仕様ではないので、変わることがある。読めないときは何も返さない。

## インストール

プラグインマネージャで goda-cmp.vim と一緒に入れる。`g:goda#workspace` があれば (goda-pm.vim が設定する)、`goda#build()` は入れたプラグインで設定をビルドする。そうでなければ、設定の Go のモジュールに足す:

```sh
go get github.com/delphinus/goda-cmp-ext-claude-code.vim
```

macOS と Linux 以外の Unix では、`ps` が `$PATH` にあること (エディタと関わりのあるセッションを探すのに使う)。

## 設定

設定の `main.go` で:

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

| フィールド | 既定値 | 説明 |
|---|---|---|
| `ConfigDir` | `$CLAUDE_CONFIG_DIR`、無ければ `"~/.claude"` | Claude Code の設定ディレクトリ。 |
| `TextBytes` | `262144` (256 KiB) | 各会話ログから集める文の量。文を持たない行は数えない。 |
| `ScanBytes` | `33554432` (32 MiB) | `TextBytes` の文を集めるのに、会話ログを末尾から何バイトまで遡るか。1 MiB ずつ読むので、その単位で効く。 |
| `RelatedOnly` | `false` | エディタと関わりのあるセッションの語だけを出す。 |
| `ContextLines` | `2` | プレビューで、語の上下に出す行数 (同じ発言の中にある分だけ)。 |
| `RelatedScoreOffset` | `0` | エディタと関わりのあるセッションの語に足すスコア。全ソースの候補をまとめて並べ直す後段のフィルタが使う ([goda-cmp-ext-fuzzy.vim](https://github.com/delphinus/goda-cmp-ext-fuzzy.vim) の `sorterglobal` は UserData の `ScoreOffset()` を読む)。0 のままだと、一致の良さで並べ直したときにこのソースの中の順番は失われる。 |

### 別のペインのエディタのセッション

端末の別のペインで Claude Code と並べて動かすエディタは、Claude Code の祖先でも子孫でもない。`g:goda_cmp_claude_code_pids` に、セッションのプロセス (か、それが動いているシェル) の pid を入れると、それらとその子孫をエディタと関わりのあるものとして扱う。kitty なら:

```lua
local id = "12" -- Claude Code の kitty のウィンドウ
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

各候補の UserData の `claudecode.Data` に、セッションの名前とディレクトリ、会話ログのパス、語のある行がある。

## ソース "claude_files"

このパッケージには 2 つめのソース `claude_files` がある。`@` の後ろのパスを、Claude Code がそこで出すのと同じ候補で補完する。Neovim で書くプロンプト (`Ctrl-G` や別のペインのエディタ) でも、Claude Code と同じ `@` の補完が使える。

- Claude Code の設定 (設定ディレクトリの `settings.json`) の `fileSuggestion` のコマンドを、Claude Code と同じ形で呼ぶ。標準入力に入力を JSON で渡し、標準出力の 1 行を 1 つのパスとして、その順に並べる。`fileSuggestion` が無ければ何も返さない。Claude Code の内蔵のファイル検索は再現できないため。このためのコマンドに [claude-file-suggest](https://github.com/delphinus/claude-file-suggest) がある。
- プロンプトを書いているエディタでだけ出す。Claude Code のセッションが Neovim の祖先 (`Ctrl-G`) のとき、`$CLAUDE_PID` のとき、`g:goda_cmp_claude_code_pids` に挙げられているとき (またはその子孫のとき) がそれに当たる。Neovim のターミナルで起動したセッションは数えない。ほかのバッファの `@` は Claude Code に宛てたものではないため。`MemoryFiles` の名前のバッファ (`@パス` でファイルを読み込ませる `CLAUDE.md`) でも出す。Claude Code が `sessions/` の下にセッションのファイルを書くのは、起動して数秒経ってからになる。それまでも、`$CLAUDE_PID` か `g:goda_cmp_claude_code_pids` でプロセスを挙げているエディタは、プロンプトを書いているものとして扱い、コマンドは Neovim の作業ディレクトリで動かす。
- コマンドはセッションの作業ディレクトリで動かす。会話ログの最後のほうの行から読むので、`cd` や worktree で移ったあとの場所になる。まだメッセージを 1 通も送っていないセッションには会話ログが無いので、`sessions/` の下のファイルにある作業ディレクトリを使う。セッションが無ければ Neovim の作業ディレクトリで動かす。
- 空白を含むパスは `@"…"` の形で入れる。Claude Code はこれを 1 つのパスとして読む。
- UserData の `FileData` には、絶対パスとファイルがそこに置かれた時刻 (ctime) が入っている。時刻を出すメニューのため。

```go
b.AddSource(claudecode.NewFiles(claudecode.FilesParams{}))
b.PatchGlobal(cmp.Config{
	Sources: []string{"around", "buffer", "claude_files"},
	SourceOptions: map[string]cmp.SourceOption{
		// @ の後でだけ呼ぶ。候補はコマンドが絞り込んで並べたものなので、
		// matcher も sorter も掛けない。
		"claude_files": {
			ForceCompletionPattern: claudecode.FilesForceCompletionPattern,
			MinAutoCompleteLength:  new(1000),
			Matchers:               []string{},
			Sorters:                []string{},
		},
	},
})
```

| フィールド | 既定 | 説明 |
|---|---|---|
| `ConfigDir` | `$CLAUDE_CONFIG_DIR`、無ければ `"~/.claude"` | Claude Code の設定ディレクトリ。 |
| `MemoryFiles` | `CLAUDE.md`、`CLAUDE.local.md` | セッションが無くても出すバッファの名前。 |
| `Timeout` | 5 秒 | コマンドを待つ長さ。Claude Code が待つ長さと同じ。 |

`@` の後で補完するほかのソース (blink-cmp-git のメンションなど) があると、候補が一緒に出る。邪魔なら、プロンプトを書くエディタではそちらの起点から `@` を外す。

## ライセンス

MIT。LICENSE を参照。
