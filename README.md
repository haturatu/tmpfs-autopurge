# tmpfs-autopurge

tmpfs-autopurge は、Linux の一般ユーザーが起動したコマンドごとに一時ディレクトリを作り、終了後に隔離・削除する Go 製のデーモンです。Cobra CLI から回収の理由を確認できます。

**デーモンは既定で自動回収します。** 管理対象のコマンドが終了し、最終利用と終了の両方から 2 時間が経過すると、利用中でないことを確認して隔離します。隔離後、最短 15 分で再検査して削除します。直接起動した Claude Code が残した一時ファイルも、セッションが閉じていれば回収します。

## インストール

Linux 5.6 以降の `openat2`、マウントされた `/proc`、Go 1.25 以降、GNU Make、Git を使用します。ビルドからサービスの登録まで一般ユーザーで実行してください。root での実行は拒否されます。

```sh
git clone https://github.com/haturatu/tmpfs-autopurge.git
cd tmpfs-autopurge
make install
export PATH="$HOME/.local/bin:$PATH"
tmpfs-autopurge config init
tmpfs-autopurge status
```

必要に応じて `PATH` の設定をシェルの起動ファイルにも追加します。`config init` は既存ファイルを上書きしません。

`make install` は実行ファイルを `~/.local/bin` に、Bash、Zsh、Fish の補完スクリプトを `~/.local/share` 以下に配置します。更新時も同じコマンドを実行し、稼働中のサービスを再起動してください。インストール先を変える場合は `make install PREFIX=/opt/example` のように指定し、起動定義の実行ファイルのパスも合わせます。パッケージ作成時は `DESTDIR` で配置先のルートを指定できます。

アンインストールするには、先にサービスの自動起動を解除して停止し、インストール時と同じ変数を指定して `make uninstall` を実行します。設定とセッションの記録は残ります。

## Tab 補完

`make install` の後、シェルを開き直してください。`tmpfs-autopurge pu` に続けて Tab を押すと `purge` に補完できます。`run --` と `purge --provider` ではエージェント名、`explain`、`protect`、`unprotect`、`trash restore` ではセッション ID を補完できます。

- Bash では `bash-completion` を有効にします。現在のシェルですぐ使うには `source ~/.local/share/bash-completion/completions/tmpfs-autopurge` を実行します。
- Zsh では `~/.zshrc` の `compinit` より前に `fpath=("$HOME/.local/share/zsh/site-functions" $fpath)` を追加します。補完を初めて設定する場合は、その次の行に `autoload -Uz compinit && compinit` を追加します。
- Fish では自動で読み込まれない場合に `source ~/.local/share/fish/vendor_completions.d/tmpfs-autopurge.fish` を実行します。

## エージェントの起動

```sh
tmpfs-autopurge run -- claude
tmpfs-autopurge run -- codex
tmpfs-autopurge run -- opencode
```

`run` は `/tmp/tmpfs-autopurge-<UID>/<ID>` を権限 0700 で作成し、子プロセスの `TMPDIR`、`TMP`、`TEMP`、`CLAUDE_CODE_TMPDIR` に設定します。作業ディレクトリは変わりません。セッションの単位は起動したコマンドの寿命です。後日再開する会話で必要な成果物は作業ディレクトリに保存してください。

`/tmp` を直接指定するツールや既存サーバーが作ったファイルは、次の節の対象を除いて管理外です。`scan --all` は自分が所有する対象を読み取り専用で調べます。

## run を使わずに作られたファイルの回収

### Claude Code

`claude` を直接起動した場合も、閉じたセッションの次の項目を `/tmp/claude-<UID>` から回収します。

- `s/<ID>`（scratchpad）
- `<プロジェクト>/<セッション ID>`（バックグラウンドタスクの出力など）
- `cache-break-state-<セッション ID>.json`

`~/.claude/sessions` の記録と実行中のプロセスを照合し、どのプロセスも使っていないセッションを終了済みとみなします。猶予期間は、デーモンが終了を最初に検出した時点から数えます。猶予期間中に再開したセッションは対象から外れます。回収後に会話を再開しても scratchpad の中身は戻らないため、必要な成果物は作業ディレクトリに保存してください。

持ち主のセッションを特定できない項目は `UNKNOWN` として残します。記録と対応しない Claude のプロセスがある間は、Claude の項目を一切回収しません。この判定は Claude Code の内部形式に依存します。`CLAUDE_CONFIG_DIR` を変更している場合は、デーモンにも同じ値を設定してください。

### 名前で指定する項目

設定の `stale` に一致する `/tmp` 直下の項目は、`stale_grace` の間に変更も利用もなければ回収します。既定の対象は Bun の展開済みライブラリ、Codex に貼り付けた画像、Node.js のコンパイルキャッシュ、uv のロックファイル、Chromium のダウンロード用ディレクトリです。終了記録がないため、再生成できるものか不要だと分かっているものだけを指定してください。

### 放置された項目

上記以外でも、自分が所有する `/tmp` 直下の項目は `idle` の間に変更も利用もなければ回収します。既定は 24 時間です。Blender の自動保存など、アプリケーションの復旧用ファイルも対象になります。残したい場合は別の場所に移すか、`idle` を長くしてください。`idle = ""` で無効になります。`noatime` でマウントされた `/tmp` では、読み取りだけの利用は記録されません。

名前が `.` で始まる項目、`-<UID>` で終わる項目、空の項目は、常駐プロセスが使っている可能性があるため対象外です。

## 回収の確認

```sh
tmpfs-autopurge scan --all
tmpfs-autopurge sessions list --json
tmpfs-autopurge purge --dry-run
tmpfs-autopurge purge --provider codex --apply
tmpfs-autopurge trash list
```

手動の `purge` は既定でプレビューのみです。`purge --apply` はデーモンの設定にかかわらず 1 回だけ処理を実行します。隔離から削除には、保持期間を過ぎた後にもう一度処理が必要です。表示するサイズは割り当て済みバイト数です。

| 判定 | 動作 |
| --- | --- |
| LOCKED / IN_USE | ロックまたは参照があるため保護 |
| UNKNOWN / UNMANAGED | 終了記録がないか、持ち主が不明か、管理外のため保護 |
| BLOCKED / UNMANAGED_PARTIAL | 検査できない項目があるため保護。表示サイズは部分集計の場合あり |
| INCOMPLETE_PROC | 同じ UID のプロセスを十分に検査できないため保護 |
| GRACE | コマンド終了と最終利用の両方から猶予期間が過ぎるまで待機 |
| QUARANTINE | 次の適用時に同じファイルシステム内で隔離 |
| TRASH | 隔離期間中、または隔離後にアクセスされたため保持 |
| DELETE | 次の適用時に再検査して削除 |

一覧の 32 桁の ID を使って個別に操作できます。復元すると自動的に保護されます。

```sh
tmpfs-autopurge explain "$id"
tmpfs-autopurge protect "$id"
tmpfs-autopurge unprotect "$id"
tmpfs-autopurge trash restore "$id"
```

稼働中のセッションでは `touch "$TMPDIR/.autopurge-keep"` で保護できます。配下にこのファイル、複数のハードリンクを持つファイル、特殊ファイル、他の UID の項目があると回収を見送ります。シンボリックリンクはリンク自体だけを削除し、リンク先には触れません。

## ログイン時の自動起動

リポジトリのルートで、環境に合う方式を **1 つ** 選びます。各定義は [start-stop-daemon](start-stop-daemon/) にあります。サービスマネージャーがない場合は `tmpfs-autopurge daemon` をフォアグラウンドで起動できます。

### systemd

```sh
install -Dm644 start-stop-daemon/systemd/tmpfs-autopurge.service \
  "${XDG_CONFIG_HOME:-$HOME/.config}/systemd/user/tmpfs-autopurge.service"
systemctl --user daemon-reload
systemctl --user enable --now tmpfs-autopurge.service
systemctl --user status tmpfs-autopurge.service
```

解除には `systemctl --user disable --now tmpfs-autopurge.service` を使います。ログイン前からの起動が必要な場合は、ホストの設定で許可されていれば `loginctl enable-linger "$USER"` を実行します。これはユーザーマネージャー全体に影響します。

### OpenRC

ユーザーモードに対応した OpenRC と `XDG_RUNTIME_DIR` が必要です。

```sh
rcdir="${XDG_CONFIG_HOME:-$HOME/.config}/rc"
mkdir -p "$rcdir/runlevels/default"
install -Dm755 start-stop-daemon/openrc/tmpfs-autopurge "$rcdir/init.d/tmpfs-autopurge"
rc-update -U add tmpfs-autopurge default
rc-service -U tmpfs-autopurge start
rc-service -U tmpfs-autopurge status
```

ログイン時に [OpenRC のユーザーセッション](https://github.com/OpenRC/openrc/blob/master/user-guide.md#user-services) が起動する環境では以後自動起動します。PAM などで起動されない場合は、ログイン時に一度実行されるスクリプトに `openrc --user default` を追加します。このコマンドはユーザーの default ランレベル全体を起動します。

```sh
rc-service -U tmpfs-autopurge stop
rc-update -U del tmpfs-autopurge default
```

### runit

既存のユーザー用 `runsvdir` が監視するディレクトリに配置すると自動起動します。以下は `~/service` を監視する例です。

```sh
install -Dm755 start-stop-daemon/runit/run "$HOME/service/tmpfs-autopurge/run"
sv status "$HOME/service/tmpfs-autopurge"
```

監視プロセスがない場合は、ログイン時に一度だけ `runsvdir "$HOME/service" &` を実行するように設定してから状態を確認します。停止には `sv down "$HOME/service/tmpfs-autopurge"`、次回以降の起動抑止には `touch "$HOME/service/tmpfs-autopurge/down"` を使います。

### s6

ユーザーの `s6-svscan` が監視するディレクトリに配置します。

```sh
install -Dm755 start-stop-daemon/s6/run "$HOME/.local/s6/tmpfs-autopurge/run"
```

監視プロセスがない場合は、ログイン時に一度だけ `s6-svscan "$HOME/.local/s6" &` を実行するように設定します。既存の監視プロセスには `s6-svscanctl -a "$HOME/.local/s6"` で再走査を指示できます。

```sh
s6-svstat "$HOME/.local/s6/tmpfs-autopurge"
```

停止には `s6-svc -d "$HOME/.local/s6/tmpfs-autopurge"`、次回以降の起動抑止には `touch "$HOME/.local/s6/tmpfs-autopurge/down"` を使います。

### dinit

ユーザー用の dinit がログイン時に起動し、boot サービスに書き込み可能な `waits-for.d` が設定されている環境で実行します。

```sh
install -Dm644 start-stop-daemon/dinit/tmpfs-autopurge \
  "${XDG_CONFIG_HOME:-$HOME/.config}/dinit.d/tmpfs-autopurge"
dinitctl --user enable tmpfs-autopurge
dinitctl --user status tmpfs-autopurge
```

解除には `dinitctl --user disable tmpfs-autopurge` を使います。

### SysVinit と start-stop-daemon

`start-stop-daemon` とユーザー専用の `XDG_RUNTIME_DIR` が必要です。一般ユーザーのログイン時に起動できます。

```sh
install -Dm755 start-stop-daemon/sysvinit/tmpfs-autopurge "$HOME/.local/bin/tmpfs-autopurge-ctl"
tmpfs-autopurge-ctl start
tmpfs-autopurge-ctl status
```

ログイン時に一度読み込まれる `~/.profile` などに次の行を追加します。シェルが `~/.profile` を読み込まない環境ではデスクトップの自動起動設定を使います。

```sh
"$HOME/.local/bin/tmpfs-autopurge-ctl" start
```

停止には `tmpfs-autopurge-ctl stop` を使い、次回以降の自動起動を解除するには追加した行を取り除きます。

## 自動回収の設定

`tmpfs-autopurge config show` で設定を確認します。設定ファイルは `~/.config/tmpfs-autopurge/config.toml` です。`XDG_CONFIG_HOME` を指定した場合はその配下にあります。

```toml
apply = true
allow_partial_proc = false
ignore_proc = ["kwin_wayland", "polkit-kde-auth"]
grace = "2h"
quarantine = "15m"
high = 70
target = 55
stale = [".bun-*.so", ".bun-*.node", "codex-clipboard-*.png", "node-compile-cache", "uv-*.lock", "org.chromium.Chromium.chromium_chrome_url_fetcher_.*"]
stale_grace = "24h"
idle = "24h"
```

1. `tmpfs-autopurge scan` で対象を確認します。
2. 削除せずに確認する場合は、デーモンの起動前に `apply = false` を指定します。旧版で作成した設定の `apply = false` は更新後も有効です。自動回収を開始するには `apply = true` に変更します。
3. 選択したサービスを再起動します。例えば OpenRC では `rc-service -U tmpfs-autopurge restart` を実行します。
4. `tmpfs-autopurge status` で起動状態と設定ファイルの値を確認します。

通常は 5 分ごとに回収を判定します。使用率が 70% に達すると 55% 以下になるまで確認間隔を 30 秒に短縮し、85% 以上では 10 秒にします。使用率が高い場合も保持期間を守ります。隔離だけでは空き容量は増えません。

### 作業中のセッション以外をすぐに削除する

`/tmp` の空きが足りず猶予期間を待てない場合は、`grace` と `quarantine` を一時的に最小値の `1m` へ短縮します。以下は設定ファイルがない場合の例です。既存の設定ファイルがある場合は上書きせず、この 2 つの値だけを変更してください。

```sh
mkdir -p ~/.config/tmpfs-autopurge
printf 'grace = "1m"\nquarantine = "1m"\n' > ~/.config/tmpfs-autopurge/config.toml
rc-service -U tmpfs-autopurge restart
```

閉じた Claude セッションと、`run` で起動して終了したコマンドの一時ファイルが数分で削除されます。起動中のセッションや利用中のファイルは削除されません。`stale` と `idle` の対象には、引き続きそれぞれの期間が適用されます。

削除したファイルは元に戻せません。実行前に `tmpfs-autopurge scan` で対象を確認し、残すものは `tmpfs-autopurge protect "$id"` で保護してください。

空きができたら、作成した設定ファイルを削除して既定の期間に戻します。既存の設定を変更した場合は、元の値に戻してください。

```sh
rm ~/.config/tmpfs-autopurge/config.toml
rc-service -U tmpfs-autopurge restart
```

OpenRC 以外では、`rc-service` の行を使用しているサービスの再起動コマンドに置き換えます。

## 安全上の制約

- `run` の終了記録と継承可能なロックを使用します。ラッパーが異常終了して記録が残らなかったセッションは保護されます。
- `/proc` の cwd、exe、fd、maps、一時ディレクトリの環境変数を調べます。デスクトップの一部プロセスで読み取りを拒否されると、既定では回収が止まります。常に読み取れないと分かっているプロセスは、`/proc/<PID>/comm` の名前（最大 15 文字）を `ignore_proc` に指定すると除外できます。既定では KDE の 2 つを除外します。除外したプロセスの参照は検出できません。`allow_partial_proc = true` は読めないプロセスの参照を見落とす危険があります。
- 同じ UID のプロセスによる並行変更や、後からパスを開き直す処理を完全には検知できません。バックグラウンド処理が残る用途では明示的に保護してください。
- 状態は `${XDG_STATE_HOME:-$HOME/.local/state}/tmpfs-autopurge` に保存します。CLI とサービスで同じ環境を使ってください。OS の一時ファイル削除機能は別に動作します。
- 実行時にネットワーク接続や特権サービスは不要です。標準出力に情報、標準エラー出力に警告とエラーを出します。

## テスト

```sh
make test
make vet
```

テストは専用の一時ディレクトリを使います。
