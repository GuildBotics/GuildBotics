<h1>GuildBotics</h1>

[English](https://github.com/GuildBotics/GuildBotics/blob/main/README.md) • [日本語](https://github.com/GuildBotics/GuildBotics/blob/main/README.ja.md)

GuildBotics は、Claude Code・Codex・Grok Build などの AI CLI ツールを、開発チームのメンバーとして働かせるツールです。各メンバーには固有の名前、アカウント、役割、記憶があります。調査・実装・判断は AI CLI ツールが行い、メンバーとしての外部操作（コミット、PR、コメント、チャットへの投稿、記憶の保存）はすべて専用の CLI（`guildbotics member`）を通して実行・記録されます。

GuildBotics はリポジトリ・PR・CI・チケットを持つコードホストを内蔵しています。GitHub の代わりに使うことも、GitHub のリポジトリに追従させて仕上がった PR だけを GitHub に出すこともできます。同じメンバーと2つの方法で仕事ができます。いま開いているリポジトリで AI CLI のセッションにメンバーを呼んで**一緒に作業する**方法と、チケットや Slack のメッセージで**任せて** PR や返信まで進めてもらう方法です。

## 重要な注意（免責事項）

- 本ソフトウェアはアルファ版です。今後、破壊的な非互換を伴う変更が行われる可能性が非常に高く、動作不具合も頻繁に発生することが想定されるため、実運用環境での利用は推奨しません。
- 本ソフトウェアの動作不具合やそれによって生じた損害について、作者および配布者は一切の責任を負いません。特に、AIエージェントの誤動作や暴走により、利用中のシステムや外部サービスに対する致命的な破壊、データ損失、秘密データ漏洩が発生する可能性があります。使用は自己責任で行い、隔離されたテスト環境で検証してください。

## 必要なもの

- Hub（GuildBotics とメンバーが動くマシン）: KVM と systemd のユーザーサービスが使える Linux、macOS 14 以降の Apple Silicon の Mac、またはハードウェア仮想化と Windows ハイパーバイザー プラットフォームが有効な Windows 11（x86_64）。ビルドには Git（Windows は Git Bash を含む Git for Windows）、Node.js 24 と npm、`go.mod` の版以上の Go、C コンパイラ（Linux は gcc、Mac は Xcode の Command Line Tools、Windows は MinGW-w64 gcc）が必要です。
- OpenAI・Anthropic・Google Gemini のいずれかの API キーと、Claude Code・Codex・Grok Build のいずれかのアカウント。選ぶ前に「[AI CLI ツールとご自身の契約](#ai-cli-ツールとご自身の契約)」をお読みください。
- 他のマシン（Windows・Linux・macOS）に必要なのは OpenSSH クライアントだけです。Windows では「オプション機能」で Windows 標準の OpenSSH クライアントを有効にしてください。Mac の機種と macOS の版の条件は Hub と同じです。そのマシンに入れるクライアントは、オーナーが選んだ OS の分だけ Hub が作ります。専用のイメージの隔離環境で作るときは、初回の取得に数分かかり、約 5 GB の空きを使います。Hub が Mac なら、macOS 用は隔離環境を使わずに作ります。Hub が Linux なら OpenSSH サーバー、macOS ならリモートログインを有効にします。
- Windows では、Hub と他のマシンのどちらも、先に**スマート アプリ コントロール**をオフにしてください。GuildBotics は手元でビルドするため署名がなく、オンのままだと Windows に起動を止められることがあります。個別に許可する方法はありません。「評価モード」でも、Windows が後から自動でオンにすることがあるのでオフにします。設定は **Windows セキュリティ → アプリ & ブラウザー コントロール → スマート アプリ コントロールの設定**にあります。オフにすると、署名も評判もないアプリを止める保護がそのマシン全体でなくなります。オンに戻せる条件は、先に [Microsoft の説明](https://support.microsoft.com/ja-jp/windows/smart-app-control-frequently-asked-questions-285ea03d-fa88-4d56-882e-6698afdb7003)で確認してください。
- Windows 11 Pro x64 で稼働中の Hub で他のマシンを受け付けるには、Windows 標準の OpenSSH サーバー、64 ビット版 Windows PowerShell、`go.mod` に指定した版の Go が必要です。サーバーは受け付けの設定時に追加できます。接続元から SSH（TCP 22）に届くことをファイアウォールで確認し、Hub のポートはループバックだけで待ち受けます。

作業中のメンバーにチャットで指示を届けるには、「エージェント実行環境」の同時実行数を、全マシンの**合計で 2 以上**にすることをおすすめします。進行中の作業とチャットへの対応がそれぞれ 1 枠を使うためです。Hub でもエージェント実行環境が有効なら、合計に含めます。該当するマシンが 1 台なら、CPU とメモリに余裕があることを確認し、**設定 → マシン**でそのマシンの行を開き、「エージェント実行環境」の「同時実行数」を 2 以上にします。CI ジョブの枠は「CI 実行環境」の「同時実行数」で別に設定します。メモリは共有するので、同時に動かす CI ジョブの分も空けておきます。

## AI CLI ツールとご自身の契約

GuildBotics は、利用者が管理する環境で作業を自動化するオープンソースソフトウェアです。AI CLI ツール本体を同梱せず、提供元のサービスを再販せず、導入や利用に伴う手数料や報酬を受け取りません。どのツールを使うかは利用者が選び、提供元との契約と費用の負担は利用者または所属組織が行います。GuildBotics でツールを選んでも、提供元の規約に同意したことにはなりません。

- **使ってよいかどうかは、ツールと、だれが実行を始めるかによって変わります。** ほかの人も書き込むチャンネルを自分で設定した予約でまとめることと、投稿した人がだれでも自分の契約枠で実行を始められることは別です。後者は自分のアカウントを他人に使わせることになり、提供元の規約で禁止されています。チャットの投稿で AI CLI ツールの実行を始められるのは、Hub に 1 人だけ登録できる人間のメンバー（ご自身）と、AI メンバーだけです。オーナーやメンバーの役割も、自分だけが使うマシンに付けてください。
- **ツールごとに残るリスクを確認して、使うかどうかをご自身で決めてください。** Codex と Grok Build は、Hub がログインを保存・中継します。この方式を認めるかどうかは、公開規約だけでは判断しきれません。Claude Code は、ほかのソフトウェアから無人の実行に契約プランを使ってよいかが、公開規約だけでは判断しきれません。使い始めたツールは、ご自身の依頼のほか、ご自身が設定した予約と巡回、ほかの人の投稿を読む作業でも動きます。ほかの人の投稿だけでは動きません。
- **Claude Code には、動かすマシンごとにご自身でログインします。** Anthropic の規約は、ほかの製品が Claude.ai のログインを保存・中継することを禁じているため、Hub はログインを預かりません。メンバーが Claude Code で作業するのは、選んでログインしたマシンだけです。同じイメージと通信・DNS 設定の作業は、マシンの「同時実行数」と空き容量の範囲で同時に動きます。並行する作業が増えると、契約の利用枠も早く減ります。そのマシンの端末で `guildbotics environment login claude --local` を実行してください。
- **実行にはご自身の契約枠を使い、契約によっては追加料金がかかります。** 利用量と上限は提供元で確認してください。GuildBotics に登録する LLM の API キーは別の契約です。

設定画面の各ツールにある**条件を確認して選ぶ**で、料金、ログイン情報の保存先、送信する内容と、使い方ごとの判断と根拠、はっきりしない点を確認できます。見送る場合は選ばないままにし、やめる場合はマシンの選択をすべて外して保存します。導入の前でも、Hub で `guildbotics environment terms codex`（または `claude`、`grok`）を実行すると同じ内容を読めます。

## はじめる

[正式版のページ](https://github.com/GuildBotics/GuildBotics/releases/latest)から `stable/` で始まるタグ名をコピーします。まだ正式版がない場合は公開をお待ちください。自動更新専用の clone を用意し、下の `stable/...` をコピーしたタグ名に置き換えます。macOS では Apple Development 証明書を用意し、先に `export GUILDBOTICS_HUB_SIGNING_IDENTITY='証明書の名前'` を実行します。バックアップから戻す場合は、下の `install` の前に[復元手順](#バックアップから復元する)に進みます。

Linux では、Hub のユーザーが `/dev/kvm` を読み書きできることと、systemd 256 以降のユーザー用資格情報、TPM2 とホスト鍵が使えることを確認します。待機中も作業を受け付けるため、管理者が先に `systemctl mask sleep.target suspend.target hibernate.target hybrid-sleep.target` でマシン全体のスリープを無効にします。導入は Hub のユーザーで行います。

Windows では「Windows の機能の有効化または無効化」で「Windows ハイパーバイザー プラットフォーム」を有効にして再起動します。Hub のユーザーでサインインし、通常権限の **Git Bash** で以下を実行します。ホームは Windows のユーザープロファイルの既定値を使い、ビルドに必要なツールが PATH にあり、`go env CGO_ENABLED` が `1` を返すことを確認してください。

```sh
git clone --branch stable/... https://github.com/GuildBotics/GuildBotics.git
cd GuildBotics
export GUILDBOTICS_CODE_HOST_DATA_DIR="$HOME/.guildbotics/data/code-host"
scripts/hub-server.sh install
scripts/hub-server.sh auto-install
"$HOME/.guildbotics/bin/guildbotics" open
```

Windows では、Hub と自動更新は資格情報マネージャーを使うため、サインイン時に起動します。画面をロックしても動きますが、サインアウトすると止まり、再起動後はサインインするまで動きません。Windows Update 後の自動サインインには、**設定 → アカウント → サインイン オプション → 追加の設定**で、サインイン情報を使って更新後のセットアップを自動的に完了する設定を有効にします。設定が使えない場合や再起動の種類によっては手動でサインインが必要です。再起動後は `scripts/hub-server.sh status` で確認してください。

Linux では導入時に lingering が有効になり、起動時にサービスが立ち上がります。macOS ではキーチェーンのアクセスを「常に許可」にします。導入中に通信が切れたら、復旧後に install から再試行します。

以下の `guildbotics` は導入した CLI です。PATH にない場合は `"$HOME/.guildbotics/bin/guildbotics"` を使います。

**はじめに**で **新しいワークスペース** を押し、名前（例 `acme`）を入力して **作成** を押します。保存先は Hub が用意します。左上の **ワークスペース**（折りたたみ時は **…**）から **＋ 新規作成** を選んだ場合は、作成後に **設定** を開きます。

1. **ワークスペース** でプロジェクトの説明を入力し、エージェントの既定言語を選びます。
2. **LLM・AI CLI ツール**: 既定の LLM と AI CLI ツールを選び、LLM の API キーを入れます。
3. **メンバー** で有効なメンバーを 1 人以上追加します。チャットを使わない場合は **連携** の **チャット** を「使わない」のままにします。
4. **初期設定を作成**を押します。

続けて**設定**の画面で:

1. **エージェント実行環境**: 使いたい AI CLI ツールの**条件を確認して選ぶ**を押し、このツールの作業をさせるマシンを選んで、**選択を保存**を押します。CI 専用のマシンは選ぶ必要がありません。停止中のマシンではエージェント実行環境を ON にすると、選んだツールを取得します。マシンを追加したら、ここでそのマシンのツールを選んでください。
   - Codex と Grok Build では Hub が必須です。保存すると、Hub がログイン情報を保存・更新し、中継します。以前に取得だけを選んだツールは、選択を保存し直すまで停止したままです。
   - CLI では `guildbotics environment terms codex`（または `grok`）で条件と `environment select` コマンドを確認します。`--machine hub-runner` を残し、ほかのマシンごとに `--machine <ランナー名>` を追加します。実行すると、画面で保存したときと同じように Hub がログイン情報を扱います。
2. 保存すると、環境のビルドも始まります。始まらないときは**ビルド**を押します。環境が**準備完了**になったら、ログインします。Codex と Grok Build は、ツールの欄の**ログイン**を押します。Claude Code は、選んだマシンごとに、その端末で `guildbotics environment login claude --local` を実行します。
3. **検証**: **設定を検証**を押します。**コマンド編集**で `translate` を実行すると、LLM の答えを確かめられます。

設定を別のディスクに置くときは、`.guildbotics` 自体だけをリンクにします。その下の `local`、`local/run`、`local/run/shared-write.lock` のどれかがリンクだと、GuildBotics はワークスペースを開きません。リンクを実際のディレクトリに置き換えるか、リンクになったロックファイルを削除して、開き直してください。`config` の中のリンクは `config` の中を、`local/debug.env`・`local/secrets.json`・`local/secrets.enc.json` のリンクは `.guildbotics` の中を指すようにします。それ以外を指すチーム設定・実行記録の設定・デバッグ設定・保存した API キーとトークンは読み込みません。API キーとトークンを読めない間は使用も変更もしないので、リンクをそのワークスペース自身のファイルに戻してください。`config/transcripts.yml` を読めない間は古い実行記録を削除しないので、リンクを実際のファイルに置き換えると削除が再開します。`.guildbotics` と `~/.guildbotics/data` に書き込めるのは、GuildBotics を動かす OS アカウントだけにします。ネットワークドライブなどで、1つのフォルダを2台の Hub から開かないでください。使用中のロックファイルが差し替えられた場合や、ロックを共有しないドライブでは、同時の保存が互いを上書きすることがあります。その場合は、もう一方の書き込みを止め、設定をバックアップから戻します。

`config` の中のコマンドのファイルや `commands` ディレクトリが `config` の外へのリンクだと、そのコマンドは候補に出ず、実行もされません。同じ名前の次の候補（同梱のコマンドなど）があればそれを使い、なければコマンドが見つからないと表示します。実際のファイルを `config` の中に置いてください。

### チケットから最初の PR と CI まで

Hub だけで、上流のないリポジトリの Linux ジョブを動かす例です。

1. **設定 → マシン** の Hub の行で **エージェント実行環境** と **CI 実行環境** をオンにします。
2. **設定 → エージェント実行環境 → イメージ → イメージを追加** で **レジストリから取得** を選び、`debian:bookworm` を入力して **追加** を押します。手元のイメージなら **Hub のファイルから読み込む** で信頼できるアーカイブの絶対パスを指定します。追加が終わったら **参照をコピー** を押します。ジョブはイメージを自動取得しません。
3. **設定 → リポジトリ**でリポジトリを作ります。手元の Git リポジトリで `git remote add origin <クローンURL>` を実行します。`origin` がすでにある場合は `git remote set-url origin <クローンURL>` で接続先を変更します。
4. 既定ブランチのルートに次の `.guildbotics-ci.toml` を置き、`image` はコピーした参照に合わせます。このジョブはチェックアウトしたファイルを読めるか確かめます。

   ```toml
   [[jobs]]
   name = "checkout"
   required = true
   image = "debian:bookworm"
   commands = ["test -f .guildbotics-ci.toml"]
   ```

5. 手元の既定ブランチ（例 `main`）でこのファイルをコミットします。リポジトリのルートで `guildbotics member git push --person alice --repo-path . --workspace-mode current` を実行します。`alice` は登録したメンバーの ID に置き換えてください。既定ブランチに直接 push できるのは作成時だけです。
6. **設定 → メンバー** で担当者を編集し、**巡回** で **このメンバーの巡回実行コマンドを設定する** をオンにします。**巡回実行コマンド** で **チケット駆動ワークフロー**（`workflows/ticket_driven_workflow`）を選んで保存します。未設定のメンバーは「着手可」のチケットを取りに行きません。
7. **自動実行** で **巡回実行コマンド** の **サービス実行に含める** をオンにし、**実行** を押します。すでに実行中なら停止してから開始し直すと、変更が反映されます。
8. **チケット管理** で次の変更をチケットに書き、担当メンバーを指定して進行状況を **着手可** にします。巡回で担当者が作業を始め、PR を作成します。PR のチェックで `checkout` が **成功** になったことを確認します。

### Hub の更新

既定では約 5 分ごとに正式版を確認して自動更新します。オーナーは **設定 → マシン → Hub の行 → Hub の更新** でプレビュー版も追えます。正式版に戻しても版は下がりません。既存の Hub は選ぶまで元の取得先を使います。

「自動で更新する」をオフにすると、オンに戻すまで新着の確認だけが続きます。修正も届かないため、必要に応じて「今すぐ更新」で表示中の版まで進めます。途中で起動が必須の版ではいったん区切ります。上部の帯に手作業が出たら「手順を見る」で古い順にすべて実施し、完了ボタンを一度押します。手順はオフラインでも読めます。

## 他のマシンから使う

| 役割 | できること | 付けるマシン |
|---|---|---|
| オーナー | GuildBotics の画面を操作できる | 画面を使うマシン（対話で開発する場合はメンバーも付ける） |
| メンバー | 対話モードでエージェントを呼び出せる | Claude Code や Codex などを動かすマシン（画面を使う場合はオーナーも付ける） |
| ランナー | 隔離環境（エージェントと CI）を動かせる | Windows・Linux（x86_64）または macOS（Apple Silicon）の実行用マシン |
| バックアップ | Hub のデータの退避を受け取って写せる | Hub の写しを置くマシン |

1. Hub で一度だけ受け付けを設定し、オーナーが Hub を再起動します。

   - Linux・macOS では管理者が `sudo sh scripts/hub-server.sh forward-setup` を実行し、`sudo sh scripts/hub-server.sh forward-status` で確認します。
   - Windows ではオーナーが信頼できるリリースの作業コピーで `go build -o target/keys.exe ./go/cmd/hub-accept` を実行します。同じユーザーで Windows PowerShell を管理者として開き、同じディレクトリで Hub の環境変数を設定して `.\scripts\hub-accept.ps1 forward-setup`、`.\scripts\hub-accept.ps1 forward-status` の順に実行します。設定時に `gbf<ポート>` を作り、sshd を再起動します。確認時には SYSTEM の一時タスクで sshd の有効な設定を調べます。導入先が別なら `-InstallDir`、追加のデータの場所は `-PrivatePath` で指定します。受け付け用のユーザーが読める場所が表示されたら、アクセス権を絞ってから進めます。受け付けを取り除くときは接続を切り、Hub を止めて `.\scripts\hub-accept.ps1 forward-remove` を実行します。再起動後にプロファイルを消すため、表示された SID を控えます。

   **設定 → マシン**の「マシンを追加」で、つなぐマシンの OS をオンにします。クライアントができると参加コマンドが出るので、ホスト鍵の指紋と合わせて確認します。
2. 接続する側で同じリリースのスクリプトを使い、`sh scripts/hub-forward.sh join --hub HOST`（Windows は `powershell -File scripts/hub-forward.ps1 -Action join -Hub HOST`）を実行します。SSH の指紋が一致することを確かめてから許可します。転送専用の鍵が作られます。
3. 両方に表示されたマシン名と承認コードを照合し、用途に合わせて役割を選び、承認します。
   - GuildBotics の画面を見ながら対話で開発するマシンには、**オーナーとメンバー**を付けます。同じ OS アカウントで動く対話モードのエージェントも、オーナーとして Hub を操作できます。
   - エージェントにオーナーの操作をさせたくない場合は、エージェントを動かすマシンに**メンバーだけ**を付けます。そのマシンでは GuildBotics の画面を使えません。

   承認画面を開けないときは、Hub 上で `guildbotics machine list` を確認します。選んだ役割に応じて次のコマンドを実行します。
   - **オーナーとメンバー**の場合は `guildbotics machine approve CODE --owner --member`（エージェントがオーナーとして動けるという警告が出ます）
   - **メンバーだけ**の場合は `guildbotics machine approve CODE --member`

4. クライアントと必要なランナーが入り、オーナーなら画面が開きます。役割の変更は再度 `join`、転送の確認は `status`、手放すときは `leave` を実行します。紛失時は Hub で切り離し、見つかったら `leave` の後に参加し直します。通常の Git は読み取り専用です。push には member git を使います。

ランナーのデータを置くディスクは、`[runner]` の `data_dir` に絶対パスを指定して選びます。クライアントでは `<machine root>/runner/config.toml`、Hub 自身のランナーではコードホストの `config.toml` を編集します。既定の保存先は `<machine root>/runner` です。その下の `work` に CI のジョブと依存キャッシュ、`msb-home` にサンドボックスのイメージ・ディスク・スナップショット、`member-runs` にメンバーの作業データ、`runtime` にクライアントのランタイムを置きます。更新前に `[ci.executor] work_dir` と `[ci.microsandbox] home` を削除してください。どちらかが残っていると起動できません。保存先を変更しても既存のファイルは移動しません。

Mac で外付けディスクを使う場合は、`security find-identity -v -p codesigning` で Team ID のある Apple Development の署名用 ID を探します。次の `SHA-1` をその ID のハッシュに置き換えて、`GUILDBOTICS_CLIENT_SIGNING_IDENTITY='SHA-1' sh scripts/hub-forward.sh join --hub HOST` で参加（または再参加）します。クライアントは ID を記憶し、更新のたびに管理 CLI を `local.guildbotics.client` として署名します。証明書を更新したら、同じ Team ID の新しい SHA-1 を指定して `join` をやり直します。署名をやめるには、`leave` の後に `GUILDBOTICS_CLIENT_SIGNING_IDENTITY` を指定せずに `join` します。**システム設定 → プライバシーとセキュリティ → ファイルとフォルダ**で、`guildbotics` に「リムーバブルボリューム」へのアクセスを一度許可してください。内蔵ディスクだけを使う場合は署名を省略できます。

## バックアップ

軽い退避にも全体の退避にも CI イメージは含まれません。再取得できないイメージは、ランナーの CPU ごとに元のアーカイブを別に保管します。

受け取る側で `sh scripts/hub-forward.sh join --hub HOST --backup-dir /mnt/archive --keep-light 24 --keep-full 7`（Windows は `powershell -File scripts/hub-forward.ps1 -Action join -Hub HOST -BackupDir D:\Archive -KeepLight 24 -KeepFull 7`）を実行し、承認時に「バックアップ」を選びます。Hub 上なら `guildbotics machine approve CODE --backup` で承認できます。保存先は管理対象のインストール先の外に置き、ハードリンクを使える専用のディレクトリを絶対パスで指定します。保持数は受け取り側で決め、変更時は再度 `join` します。役割を外したときも `leave` 後も写しは残ります。

**設定 → マシン**で Hub の行を開き、CI のログと成果物を省く軽い退避の間隔（既定は 60 分）と全体の退避時刻（既定は Hub の 21:00）を設定します。保存先、保持数、最終成功時刻、失敗や遅れは、バックアップの役割のマシンの行で確認できます。受け取り側は毎分確認し、停止中に過ぎた分は種類ごとに 1 回だけ取り直します。

### バックアップから復元する

元の Hub を停止したまま、同じ OS の新しいマシンに退避時と同じ版の clone を用意します。`guildbotics-full` または `guildbotics-light` の下から、完了した日時のフォルダを丸ごと非公開の場所にコピーします。以下の `/staging/generation` をそのコピーの絶対パスに置き換えます。

[はじめる](#はじめる)の `install` の直前で、元のポート（`GUILDBOTICS_SERVER_PORT`、既定 7878）と導入時の `GUILDBOTICS_CODE_HOST_DATA_DIR` を設定します。既定の保存先を変えるときは `GUILDBOTICS_HOME` や `GUILDBOTICS_IDENTITY_ROOT` も指定します。復元には空の保存先を使います。Windows は Git Bash、macOS はデスクトップにログインした状態で、Hub のユーザーとして clone のルートから一時 CLI をビルドして復元します。

```sh
mkdir -p target/restore
cli=./target/restore/guildbotics
if [ "$(go env GOOS)" = windows ]; then cli="$cli.exe"; fi
scripts/go-build.sh -o "$cli" ./go/cmd/guildbotics
if [ "$(go env GOOS)" = linux ]; then "$cli" server hub-credentials; fi
"$cli" server hub-data restore --from /staging/generation
```

保存先を変える場合は、復元コマンドに `--from-code-host "旧コードホストの絶対パス"`、移動するワークスペースごとに `--workspace "旧パス=新パス"` を付けます。パスの確認方法と検査用コピーの作り方は [hub-operations](.agents/skills/hub-operations/SKILL.md#backup-and-restore) にあります。復元に成功し、ワークスペースが複数ある場合は `"$cli" workspace use "復元したワークスペースの絶対パス"` で 1 つ選びます。その後、同じ環境で `scripts/hub-server.sh install` と `scripts/hub-server.sh auto-install` を実行します。

復元後は他のマシンからの接続が止まります。Hub 上で `guildbotics machine list` を実行し、退避時刻と最終接続時刻を見比べます。紛失したものや確認できないものは `guildbotics machine disconnect ID` で切り離し、確認できたものだけ `guildbotics machine resume ID` で再開します。画面には `guildbotics open` で入り直します。SSH のホスト鍵が変わったら `join` をやり直し、Hub で新しい指紋を照合してください。停止した Hub の export/import では最新の承認状態を引き継ぎます。

復元時に案内された秘密を設定し直し、AI CLI ツールに再ログインします。**設定 → エージェント実行環境 → イメージ → イメージを追加** で、各リポジトリの `.guildbotics-ci.toml` の Linux ジョブが使う `image` を同じ参照で登録し直します。レジストリから取得するか、必要な CPU ごとに保管したアーカイブを読み込みます。別のランナーでもレジストリのイメージを使う場合は、その端末で `guildbotics runner pull IMAGE` を実行します。[最初の PR と CI の手順](#チケットから最初の-pr-と-ci-まで)と同様に、PR のチェックが成功することを確認します。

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

- チケットの作業と `guildbotics member git` は、[コードホストに置いたリポジトリ](#チケットから最初の-pr-と-ci-まで)が対象です。
- コマンドは Hub またはランナーの隔離環境で、実行ごとの専用ディレクトリから始まります。端末の作業コピーや環境変数は渡されません。画面で選択した入力ファイルは読み取り専用です。ネットワークはワークスペースの `intelligences/agent_environment.yml` で許可した範囲で使えます。
- GitHub に追従させる場合、PR を作る各メンバーにそれぞれの GitHub のアカウントが必要です。依存関係のアラートには Dependabot alerts の読み取り権限が必要です。

## ライセンス

[LICENSE](LICENSE) を参照してください。他のマシンに入れるクライアントには、第三者のソフトウェアが含まれます。参加後や更新後に、そのマシンで `guildbotics licenses` を実行すると、入っているクライアントの著作権表示とライセンス文を読めます。オフラインでも使えます。ファイルに残すときは `guildbotics licenses > licenses.txt` を実行します。クライアントを使うと、これらのライセンスに同意したことになります。
