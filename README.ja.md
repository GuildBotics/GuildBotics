<h1>GuildBotics</h1>

[English](https://github.com/GuildBotics/GuildBotics/blob/main/README.md) • [日本語](https://github.com/GuildBotics/GuildBotics/blob/main/README.ja.md)

GuildBotics は、Claude Code・Codex・Grok Build などの AI CLI ツールを、開発チームのメンバーとして働かせるツールです。各メンバーには固有の名前、アカウント、役割、記憶があります。調査・実装・判断は AI CLI ツールが行い、メンバーとしての外部操作（コミット、PR、コメント、チャットへの投稿、記憶の保存）はすべて専用の CLI（`guildbotics member`）を通して実行・記録されます。

GuildBotics はリポジトリ・PR・CI・チケットを持つコードホストを内蔵しています。GitHub の代わりに使うことも、GitHub のリポジトリに追従させて仕上がった PR だけを GitHub に出すこともできます。同じメンバーと2つの方法で仕事ができます。いま開いているリポジトリで AI CLI のセッションにメンバーを呼んで**一緒に作業する**方法と、チケットや Slack のメッセージで**任せて** PR や返信まで進めてもらう方法です。

## 重要な注意（免責事項）

- 本ソフトウェアはアルファ版です。今後、破壊的な非互換を伴う変更が行われる可能性が非常に高く、動作不具合も頻繁に発生することが想定されるため、実運用環境での利用は推奨しません。
- 本ソフトウェアの動作不具合やそれによって生じた損害について、作者および配布者は一切の責任を負いません。特に、AIエージェントの誤動作や暴走により、利用中のシステムや外部サービスに対する致命的な破壊、データ損失、秘密データ漏洩が発生する可能性があります。使用は自己責任で行い、隔離されたテスト環境で検証してください。

## 必要なもの

- Hub（GuildBotics とメンバーが動くマシン）: KVM と systemd のユーザーサービスが使える Linux、または Apple Silicon の Mac。どちらも Git、`go.mod` の版以上の Go（`scripts/hub-server.sh` のビルドに使います）、Node.js 24 と npm。
- OpenAI・Anthropic・Google Gemini のいずれかの API キーと、Codex・Claude Code・Grok Build のいずれかのアカウント。
- 他のマシン（Windows・Linux・macOS）に必要なのは OpenSSH クライアントだけです。Hub が Linux なら OpenSSH サーバー、macOS ならリモートログインを有効にします。

## はじめる

Hub で次を実行します。

```sh
git clone https://github.com/GuildBotics/GuildBotics.git
cd GuildBotics
npm ci && npm run build --workspace desktop
scripts/go-build.sh --embed-runtime -o target/go/guildbotics ./go/cmd/guildbotics
target/go/guildbotics install
"$HOME/.guildbotics/bin/guildbotics" server start
```

別のターミナルで `"$HOME/.guildbotics/bin/guildbotics" open` を実行すると、60秒で切れるリンクでブラウザに画面（`http://127.0.0.1:7878`）が開きます。Linux ではユーザーサービスからロック解除済みの Secret Service のキーリングを利用できるようにします。macOS では初回起動時にキーチェーンの `GuildBotics` へのアクセスを**常に許可**にします。

**はじめに**の画面で:

1. **ワークスペース**: プロジェクトの GuildBotics の設定を置くフォルダです。リポジトリの外に置きます（例: `~/repos/myproject` に対して `~/teams/myproject`）。
2. **LLM・AI CLI ツール**: 既定の LLM と AI CLI ツールを選び、LLM の API キーを入れます。
3. **エージェント実行環境**: **ビルド**を押し、AI CLI ツールに**ログイン**します。
4. **メンバー**: メンバーを1人以上追加します。
5. **初期設定を作成**を押し、**設定 → 検証 → 設定を検証**を実行します。**コマンド編集**で `translate` を実行すると、LLM の答えを確かめられます。

Hub を常駐させて自動で更新させる場合は、下の方法で clone の AI CLI に `scripts/hub-server.sh install` と `auto-install` の準備を頼みます。自動更新専用の clone を用意します。Linux では導入時に lingering が有効になり、OS の起動時にサービスが立ち上がります。macOS では Apple Development の署名用の証明書も必要です。

## 他のマシンから使う

1. そのマシンの公開鍵（`ssh-keygen -t ed25519` で作れます）を Hub の `~/.ssh/authorized_keys` に加えます。
2. 一度 `ssh <Hub>` で接続し、Hub で `ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub` が示す指紋と比べてからホスト鍵を受け入れます。
3. このリポジトリの `scripts/hub-forward.sh`（macOS・Linux）か `scripts/hub-forward.ps1`（Windows）を取得し、ポートの転送を常駐させます。
   - `sh hub-forward.sh install --hub <Hub> --port 7878`。Linux で ssh-agent 経由の鍵を使う場合は `--agent-socket <エージェントのソケットの固定の絶対パス>` を付けます。
   - `powershell -ExecutionPolicy Bypass -File hub-forward.ps1 -Action install -Hub <Hub> -Port 7878`
4. `ssh <Hub> '~/.guildbotics/bin/guildbotics open --print'` が表示するリンクをブラウザで開きます。
5. CLI を使う場合は、**設定 → このマシン**からクライアントをダウンロードして `install` を実行し、`guildbotics connect` を実行してブラウザで許可します。クライアントは Hub の版へ自動で更新されます。
   Apple Silicon の Mac では **macOS（Apple Silicon）版**を選び、ダウンロード先で `chmod +x guildbotics`、`./guildbotics install` の順に実行します。macOS が初回の起動をブロックした場合は、`guildbotics` が自分の Hub からダウンロードしたファイルであることを確認してください。確認できた場合のみ、**システム設定 → プライバシーとセキュリティ**で `guildbotics` の「このまま開く」を選び、`./guildbotics install` を再実行します。接続前に `~/.local/bin` が PATH に含まれていることを確認してください。member の CLI と `install` が登録する Git ヘルパーは、`/usr/bin/security` を通じて macOS のキーチェーンを使います。
6. Windows・Linux で CI のランナーにする場合は `guildbotics runner join` を実行し、ブラウザでランナーを承認します。

## AI CLI に頼む

ほかのこと（Slack、定期実行、独自のコマンド、GitHub、設定ファイル、秘密の値、トラブル対応）は、このリポジトリのコード・画面・スキルを読んだ AI CLI ツールが答えます。

- **開く場所**: 設定・運用・質問は、Hub と同じコミットの GuildBotics の clone のルートで開きます。自動更新が使う clone では開きません。メンバーとして作業させるときは、自分のプロジェクトのリポジトリで開きます（`install` が `guildbotics` スキルを入れています）。
- **頼み方**: 目的を伝え、根拠のファイルを添えた手順を求めます。Hub を変える操作（install、update、recover、restart）は提案させ、自分で実行します。API キーやトークンは画面か `guildbotics secrets set` で入れ、会話には貼りません。

頼み方の例:

- 「GuildBotics のメンバー alice として、失敗しているテストを直して、alice としてコミットと push をして」
- 「自分のプロジェクトを GuildBotics のコードホストに置いて、着手可のチケットを alice に PR まで進めてもらうにはどうすればいい？」
- 「alice の Slack を設定して、イベントを受け取れているかの確かめ方も教えて」
- 「平日の 9:00 に alice に依存関係のアラートを確認させて #dev に投稿したい。必要な GitHub の権限とネットワークの設定は？」
- 「前日にマージされた PR をまとめる独自コマンドを作って。置き場所、届く範囲、実行方法も教えて」
- 「acme/demo を GitHub の owner/name に追従させたい。メンバーごとに必要なアカウントと権限は？」
- 「画面がつながらない／AI CLI の turn が始まらない。状態・診断・ログを調べて直し方を教えて。Hub は変えないで」

エージェントが見落としやすい点:

- チケットの作業と `guildbotics member git` は、コードホストのリポジトリが対象です。**設定 → リポジトリ**でリポジトリを作り、手元のチェックアウトの `origin` をそのリポジトリの**クローンURL** にします。
- コマンドは Hub またはランナーの隔離環境で、実行ごとの専用ディレクトリから始まります。端末の作業コピーや環境変数は渡されません。画面で選択した入力ファイルは読み取り専用です。ネットワークはワークスペースの `intelligences/agent_environment.yml` で許可した範囲で使えます。
- GitHub に追従させる場合、PR を作る各メンバーにそれぞれの GitHub のアカウントが必要です。依存関係のアラートには Dependabot alerts の読み取り権限が必要です。

## ライセンス

[LICENSE](LICENSE) を参照してください。
