# goda-cmp-ext-claude-code.vim

[English](README.md)

> [!NOTE]
> goda-cmp.vim 自体が開発の途中のため、それに合わせてこのプラグインの API も変わることがあります。

[goda-cmp.vim](https://github.com/Shougo/goda-cmp.vim) 用のソース。手元で動いている [Claude Code](https://claude.com/claude-code) の会話にある語 (発言・ツールの入力のコマンドやパス・ツールの結果) を補完する。

Claude Code は端末の代替スクリーンに描画するので、画面から流れた分はスクロールバックに残らない。端末のペインを読むソースでは、いま見えている分しか取れない。このソースはセッションの会話ログを読み、端末の機能は使わないので、kitty・WezTerm・tmux・Neovim のターミナルのどれでも同じように動く。

- 動いているセッションはすべて読む。エディタと関わりのあるセッションを先に並べる。Neovim のプロセスの祖先 (`Ctrl-G` でプロンプトの外部エディタとして開いた Neovim) と子孫 (claudecode.nvim や claude-code.nvim のように Neovim のターミナルで起動した Claude Code) がそれに当たる。残りは、新しく書かれたものから並べる。
- 会話ログは末尾だけを読み (`TailBytes`)、取り出した語は会話ログが変わるまで使い回す。thinking は会話の画面にも出ないので読まない。
- 語は、英字か数字で始まる ASCII の英数字・`_`・`-` の連なり。[goda-cmp-ext-ripgrep.vim](https://github.com/delphinus/goda-cmp-ext-ripgrep.vim) と同じ。`Neovimの設定` から出る候補は文全体ではなく `Neovim` になる。
- プレビューには、その語の前後の行を、セッションの名前とディレクトリと一緒に出す。

## セッションの見つけ方

Claude Code のセッションは、動いているあいだ設定ディレクトリ (`$CLAUDE_CONFIG_DIR`、無ければ `~/.claude`) の下に `sessions/<pid>.json` を書き、そこにセッションの id と作業ディレクトリが入っている。会話ログは `projects/<プロジェクト>/<セッションの id>.jsonl`。このソースは、プロセスが生きているセッションだけを読む。

どちらのファイルも Claude Code の公開された仕様ではないので、変わることがある。読めないときは何も返さない。

## インストール

プラグインマネージャで goda-cmp.vim と一緒に入れる。`g:goda#workspace` があれば (goda-pm.vim が設定する)、`goda#build()` は入れたプラグインで設定をビルドする。そうでなければ、設定の Go のモジュールに足す:

```sh
go get github.com/delphinus/goda-cmp-ext-claude-code.vim
```

`ps` が `$PATH` にあること (エディタと関わりのあるセッションを探すのに使う)。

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
| `TailBytes` | `524288` (512 KiB) | 各会話ログを末尾から何バイト読むか。 |
| `RelatedOnly` | `false` | エディタと関わりのあるセッションの語だけを出す。 |
| `ContextLines` | `2` | プレビューで、語の上下に出す行数。 |

各候補の UserData の `claudecode.Data` に、セッションの名前とディレクトリ、会話ログのパス、語のある行がある。

## ライセンス

MIT。LICENSE を参照。
